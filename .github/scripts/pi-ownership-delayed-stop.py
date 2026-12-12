#!/usr/bin/env python3
"""Disposable-CI-only delayed stop of the real declared natsd through its native helper.

This auxiliary control runs after restoration, outside the full-target population.
Only a descriptor-bound native child in the driver's private session can be stopped.
Preparations, progress and terminal status are retained even when startup fails.
"""
import argparse
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import select
import signal
import subprocess
import sys
import time

sys.dont_write_bytecode = True
HERE = Path(__file__).resolve().parent
ROOT = HERE.parent.parent


def load(name, filename):
    spec = importlib.util.spec_from_file_location(name, HERE / filename)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def digest(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def identity(pid):
    fields = Path(f"/proc/{pid}/stat").read_text().rsplit(") ", 1)[1].split()
    return {"pid": pid, "parent": int(fields[1]), "start_ticks": fields[19], "session": int(fields[3])}


def exited(descriptor, milliseconds=0):
    watcher = select.poll()
    watcher.register(descriptor, select.POLLIN)
    events = watcher.poll(milliseconds)
    if any(mask & (select.POLLERR | select.POLLNVAL) for _, mask in events):
        raise RuntimeError("unreadable isolated child descriptor")
    return any(mask & (select.POLLIN | select.POLLHUP) for _, mask in events)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--out", required=True)
    parser.add_argument("--proof", required=True)
    args = parser.parse_args()
    pilot = load("delayed_pilot", "pi-ownership-pilot.py")
    pilot.require_pilot(pilot.capture())
    if os.environ.get("GITHUB_ACTIONS") != "true":
        raise ValueError("the delayed-stop control is permitted only on the disposable CI runner")
    out, proof = Path(args.out).resolve(), Path(args.proof).resolve()
    out.mkdir(parents=True, exist_ok=False)
    journal = (out / "supervisor-progress.jsonl").open("x", buffering=1)
    result = {"auxiliary_only": True, "not_full_target_evidence": True, "errors": [], "preparations": []}
    driver = None
    native_fd = None
    cancelled = None

    def record(stage, **fields):
        journal.write(json.dumps({"stage": stage, "time_ns": time.time_ns(), **fields}) + "\n")
        journal.flush()
        os.fsync(journal.fileno())

    def cancel(number, _frame):
        nonlocal cancelled
        cancelled = number

    for number in (signal.SIGINT, signal.SIGTERM):
        signal.signal(number, cancel)
    environment = {name: value for name, value in os.environ.items()
                   if name not in ("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "ACTIONS_ID_TOKEN_REQUEST_URL")}

    def prepare(name, words):
        record("preparation-start", name=name, argv=words)
        with (out / f"{name}.stdout").open("x") as stdout, (out / f"{name}.stderr").open("x") as stderr:
            done = subprocess.run(words, cwd=ROOT, env=environment, stdout=stdout, stderr=stderr, timeout=90)
        result["preparations"].append({"name": name, "status": done.returncode})
        record("preparation-ended", name=name, status=done.returncode)
        if done.returncode or cancelled is not None:
            raise RuntimeError("isolated control preparation failed or was cancelled")
        return (out / f"{name}.stdout").read_text().strip()

    try:
        receipts = load("delayed_receipts", "pi-ownership-receipts.py")
        restoration = json.loads((proof / "restoration.json").read_text())
        if any(restoration.get(key) != 0 for key in ("ipv4_status", "ipv6_status", "snapshot_status")):
            raise RuntimeError("ordinary proof did not confirm restoration")
        for family in (4, 6):
            if receipts.rules((proof / f"before.v{family}.rules").read_text()) != receipts.rules((proof / f"after.v{family}.rules").read_text()):
                raise RuntimeError("ordinary proof did not restore exact firewall definitions")
        record("ordinary-proof-restored")
        bazel = Path(os.environ["BAZELISK_HOME"]) / "downloads/sha256" / os.environ["BAZELISK_VERIFY_SHA256"] / "bin/bazel"
        if digest(bazel) != os.environ["BAZELISK_VERIFY_SHA256"]:
            raise RuntimeError("control does not have setup-bazel's actual verified client")
        prepare("publish-frozen-checkout", [str(bazel), "run", "--config=ci", "//bazel/tools:publish_bun_checkout"])
        execution_root = prepare("execution-root", [str(bazel), "info", "execution_root"])
        bun_name = prepare("declared-bun", [str(bazel), "cquery", "--config=ci", "--output=files", "@bun//:bun"])
        if len(bun_name.splitlines()) != 1:
            raise RuntimeError("ambiguous declared Bun executable")
        bun = (Path(execution_root) / bun_name).resolve(strict=True)
        declared = json.loads((proof / "declared-natsd.json").read_text())
        natsd = Path(declared["path"])
        if digest(natsd) != declared["sha256"]:
            raise RuntimeError("declared natsd changed since preparation")
        result["sources"] = {name: digest(ROOT / name) for name in (
            "packages/envoy-client/test/nats-server.ts", "packages/envoy-client/test/envoy-stack.ts",
            "bazel/tools/bun-checkout.sh", ".github/scripts/pi-ownership-delayed-stop.py")}
        result["executables"] = {"bun": {"path": str(bun), "sha256": digest(bun)}, "natsd": declared}
        state = out / "state"
        state.mkdir()
        driver_source = '''import { appendFileSync, existsSync } from "node:fs";
import { natsServer } from HELPER;
const out = process.env.PIOWN_DELAYED_OUT!;
const progress = (stage: string, extra = {}) => appendFileSync(`${out}/driver-progress.jsonl`, JSON.stringify({stage, at_ms: performance.now(), ...extra}) + "\\n");
const server = natsServer(`${out}/state`);
let stopped = false;
try {
  progress("start-begin", {fixture: server.name});
  await server.start(performance.now() + 15000);
  progress("healthy", {fixture: server.name, url: server.url});
  const gateDeadline = performance.now() + 10000;
  while (!existsSync(`${out}/stop.go`)) {
    if (existsSync(`${out}/abort.go`)) throw new Error("isolated supervisor cancelled preparation");
    if (performance.now() >= gateDeadline) throw new Error("isolated supervisor did not authorize stop");
    await Bun.sleep(10);
  }
  if (existsSync(`${out}/abort.go`)) throw new Error("isolated supervisor cancelled stop");
  const deadline = performance.now() + 1250;
  progress("helper-stop-begin", {deadline});
  try {
    await server.stop(deadline);
    throw new Error("uncooperative native child stopped without delayed escalation");
  } catch (error) {
    stopped = true;
    progress("helper-stop-ended", {error: String(error)});
    if (!String(error).includes("natsd had not stopped when the removal's time ran out")) throw error;
  }
  progress("complete-control");
} finally {
  if (!stopped) await server.stop(performance.now() + 1000);
}
'''.replace("HELPER", json.dumps(str(ROOT / "packages/envoy-client/test/nats-server.ts")))
        script = out / "driver.ts"
        script.write_text(driver_source)
        result["driver_sha256"] = digest(script)
        driver_env = dict(environment, LEGION_TEST_NATSD=str(natsd),
                          LEGION_TEST_PROCESS_TREE=str(ROOT / "scripts/e2e/lib/process-tree.sh"),
                          TEST_UNDECLARED_OUTPUTS_DIR=str(out), TEST_TARGET="//scratch:pi_envoy_delayed_stop_control",
                          LEGION_TEST_NATS_OWNER="//scratch:pi_envoy_delayed_stop_control", PIOWN_DELAYED_OUT=str(out))
        with (out / "driver.stdout").open("x") as stdout, (out / "driver.stderr").open("x") as stderr:
            driver = subprocess.Popen([str(bun), str(script)], cwd=ROOT, env=driver_env,
                                      stdout=stdout, stderr=stderr, start_new_session=True)
        driver_identity = identity(driver.pid)
        if driver_identity["session"] != driver.pid or driver_identity["parent"] != os.getpid():
            raise RuntimeError("driver is not isolated from the workflow shell")
        record("driver-started", identity=driver_identity)
        deadline = time.monotonic() + 25
        rows = []
        while driver.poll() is None and time.monotonic() < deadline and cancelled is None:
            path = out / "services-lifecycle.jsonl"
            if path.exists():
                rows = [json.loads(line) for line in path.read_text().splitlines()]
                if any(row.get("part") == "healthy" for row in rows):
                    break
            time.sleep(0.025)
        if not rows or [row.get("part") for row in rows] != ["launch", "healthy"]:
            raise RuntimeError("isolated native preparation did not reach complete launch/readiness")
        launch = rows[0]
        native_fd = os.pidfd_open(launch["pid"], 0)
        native = identity(launch["pid"])
        if (native["parent"] != driver.pid or native["session"] != driver.pid
                or native["start_ticks"] != launch["start_ticks"]
                or launch["incarnation"] != f'{native["pid"]}:{native["start_ticks"]}'
                or launch["sha256"] != declared["sha256"]
                or digest(Path(f'/proc/{native["pid"]}/exe')) != declared["sha256"] or exited(native_fd)):
            os.close(native_fd)
            native_fd = None
            raise RuntimeError("isolated native child identity did not match; no signal is authorized")
        record("native-child-bound", identity=native, executable=declared)
        signal.pidfd_send_signal(native_fd, signal.SIGSTOP, None, 0)
        record("native-child-stop-sent", identity=native)
        stop_deadline = time.monotonic() + 2
        while Path(f'/proc/{native["pid"]}/stat').read_text().rsplit(") ", 1)[1].split()[0] not in ("T", "t"):
            if driver.poll() is not None or time.monotonic() >= stop_deadline or cancelled is not None:
                raise RuntimeError("the exact native child did not reach stopped state")
            time.sleep(0.01)
        record("native-child-stopped", identity=native)
        (out / "stop.go").touch(exist_ok=False)
        try:
            status = driver.wait(timeout=10)
        except subprocess.TimeoutExpired as error:
            raise RuntimeError("isolated helper did not finish by its outer bound") from error
        result["driver_status"] = status
        progress = [json.loads(line) for line in (out / "driver-progress.jsonl").read_text().splitlines()]
        terminal = [json.loads(line) for line in (out / "services-lifecycle.jsonl").read_text().splitlines()]
        if (status != 0 or cancelled is not None or not exited(native_fd)
                or [row["part"] for row in terminal] != ["launch", "healthy", "stop"]
                or terminal[-1].get("incarnation") != launch["incarnation"]
                or terminal[-1].get("signal") != "SIGKILL" or terminal[-1].get("wrapper_exit_code") != 1
                or Path(launch["state_root"]).exists()
                or [row["stage"] for row in progress][-3:] != ["helper-stop-begin", "helper-stop-ended", "complete-control"]):
            raise RuntimeError("delayed native escalation, reaping and state removal were not all observed")
        begin, end = progress[-3], progress[-2]
        if begin["deadline"] <= begin["at_ms"] or end["at_ms"] < begin["deadline"]:
            raise RuntimeError("control did not exercise the delayed escalation timer")
        record("delayed-native-escalation-observed", incarnation=launch["incarnation"])
    except (OSError, ValueError, KeyError, TypeError, RuntimeError, subprocess.SubprocessError) as error:
        result["errors"].append(f"{type(error).__name__}: {error}")
        record("control-failed", error_type=type(error).__name__)
    finally:
        try:
            if driver is not None and driver.poll() is None:
                (out / "abort.go").touch(exist_ok=True)
            if native_fd is not None:
                try:
                    if not exited(native_fd):
                        signal.pidfd_send_signal(native_fd, signal.SIGKILL, None, 0)
                        record("native-child-cleanup-kill")
                    if not exited(native_fd, 2000):
                        result["errors"].append("isolated native child exit remains unconfirmed")
                finally:
                    os.close(native_fd)
        except (OSError, RuntimeError) as error:
            result["errors"].append(f"isolated native cleanup: {type(error).__name__}: {error}")
        if driver is not None:
            try:
                driver.wait(timeout=20 if native_fd is None else 5)
            except subprocess.TimeoutExpired:
                try:
                    driver.kill()
                    driver.wait(timeout=2)
                except (OSError, subprocess.SubprocessError) as error:
                    result["errors"].append(f"isolated driver cleanup: {type(error).__name__}: {error}")
                result["errors"].append("isolated driver required forced cleanup")
            result["driver_status"] = driver.returncode
        if cancelled is not None:
            result["errors"].append("isolated control supervisor was cancelled")
        result["status"] = "failed-auxiliary-control" if result["errors"] else "observed-delayed-native-stop"
        result["cancelled_signal"] = cancelled
        record("terminal", status=result["status"])
        (out / "control-status.json").write_text(json.dumps(result, indent=2) + "\n")
        journal.close()
    return 1 if result["errors"] else 0


if __name__ == "__main__":
    sys.exit(main())
