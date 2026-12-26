#!/usr/bin/env python3
"""Run against legion-toolwrap from the worker image, without a database."""

import json
import os
import pathlib
import select
import signal
import subprocess
import sys
import tempfile
import time


if sys.argv[1:] == ["--namespace-init"]:
    # Until toolwrap mounts its own procfs, this number is in the enclosing
    # Docker PID namespace and can be used by the parent to open a pidfd.
    print(os.readlink("/proc/self"), flush=True)
    os.execlp("legion-toolwrap", "legion-toolwrap", "pid-namespace")


def stat(pid):
    data = pathlib.Path(f"/proc/{pid}/stat").read_text()
    name, rest = data.rsplit(") ", 1)
    fields = rest.split()
    return name.split(" (", 1)[1], fields[0], int(fields[19])


PHASE_SECONDS = float(os.environ.get("TOOL_NAMESPACE_PHASE_SECONDS", "20"))


def read_line(tool, buffered, phase):
    end = time.monotonic() + PHASE_SECONDS
    while b"\n" not in buffered:
        left = end - time.monotonic()
        if left <= 0 or not select.select([tool.stdout], [], [], left)[0]:
            raise SystemExit(f"tool shutdown check: no {phase} line within {PHASE_SECONDS:g} s")
        chunk = os.read(tool.stdout.fileno(), 4096)
        if not chunk:
            raise SystemExit(f"tool shutdown check: the tool closed its output before the {phase} line")
        buffered.extend(chunk)
    line, _, rest = bytes(buffered).partition(b"\n")
    buffered[:] = rest
    return line.decode()


def wait_until(check, message):
    end = time.monotonic() + 5
    while time.monotonic() < end:
        result = check()
        if result:
            return result
        time.sleep(0.02)
    raise SystemExit(message)


def matching_child(name):
    for ent in pathlib.Path("/proc").iterdir():
        if ent.name.isdecimal():
            try:
                process = stat(ent.name)
            except (FileNotFoundError, ProcessLookupError):
                continue
            if process[0] == name and process[1] not in ("Z", "X"):
                return int(ent.name)
    return None


def run(mode):
    with tempfile.TemporaryDirectory(prefix="a45-worker-out-") as tmp:
        record = pathlib.Path(tmp, "record")
        spool = pathlib.Path(tmp, "output")
        command = [
            "unshare", "--user", "--map-current-user", "--keep-caps", "--mount", "--pid",
            "--fork", "--kill-child", "--", sys.executable, __file__, "--namespace-init",
        ]
        tool = subprocess.Popen(command, stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True, bufsize=1)
        buffered = bytearray()
        try:
            init = int(read_line(tool, buffered, "namespace start"))
            name = f"a45-{mode}"
            spec = {
                "session": "22222222-4444-6666-8888-aaaaaaaaaaaa", "call": mode, "epoch": 1,
                "record": str(record), "output": str(spool), "dir": tmp, "namespace_pid": init,
                "namespace_start": stat(init)[2],
                "env": ["PATH=/usr/bin:/bin", "A45_SECRET=worker-canary+", "MODE=" + mode],
                "secret_env": ["A45_SECRET"],
                "deadline_ms": 4000 if mode == "timeout" else 0,
                "argv": ["/bin/bash", "-ec", """
                    test "$(cat /proc/1/comm)" = legion-toolwrap
                    test "$(awk '/^CapEff:/ {print $2}' /proc/$$/status)" = 0000000000000000
                    printf '%s' "$A45_SECRET"
                    cp /bin/sleep a45-$MODE
                    setsid ./a45-$MODE 30 &
                    detached=$!
                    until [ "$(cat /proc/$detached/comm 2>/dev/null)" = a45-$MODE ]; do sleep .02; done
                    if [ "$MODE" != normal ]; then exec sleep 30; fi
                """],
            }
            tool.stdin.write(json.dumps(spec) + "\n")
            tool.stdin.flush()
            ready = json.loads(read_line(tool, buffered, "ready"))
            assert ready.get("pid") == init, ready
            tool.stdin.write("go\n")
            tool.stdin.flush()
            assert json.loads(read_line(tool, buffered, "running")).get("running")
            child = wait_until(lambda: matching_child(name), "detached control never ran")
            pidfd = os.pidfd_open(child)
            try:
                poller = select.poll()
                poller.register(pidfd, select.POLLIN)
                assert not poller.poll(0), "detached control was not alive before stop"
                if mode == "normal":
                    def report():
                        data = json.loads(record.read_text())
                        return data if data["state"] == "exited" else None
                    retained = wait_until(report, "normal exit did not record a result")
                    assert any(item["command"] == name for item in retained.get("background", ())), retained
                    assert not poller.poll(0), "normal exit killed the detached command"
                if mode != "timeout":
                    os.kill(init, signal.SIGTERM)
                assert poller.poll(6000), f"detached child survived {mode}"
                assert tool.wait(timeout=6) == 0
                assert spool.read_text() == "[redacted:A45_SECRET]", f"{mode}: wrong masked output"
                print(f"worker image: {mode} / detached control alive before stop and dead afterward")
            finally:
                os.close(pidfd)
        finally:
            if tool.poll() is None:
                tool.kill()
                tool.wait(timeout=5)


for case in ("normal", "cancel", "timeout"):
    run(case)
