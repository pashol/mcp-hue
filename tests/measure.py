"""Run with the same PYTHONPATH as test_hue; only contacts the simulated bridge."""
import json
import subprocess

from test_hue import Bridge, Hue


def measure(test):
    print(subprocess.check_output([
        "docker", "stats", "--no-stream", "--format",
        "{{.CPUPerc}} {{.MemUsage}}", test.cid,
    ], text=True).strip())


if __name__ == "__main__":
    Bridge.log_message = lambda *args: None
    Hue.setUpClass()
    test = Hue()
    try:
        test.setUp()
        test.start()
        test.bridge.animate = True
        test.bridge.answer["data"] = [
            {"id": "l1", "on": {"on": True}, "dimming": {"brightness": 50}}
        ]
        print("Idle:")
        measure(test)
        result = json.loads(test.call("play_animation", light_ids=["l1"],
                                     steps=[{"brightness": 20}, {"brightness": 80}],
                                     duration=30, interval_ms=800))
        job_id = result["data"][0]["job_id"]
        print("Animation:")
        measure(test)
        state = json.loads(test.call("effect_status", job_id=job_id))["data"][0]
        assert state["status"] == "running", state
        print("Writes:", sum(body is not None for _, _, body in test.bridge.calls))
        test.call("stop_effect", job_id=job_id)
    finally:
        test.doCleanups()
        Hue.doClassCleanups()
