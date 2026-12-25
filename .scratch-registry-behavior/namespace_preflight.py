#!/usr/bin/env python3
import argparse
import errno
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile

HERE = Path(__file__).resolve().parent


def read_events(path):
    return [json.loads(line) for line in path.read_text().splitlines()]


def inside():
    os.write(1, b"NAMESPACE_PREFLIGHT_TARGET\n")
    return 0


def outer(args):
    environment = os.environ.copy()
    environment["RESOURCE_NAMESPACE_PREFLIGHT"] = "1"
    launcher = [sys.executable, str(HERE / "test_launcher.py"), "--socket",
                os.environ["RESOURCE_SUPERVISOR_SOCKET"], "--",
                sys.executable, str(Path(__file__).resolve()), "inside"]
    if args.linux_sandbox:
        with tempfile.TemporaryDirectory(prefix="ns-work-", dir=HERE) as work:
            sandbox_flags = ["-W", work, "-T", "10", "-N", "-e", "/tmp"]
            for path in ("/run/docker.sock", "/run/dbus/system_bus_socket",
                         "/run/systemd/resolve/io.systemd.Resolve", "/run/postgresql"):
                blocked = Path(path)
                if not blocked.exists():
                    continue
                helper = Path(work) / ("blocked-" + str(len(sandbox_flags)))
                if blocked.is_dir():
                    helper.mkdir()
                else:
                    helper.touch()
                sandbox_flags += ["-M", str(helper), "-m", path]
            for helper in Path(work).glob("blocked-*"):
                helper.chmod(0)
            result = subprocess.run([str(args.linux_sandbox), *sandbox_flags, "--", *launcher],
                                    env=environment, check=False)
    else:
        result = subprocess.run(["unshare", "--user", "--map-root-user", "--mount", "--pid", "--fork",
                                 "--mount-proc", "--", *launcher], env=environment, check=False)
    return result.returncode


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("action", nargs="?", choices=("outer", "inside"))
    parser.add_argument("--linux-sandbox", type=Path)
    args = parser.parse_args()
    if args.action == "inside":
        return inside()
    if args.action == "outer":
        return outer(args)
    directory = Path(tempfile.mkdtemp(prefix="namespace-", dir=HERE))
    prefix = directory / "probe"
    command = [sys.executable, str(HERE / "external_sampler.py"), "--out", str(prefix), "--",
               sys.executable, str(Path(__file__).resolve()), "outer"]
    if args.linux_sandbox:
        command += ["--linux-sandbox", str(args.linux_sandbox.resolve())]
    print("NAMESPACE_PREFLIGHT_COMMAND " + json.dumps(command), flush=True)
    result = subprocess.run(command, text=True, capture_output=True, timeout=20)
    print(result.stdout, end="", flush=True)
    print(result.stderr, end="", file=sys.stderr, flush=True)
    if result.returncode != 0:
        raw_path = Path(str(prefix) + ".jsonl")
        if raw_path.exists():
            rejected = [event for event in read_events(raw_path) if event["kind"] == "launcher_rejected"]
            for event in rejected:
                message = event["message"]
                namespace = message.get("namespace_mapping")
                if event["reason"] == "cross-namespace authentication unsupported: kernel proc status has no NSpid mapping":
                    print("NAMESPACE_PREFLIGHT_UNSUPPORTED " + json.dumps(dict(
                        reason=event["reason"], kernel=os.uname().release,
                        sender_credentials=message.get("sender_credentials"),
                        announced_pid=(message.get("process") or {}).get("pid"),
                        namespace_mapping=namespace,
                        receiver_pid_namespace=message.get("receiver_pid_namespace"))), flush=True)
        print("NAMESPACE_PREFLIGHT_UNVERIFIED artifacts=" + str(directory), flush=True)
        return result.returncode
    events = read_events(Path(str(prefix) + ".jsonl"))
    launcher = next(event for event in events if event["kind"] == "launcher")
    root = next(event for event in events if event["kind"] == "root")
    mapped = root["namespace_mapping"]["nspid"]
    assert len(mapped) >= 2
    assert launcher["process"]["pid"] == launcher["sender_credentials"]["pid"]
    assert launcher["namespace_process"]["pid"] == launcher["namespace_mapping"]["nspid"][-1]
    assert root["process"]["ppid"] == launcher["process"]["pid"]
    assert root["namespace_process"]["ppid"] == launcher["namespace_process"]["pid"]
    assert root["namespace_process"]["pid"] == mapped[-1]
    assert root["process"]["pid"] != root["namespace_process"]["pid"]
    waits = [event for event in events if event["kind"] == "branch_wait"]
    assert len(waits) == 1
    assert waits[0]["host_identity"] == [root["process"]["pid"], root["process"]["start_ticks"]]
    assert events[-1]["kind"] == "summary" and events[-1]["accounting_complete"]
    assert events[-1]["root_exit"] == 0
    if args.linux_sandbox:
        probe = next(event for event in events if event["kind"] == "launcher")["socket_preflight"]
        assert probe["directory_create_errno"] == errno.EROFS, probe
        assert probe["directory_mount_readonly"], probe
    analyzed = subprocess.run([sys.executable, str(HERE / "analyze_external.py"), str(prefix) + ".jsonl",
                               "--out", str(directory / "analysis.json"), "--require-complete"],
                              text=True, capture_output=True, timeout=5)
    print(analyzed.stdout, end="", flush=True)
    print(analyzed.stderr, end="", file=sys.stderr, flush=True)
    if analyzed.returncode != 0:
        return analyzed.returncode
    print("NAMESPACE_PREFLIGHT_PASSED artifacts=" + str(directory) + " (not a registry measurement)", flush=True)
    return 0


if __name__ == "__main__":
    sys.exit(main())
