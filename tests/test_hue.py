"""Linux Docker integration; wire is SesaMCP v0.7.0's conformance client."""
import json
import hashlib
import os
import secrets
import socket
import ssl
import subprocess
import tempfile
import threading
import time
import unittest
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path

import httpx
import yaml
from argon2 import PasswordHasher
from wire import Server, body_of


class ProviderConfig(unittest.TestCase):
    def compose(self, **settings):
        env = {k: v for k, v in os.environ.items()
               if not k.startswith(("OIDC_", "INFOMANIAK_", "MCP_", "HUE_"))}
        env.update(MCP_OAUTH_SECRET=secrets.token_hex(32), OIDC_CLIENT_ID="test",
                   OIDC_CLIENT_SECRET="test", HUE_KEY="test", **settings)
        env.update(MCP_BASE_URL="https://hue.example.org", HUE_HOST="bridge.example.org",
                   HUE_IP="192.0.2.10")
        return subprocess.run(["docker", "compose", "--env-file", "/dev/null",
                               "config", "--format", "json"], env=env,
                              text=True, capture_output=True)

    def test_providers(self):
        for provider, issuer, subject, settings in [
            ("Infomaniak", "https://login.infomaniak.com", "123", {"INFOMANIAK_SUB": "123"}),
            ("Google", "https://accounts.google.com", "456",
             {"OIDC_PROVIDER": "Google", "OIDC_ISSUER": "https://accounts.google.com",
              "OIDC_ALLOWED_SUB": "456"}),
        ]:
            with self.subTest(provider=provider):
                result = self.compose(**settings)
                self.assertEqual(result.returncode, 0, result.stderr)
                service = json.loads(result.stdout)["services"]["hue"]
                env = service["environment"]
                self.assertEqual(env.get("OIDC_ISSUER"), issuer)
                self.assertEqual(env.get("OIDC_PROVIDER"), provider)
                self.assertEqual(env.get("OIDC_ALLOWED_SUB"), subject)
                cmd = ["docker", "run", "--rm", "--network=none"]
                for key, value in env.items():
                    cmd.extend(["-e", f"{key}={value}"])
                for name in ("hue.yaml", "sesamcp.yaml"):
                    cmd.extend(["-v", f"{Path(name).resolve()}:/config/{name}:ro"])
                subprocess.run(cmd + [service["image"], "sesamcp", "check",
                                      "/config/sesamcp.yaml"], check=True)

    def test_new_subject_takes_precedence(self):
        result = self.compose(OIDC_ALLOWED_SUB="new", INFOMANIAK_SUB="old")
        self.assertEqual(result.returncode, 0, result.stderr)
        env = json.loads(result.stdout)["services"]["hue"]["environment"]
        self.assertEqual(env["OIDC_ALLOWED_SUB"], "new")

    def test_missing_subject(self):
        self.assertNotEqual(self.compose().returncode, 0)


class Bridge(BaseHTTPRequestHandler):
    def do_GET(self):
        body = self.rfile.read(int(self.headers.get("Content-Length", 0)))
        self.server.calls.append((self.path, self.headers, json.loads(body or "null")))
        if self.command == "PUT" and self.server.animate:
            for k, v in json.loads(body).items():
                light = self.server.answer["data"][0]
                if k == "effects":
                    light[k]["status"] = v["effect"]
                elif k != "dynamics":
                    light[k] = v
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(json.dumps(self.server.answer).encode())

    do_PUT = do_GET


