# mcp-hue

Control Philips Hue lights from an MCP client over Streamable HTTP. A single
Go container handles OAuth, talks to the bridge over local HTTPS, and runs
timed animations without further requests from the client. No idle polling.

The included configuration uses **Infomaniak OpenID Connect** and allows one
account. All 19 tools, including writes, are available to that account.

## Quick start

You need a Hue Bridge with the local v2 API, Docker Compose, a reverse proxy
with a public HTTPS hostname, and an Infomaniak OAuth application.

```sh
git clone https://github.com/pashol/mcp-hue.git
cd mcp-hue
mkdir -p certs
umask 077
cp .env.example .env
openssl rand -hex 32
```

### 1. Configure OAuth

Edit `.env`. Set `MCP_BASE_URL` to your external origin, e.g.
`https://hue.example.org`, without `/mcp` or a trailing slash. Store the random
value above as `MCP_OAUTH_SECRET`. Keep it and the `oauth` volume across upgrades.

In Infomaniak Manager register a web application with the exact redirect URI
`https://hue.example.org/login/callback` (replace the hostname). Set
`OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET` and `INFOMANIAK_SUB`. The last value
is the account's `sub` claim, not its email or organization ID. If unknown,
start with a random nonmatching value. Sign in yourself, check your subject
on the denial page, update `.env`, then run `docker compose up -d` again.

### 2. Pair the bridge

Set `HUE_IP` to the bridge's LAN address. Use `HUE_HOST` for its certificate
DNS name; Compose maps this name to `HUE_IP`. Put the trusted Hue CA in
`certs/hue.pem` (public certificates only). See the
[Hue developer documentation](https://developers.meethue.com/).

Press the bridge link button and run this locally with your values:

```sh
host=bridge.example.org
ip=192.0.2.10
curl --cacert certs/hue.pem --resolve "$host:443:$ip" \
  "https://$host/api" -H 'Content-Type: application/json' \
  -d '{"devicetype":"mcp_hue#docker"}'
```

Store the returned `success.username` in `HUE_KEY`. Do not share the response.

**Older bridges without a DNS SAN:** Set `HUE_HOST` to a local alias such as
`bridge.example.org` and `HUE_CERT_SHA256` to the verified SHA-256 fingerprint
of the exact DER leaf certificate (lowercase hex, no colons). This replaces
CA and hostname checks only for the bridge. Certificate validity dates still
apply. Confirm the fingerprint independently before trusting it, and repeat
after certificate rotation. To inspect it:

```sh
openssl s_client -connect "$ip:443" </dev/null 2>/dev/null |
  openssl x509 -outform DER | sha256sum
```

For pairing with a legacy certificate, use the Hue application's local API
debugger or use curl with a **verified** public-key pin instead of `--cacert`:
`--insecure --pinnedpubkey "sha256//$SPKI_BASE64"`. This curl pin is the
base64 SHA-256 of the public key, not `HUE_CERT_SHA256`.

### 3. Start and connect

```sh
docker compose config -q
docker compose pull
docker compose up -d
```

The image is `ghcr.io/pashol/mcp-hue:latest` for Linux AMD64 and ARM64.
To build locally instead of pulling, run `docker build -t ghcr.io/pashol/mcp-hue:latest .`
and `docker compose up -d --pull never`.

Proxy the **whole origin**, including discovery, OAuth and login routes, to
`http://127.0.0.1:18081`. Forward the original host and scheme. The default
`HUE_BIND` is loopback. For a proxy container on the same Docker network,
use `http://hue:8081` and remove the published port if unnecessary.

Connect your client to `https://hue.example.org/mcp`. For OpenCode:

```sh
opencode mcp add hue --global --url https://hue.example.org/mcp
```

Open `/mcps`, select **hue**, sign in, then try `list_lights`.

## Tools

| Purpose | Tools |
|---|---|
| Discover | `list_lights`, `list_rooms`, `list_zones`, `list_scenes`, `list_devices` |
| Read sensors | `list_motion`, `list_temperature`, `list_light_level`, `list_device_power` |
| Control | `set_light`, `set_room`, `activate_scene` |
| Animate | `start_effect`, `color_loop`, `play_animation`, `flash`, `transition` |
| Manage jobs | `effect_status`, `stop_effect` |

For `set_room`, use the `rid` of the room's `grouped_light` service, not
the room ID. For animations, pass **individual powered light IDs** from
`list_lights`. Check capabilities before requesting colors or native effects.

Example tool arguments (replace the example IDs):

```json
{
  "set_room": {"grouped_light_id":"group-id","dimming":{"brightness":30}},
  "set_light": {"id":"light-a","on":{"on":true}},
  "activate_scene": {"id":"scene-id","recall":{"action":"active"}},
  "start_effect": {"light_ids":["light-a"],"effect":"candle","duration":600},
  "color_loop": {"light_ids":["light-b"],"duration":60,"interval_ms":1200},
  "play_animation": {"light_ids":["light-a","light-b"],"steps":[{"brightness":80},{"brightness":20}],"duration":15},
  "flash": {"light_ids":["light-a"],"duration":2},
  "transition": {"light_ids":["light-a"],"brightness":30,"duration":120},
  "effect_status": {"job_id":"returned-job-id"},
  "stop_effect": {"job_id":"returned-job-id"}
}
```

Jobs run for 1–3600 seconds (default 60, or 2 for `flash`). One job can
control 1–8 lights, with one active job per light. `play_animation` repeats
1–32 steps, offset by one step per light. Native effects include `candle`,
`sparkle` and `glisten`. Animation writes are limited to five per second in
total, so frame timing may stretch.

Keep the `job_id`. `running` means accepted; check for `finished`, `stopped`
or `failed`. Cancellation and restoration are asynchronous. Jobs attempt to
restore the original values unless a manual override is detected. Successful
transitions keep their target. Stop jobs before restarting: job state is in
memory and lights can remain at the last setting.

## Development

Linux, Docker with BuildKit, OpenSSL and Python 3.12+:

```sh
docker build --target test --output=type=cacheonly .
docker build -t ghcr.io/pashol/mcp-hue:latest .
python3 -m venv .venv
.venv/bin/pip install httpx argon2-cffi pyyaml
git clone --depth 1 --branch v0.7.0 https://github.com/Marceltov/sesamcp .venv/sesa
PYTHONPATH=.venv/sesa/conformance .venv/bin/python -m unittest discover -s tests -v
PYTHONPATH=.venv/sesa/conformance .venv/bin/python tests/measure.py
```

Tests use a temporary local OAuth login and simulated HTTPS bridge, not
real credentials or lights. GitHub Actions tests pushes and pull requests
and publishes `latest` and `sha-<commit>` from `main` after tests pass.

## License and source

[AGPL-3.0-only](LICENSE). This project modifies the Go service from
[SesaMCP 0.7.0](https://github.com/Marceltov/sesamcp/tree/4cac5846b56541e2d9a8f879582f64393249e2b4).
The Dockerfile fetches checksum-pinned upstream source and integrates the
Go files here for Hue error handling, certificate pinning and animation jobs.
If you deploy a modified version, update the source link in `sesamcp.yaml`
to offer users the corresponding source.
