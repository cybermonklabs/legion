#!/usr/bin/env python3
"""Run this image's normal daemon for the next-change-reasons shared-file protocol.

Invocation (external Job only):
  python3 /scratch/head/scripts/e2e/lib/next-change-reasons-image.py \
    --fixture-dir /scratch/fixture --daemon-bin /opt/legion/bin/legion

The driver and this container must mount the fixture at the same absolute path.
No caller environment except PATH reaches a child before the driver supplies its case environment.
"""

import argparse
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import time


def atomic(path, text):
    temporary = path.with_name(path.name + ".tmp")
    temporary.write_text(text)
    temporary.replace(path)


def compiled_tool(name):
    for directory in os.environ.get("PATH", "").split(os.pathsep):
        candidate = Path(directory) / name
        if candidate.is_file() and os.access(candidate, os.X_OK):
            with candidate.open("rb") as source:
                if source.read(2) != b"#!":
                    return str(candidate.resolve())
    raise RuntimeError(f"no compiled {name} is available on the image's PATH")


def stop(child):
    if child.poll() is None:
        child.terminate()
        try:
            child.wait(timeout=25)
        except subprocess.TimeoutExpired:
            child.kill()
            child.wait()
    return child.returncode


def preflight(root, binary, own):
    """Publish this binary's version, contract and tools, then preflight-ready.

    This runs BEFORE waiting for config-ready. The driver needs the contract to write plugin
    manifests, so waiting for config first would form a handshake cycle.
    """
    if not binary.is_file() or not os.access(binary, os.X_OK):
        raise RuntimeError("--daemon-bin must name this container's executable daemon")
    for flag, name in (([], "version.txt"), (["--contracts"], "contracts.txt")):
        completed = subprocess.run([str(binary), "version", *flag], env=own,
                                   check=True, capture_output=True, text=True, timeout=30)
        atomic(root / name, completed.stdout)
    first = ((root / "contracts.txt").read_text().splitlines() or [""])[0].split()
    if len(first) != 2 or first[0] != "contract" or not first[1].isdigit():
        raise RuntimeError("legion version --contracts did not print contract <number>")
    tools = {name: compiled_tool(name) for name in ("git", "jj", "gh")}
    versions = []
    for name, executable in tools.items():
        completed = subprocess.run([executable, "--version"], env=own, check=True,
                                   capture_output=True, text=True, timeout=30)
        versions.append(f"{name}: {executable}\n{completed.stdout}")
    atomic(root / "daemon-tools.txt", "\n".join(versions))
    atomic(root / "preflight-ready", str(binary) + "\n")
    return tools


def main():
    parser = argparse.ArgumentParser(allow_abbrev=False, description=__doc__)
    parser.add_argument("--fixture-dir", required=True, type=Path)
    parser.add_argument("--daemon-bin", required=True, type=Path)
    args = parser.parse_args()
    root, binary = args.fixture_dir, args.daemon_bin
    if not root.is_absolute() or not binary.is_absolute():
        parser.error("--fixture-dir and --daemon-bin must be absolute paths")
    root.mkdir(parents=True, exist_ok=True)
    if (root / "preflight-ready").exists() or (root / "wrapper-failed").exists():
        parser.error("the fixture directory contains an earlier wrapper run")
    try:
        serve(root, binary)
    except BaseException as error:
        # The driver cannot see another container's exit. For a missing or empty ordinary output
        # file, its reasonOutput wait fails now with this reason; a readable non-empty file passes.
        # The separate stopped handshake waits up to 40 seconds: only stopped acknowledges a stop.
        atomic(root / "wrapper-failed", f"{type(error).__name__}: {error}\n")
        raise


def serve(root, binary):
    own = {"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "HOME": str(root),
           "XDG_CONFIG_HOME": str(root / "preflight-config")}
    tools = preflight(root, binary, own)
    seen = set()
    current = None

    def interrupted(signum, _frame):
        if current is not None:
            stop(current)
        raise SystemExit(128 + signum)

    signal.signal(signal.SIGTERM, interrupted)
    signal.signal(signal.SIGINT, interrupted)
    while not (root / "finished").exists():
        active = root / "active-case"
        if not active.exists():
            time.sleep(0.02)
            continue
        case = Path(active.read_text().strip())
        if case in seen:
            time.sleep(0.02)
            continue
        if not case.is_absolute() or case.parent != root:
            raise RuntimeError("active-case must name one direct child of the fixture directory")
        if not (case / "config-ready").exists():
            time.sleep(0.02)
            continue
        seen.add(case)
        values = json.loads((case / "environment.json").read_text())
        if not isinstance(values, dict) or not all(isinstance(k, str) and isinstance(v, str) for k, v in values.items()):
            raise RuntimeError("environment.json must contain string environment pairs")
        tool_dir = case / "tools"
        tool_dir.mkdir()
        for name, target in tools.items():
            (tool_dir / name).symlink_to(target)
        # The driver's legion.yaml sets state_dir to <case>/state, and a tmux daemon refuses to start
        # unless its launcher directory, <state_dir>/bin, leads its PATH (tmux.CheckLauncherFirst).
        launcher = case / "state" / "bin"
        env = {"PATH": os.pathsep.join([str(launcher), str(tool_dir), own["PATH"]]), **values,
               "LEGION_GH_PATH": tools["gh"]}
        helper = case / "held-port.py"
        argv = [sys.executable, str(helper), "exec", "--from", str(case / "daemon.sock"),
                "--fd-env", "LEGION_LISTEN_FD", "--", str(binary), "start", "--config", str(case / "legion.yaml")]
        atomic(case / "argv.json", json.dumps(argv) + "\n")
        with (case / "daemon.log").open("wb") as log:
            current = subprocess.Popen(argv, cwd=case, env=env, stdout=log, stderr=subprocess.STDOUT)
            try:
                # Inside this try, so that a failed publication still stops and waits for the child.
                atomic(case / "started", str(current.pid) + "\n")
                while not (case / "stop").exists():
                    if current.poll() is not None:
                        raise RuntimeError(f"the daemon exited before stop, status {current.returncode}; see {case}/daemon.log")
                    time.sleep(0.02)
            finally:
                code = stop(current)
                # This server's socket and HOME belong only to this case.
                subprocess.run(["tmux", "-L", values["NEXT_CHANGE_REASONS_TMUX"], "kill-server"],
                               env=env, cwd=case, capture_output=True, timeout=10)
                atomic(case / "exit-status", str(code) + "\n")
                atomic(case / "stopped", "stopped\n")
                current = None
        if code != 0:
            raise RuntimeError(f"the daemon stopped with status {code}")
    if not seen:
        raise RuntimeError("the wrapper ran no case")
    atomic(root / "wrapper-stopped", "stopped\n")


if __name__ == "__main__":
    try:
        main()
    except Exception as error:
        print(f"next-change-reasons image: {error}", file=sys.stderr)
        sys.exit(1)