class Hue(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.temp = tempfile.TemporaryDirectory()
        cls.addClassCleanup(cls.temp.cleanup)
        d = Path(cls.temp.name)
        cls.bridge = HTTPServer(("127.0.0.1", 0), Bridge)
        cls.bridge.calls = []
        cls.bridge.answer = {"data": [{"id": "l1"}], "errors": []}
        cls.addClassCleanup(cls.bridge.server_close)
        subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes",
                        "-subj", "/CN=localhost", "-addext", "subjectAltName=DNS:localhost",
                        "-keyout", "key", "-out", "cert"], cwd=d, check=True, stderr=subprocess.PIPE)
        ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        ctx.load_cert_chain(d/"cert", d/"key")
        cls.bridge.socket = ctx.wrap_socket(cls.bridge.socket, server_side=True)
        threading.Thread(target=cls.bridge.serve_forever, daemon=True).start()
        cls.addClassCleanup(cls.bridge.shutdown)

    def start(self, host="localhost", pin=""):
        self.assertTrue(Path("sesamcp.yaml").is_file(), "missing Hue service")
        config = yaml.safe_load(Path("sesamcp.yaml").read_text())
        oidc = config["login"]["oidc"]
        self.assertEqual(oidc["user_claim"], "sub")
        pw = secrets.token_hex()
        config["login"] = {"users": "test:" + PasswordHasher().hash(pw)}
        config["fields"] = [{"name": "user", "label": "User"},
                            {"name": "password", "label": "Password", "type": "password"}]
        d = Path(self.temp.name)
        (d/"config").write_text(yaml.safe_dump(config))
        with socket.socket() as s:
            s.bind(("127.0.0.1", 0))
            port = s.getsockname()[1]
        base = f"http://127.0.0.1:{port}"
        self.key = secrets.token_hex()
        env = dict(MCP_BASE_URL=base, MCP_PORT=port, MCP_OAUTH_SECRET=secrets.token_hex(32),
                   HUE_HOST=f"{host}:{self.bridge.server_port}", HUE_KEY=self.key,
                   HUE_CERT_SHA256=pin, SSL_CERT_DIR="/certs")
        cmd = ["docker", "run", "-d", "--rm", "--network=host", "--tmpfs", "/data:uid=10001"]
        for name, value in env.items():
            cmd.extend(["-e", f"{name}={value}"])
        for file, target in [(d/"config", "config/sesamcp.yaml"), (d/"cert", "certs/test.pem"),
                             (Path("hue.yaml").resolve(), "config/hue.yaml")]:
            cmd.extend(["-v", f"{file}:/{target}:ro"])
        image = yaml.safe_load(Path("compose.yaml").read_text())["services"]["hue"]["image"]
        self.cid = subprocess.check_output(cmd+[image], text=True).strip()
        self.addCleanup(subprocess.run, ["docker", "rm", "-f", self.cid], capture_output=True)

        def login(browser, url, person):
            return browser.post(url.split("?")[0], data={"id": httpx.URL(url).params["id"],
                                "user": "test", "password": pw}).headers["location"]
        self.client = Server(base, login, d/"log")
        for _ in range(40):
            try:
                r = self.client.rpc("tools/list")
                break
            except httpx.ConnectError:
                time.sleep(.05)
        else:
            self.fail("SesaMCP startup failed")
        self.assertEqual(r.status_code, 401)
        self.assertFalse(self.bridge.calls)
        self.token = self.client.tokens().access
        return body_of(self.client.rpc("tools/list", token=self.token))["result"]["tools"]

    def setUp(self):
        self.bridge.animate = False
        self.bridge.calls.clear()
        self.bridge.answer = {"data": [{"id": "l1"}], "errors": []}

    def test_resources(self):
        tools = self.start()
        self.assertEqual(len(tools), 19)
        for name, resource in dict(rooms="room", zones="zone", scenes="scene", devices="device",
                                   motion="motion", temperature="temperature",
                                   light_level="light_level", device_power="device_power").items():
            self.call("list_" + name)
            self.assertEqual(self.bridge.calls[-1][0], "/clip/v2/resource/" + resource)
        self.bridge.answer["data"] = [{"id": "r1", "services": [{"rtype": "grouped_light", "rid": "g1"}]}]
        room = json.loads(self.call("list_rooms"))["data"][0]
        state = {"on": {"on": True}, "dimming": {"brightness": 30},
                 "color": {"xy": {"x": .4, "y": .3}}}
        self.call("set_room", grouped_light_id=room["services"][0]["rid"], **state)
        self.assertEqual(self.bridge.calls[-1][0], "/clip/v2/resource/grouped_light/g1")
        self.assertEqual(self.bridge.calls[-1][2], state)
        self.call("set_light", id="l1", **state)
        self.assertEqual(self.bridge.calls[-1][0], "/clip/v2/resource/light/l1")
        self.assertEqual(self.bridge.calls[-1][2], state)
        self.bridge.answer = {"data": [], "errors": [{"description": "scene unavailable"}]}
        self.assertIn("scene unavailable", self.call("activate_scene", id="s1", recall={"action": "active"}))
        self.assertEqual(self.bridge.calls[-1][0], "/clip/v2/resource/scene/s1")
        self.assertEqual(self.bridge.calls[-1][2], {"recall": {"action": "active"}})

    def call(self, name, **args):
        result = self.client.call(self.token, name, **args)
        self.assertNotIn(self.key, str(result))
        return result["content"][0]["text"]

    def test_lights(self):
        tools = self.start()
        self.assertNotIn(self.key, str(tools))
        self.assertNotIn("hue-application-key", str(tools).lower())
        self.assertIn("l1", self.call("list_lights"))
        path, headers, _ = self.bridge.calls[-1]
        self.assertEqual(path, "/clip/v2/resource/light")
        self.assertEqual(headers["hue-application-key"], self.key)
        self.assertNotIn("Authorization", headers)

    def test_wrong_identity(self):
        self.start("127.0.0.1")
        self.assertTrue(self.client.call(self.token, "list_lights")["isError"])
        self.assertFalse(self.bridge.calls)

    def test_pinned_bridge(self):
        der = ssl.PEM_cert_to_DER_cert((Path(self.temp.name)/"cert").read_text())
        self.start("127.0.0.1", hashlib.sha256(der).hexdigest())
        self.assertIn("l1", self.call("list_lights"))

    def test_wrong_pin(self):
        self.start(pin="0" * 64)
        self.assertTrue(self.client.call(self.token, "list_lights").get("isError"))
        self.assertFalse(self.bridge.calls)

    def test_hue_error(self):
        self.start()
        self.bridge.answer = {"data": [], "errors": [{"description": "not reachable"}]}
        result = self.client.call(self.token, "set_light", id="l1", **{"on": {"on": False}})
        self.assertTrue(result.get("isError"), result)

    def test_key_echo(self):
        self.start()
        self.bridge.answer = {"data": [{"message": "echo " + self.key}], "errors": []}
        self.assertNotIn(self.key, str(self.client.call(self.token, "list_lights")))

    def test_animations(self):
        self.start()
        self.bridge.animate = True
        light = {"id": "l1", "on": {"on": True}, "dimming": {"brightness": 50},
                 "color": {"xy": {"x": .3, "y": .3}},
                 "effects": {"status": "no_effect", "effect_values": ["candle", "no_effect"]}}
        self.bridge.answer["data"] = [light]

        def job(name, **params):
            return json.loads(self.call(name, **params))["data"][0]

        for name, params in [
            ("start_effect", {"effect": "candle"}),
            ("color_loop", {}),
            ("play_animation", {"steps": [{"brightness": 10}, {"brightness": 70}]}),
            ("flash", {}),
            ("transition", {"brightness": 75}),
        ]:
            with self.subTest(name=name):
                before = len(self.bridge.calls)
                result = job(name, light_ids=["l1"], duration=1, **params)
                ref = {"job_id": result["job_id"]}
                if name == "start_effect":
                    time.sleep(.3)
                    self.assertEqual(light["effects"]["status"], "candle")
                    job("stop_effect", **ref)
                for _ in range(30):
                    state = job("effect_status", **ref)
                    if state["status"] != "running":
                        break
                    time.sleep(.1)
                self.assertEqual(state["status"], "stopped" if name == "start_effect" else "finished", state)
                writes = [c for c in self.bridge.calls[before:] if c[2]]
                self.assertTrue(writes)
                for path, headers, _ in writes:
                    self.assertEqual(path, "/clip/v2/resource/light/l1")
                    self.assertEqual(headers["hue-application-key"], self.key)
                self.assertEqual(light["dimming"]["brightness"], 75 if name == "transition" else 50)
                self.assertEqual(light["color"]["xy"], {"x": .3, "y": .3})
                self.assertEqual(light["effects"]["status"], "no_effect")
