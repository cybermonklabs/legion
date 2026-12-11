#!/usr/bin/env bash
# Usage: bazel/graph-records.sh prepare <checker> <destination> <expected HEAD>
#        bazel/graph-records.sh prepare-all <parent> <expected HEAD>
#        bazel/graph-records.sh verify <expected HEAD>
#        bazel/graph-records.sh run [--timeout <seconds>] <checker> <invocation directory> <expected HEAD> -- <native argv...>
# prepare, prepare-all and verify exit 0: preparation complete / gate passed; 2: usage;
# 4: incomplete, never a check verdict. Run prepare before the tests and verify after them. Both
# gates require the expected HEAD and no tracked edits (staged or unstaged); untracked output does
# not change the checked tree. Checker findings remain in the log but do not decide preparation's
# result. The replay tests decide those findings. Preparation and the gates drop
# GRAPH_AUDIT_RECORDS and GRAPH_AUDIT_HEAD, which belong only to the native invocation.
# run prepares one checker under <invocation directory>/records, runs the caller's native argv
# with those two variables, then verifies, also after a native failure. prepare.exit,
# native.exit and verify.exit keep each finished step's exit status. run exits with a nonzero
# native exit, else 4 when a step is incomplete, else 0. With --timeout, the caller's bound in
# whole seconds covers all three steps through GNU timeout, whose own status (124) is incomplete;
# without it run adds no timer. The native result files say whether a test failed. Start run as
# the leader of a process group the caller owns.
set -euo pipefail
exec python3 - "${BASH_SOURCE[0]}" "$@" <<'PY'
import ast
import os
from pathlib import Path
import shutil
import signal
import subprocess
import sys
import tempfile

INCOMPLETE = 4
HELPER = Path(sys.argv[1]).absolute()
ROOT = HELPER.parent.parent
stopped = 0

# Only the native invocation receives these: never preparation, its checker or a gate.
for variable in ("GRAPH_AUDIT_RECORDS", "GRAPH_AUDIT_HEAD"):
    os.environ.pop(variable, None)


def git(*args):
    result = subprocess.run(["git", *args], capture_output=True, check=True)
    return result.stdout.decode().strip()


def gate(expected):
    actual = git("rev-parse", "--verify", "HEAD")
    if actual != expected:
        raise RuntimeError(f"HEAD {actual!r} differs from expected {expected!r}")
    changed = git("status", "--porcelain", "--untracked-files=no")
    if changed:
        raise RuntimeError(f"tracked files are modified:\n{changed}")


def prepare(name, command, destination, expected):
    gate(expected)
    destination = Path(destination).absolute()
    if destination.exists():
        raise RuntimeError(f"records directory already exists: {destination}")
    staging = Path(tempfile.mkdtemp(prefix=f".{destination.name}.partial-", dir=destination.parent))
    try:
        env = dict(os.environ)
        for env_name in ("BAZEL_PATTERNS_RECORD", "BAZEL_PATTERNS_STAGING"):
            env.pop(env_name, None)
        env.update(BAZEL_PATTERNS_BACKEND="record", BAZEL_PATTERNS_STAGING=str(staging),
                   PYTHONDONTWRITEBYTECODE="1", CHECK_CLASS="quality")
        print(f"graph-records: recording {name}", flush=True)
        result = subprocess.run(command, env=env)
        print(f"graph-records: {name} exited {result.returncode} (not a preparation verdict)", flush=True)
        head = subprocess.run([sys.executable, "bazel/bazel_patterns.py", "head"], env=env,
                              capture_output=True)
        if head.stderr:
            sys.stderr.buffer.write(head.stderr)
        if head.returncode:
            raise RuntimeError("could not record HEAD")
        if head.stdout.decode().strip() != expected:
            raise RuntimeError(f"recorded HEAD {head.stdout.decode().strip()!r} differs from expected {expected!r}")
        unpublished = [path.relative_to(staging) for path in staging.rglob("*") if path.name.startswith(".")]
        if unpublished:
            reason = (staging / ".recording-failed")
            detail = reason.read_text() if reason.is_file() else ""
            raise RuntimeError(f"unpublished record entries: {unpublished}: {detail}")
        staging.rename(destination)
    finally:
        if staging.exists():
            shutil.rmtree(staging)


def stop(number, _frame):
    # The timeout's or the caller's signal reached the whole owned group. Wait for the running
    # step's command, then end with the same signal: no later step starts, and no exit file
    # records the interrupted step as a result.
    global stopped
    stopped = number


def end_if_stopped():
    if stopped:
        signal.signal(stopped, signal.SIG_DFL)
        os.kill(os.getpid(), stopped)


def step(command, evidence, env=None):
    end_if_stopped()
    try:
        status = subprocess.run(command, env=env).returncode
    except OSError as error:
        print(f"graph-records: incomplete: could not start {command[0]}: {error}", file=sys.stderr)
        return INCOMPLETE
    end_if_stopped()
    try:
        evidence.write_text(f"{status}\n")
    except OSError as error:
        print(f"graph-records: incomplete: could not keep {evidence}: {error}", file=sys.stderr)
        return status or INCOMPLETE
    return status


def run(name, directory, expected, native):
    for number in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
        signal.signal(number, stop)
    directory = Path(directory).absolute()
    directory.mkdir(parents=True, exist_ok=True)
    parent = directory / "records"
    # A used invocation directory already holds records: refuse it and keep its evidence.
    parent.mkdir()
    helper = ["bash", str(HELPER)]
    if step([*helper, "prepare", name, str(parent / name), expected], directory / "prepare.exit"):
        return INCOMPLETE
    native_status = step(native, directory / "native.exit",
                         dict(os.environ, GRAPH_AUDIT_RECORDS=str(parent), GRAPH_AUDIT_HEAD=expected))
    verified = step([*helper, "verify", expected], directory / "verify.exit")
    return native_status or (INCOMPLETE if verified else 0)


args = sys.argv[2:]
bound = None
if args[:2] == ["run", "--timeout"] and len(args) > 2:
    bound = args[2]
    del args[1:3]
if (bound is not None and not (bound.isascii() and bound.isdigit() and int(bound) > 0)) or not (
        (len(args) == 4 and args[0] == "prepare")
        or (len(args) == 3 and args[0] == "prepare-all")
        or (len(args) == 2 and args[0] == "verify")
        or (len(args) >= 6 and args[0] == "run" and args[4] == "--")):
    print("usage: graph-records.sh prepare <checker> <destination> <expected HEAD> | "
          "prepare-all <parent> <expected HEAD> | verify <expected HEAD> | "
          "run [--timeout <seconds>] <checker> <invocation directory> <expected HEAD> -- <native argv...>",
          file=sys.stderr)
    sys.exit(2)
try:
    if args[0] != "run":
        # Preparation and the gates read the helper's own checkout; run keeps the caller's directory.
        os.chdir(ROOT)
        os.environ["PWD"] = str(ROOT)
    if args[0] == "verify":
        gate(args[1])
    else:
        # The targets load the same literal argv; no command is copied here.
        module = ast.parse((ROOT / "bazel/graph_records.bzl").read_text())
        commands = next(ast.literal_eval(node.value) for node in module.body
                        if isinstance(node, ast.Assign)
                        and any(isinstance(target, ast.Name) and target.id == "GRAPH_AUDIT_COMMANDS"
                                for target in node.targets))
        if args[0] == "prepare-all":
            parent = Path(args[1]).absolute()
            parent.mkdir(parents=True, exist_ok=True)
            for name, command in commands.items():
                prepare(name, command, parent / name, args[2])
        elif args[1] not in commands:
            print(f"graph-records: unknown checker {args[1]!r}", file=sys.stderr)
            sys.exit(2)
        elif args[0] == "prepare":
            prepare(args[1], commands[args[1]], args[2], args[3])
        elif bound is not None:
            # The caller's bound covers preparation, the native argv and the final gate. Exec keeps
            # the PID of the group leader the caller owns, so timeout's own setpgid changes nothing
            # and its signals reach the group the caller's killpg reaches. Inside it, the same run
            # starts with no bound of its own.
            os.execvp("timeout", ["timeout", "-k", "1", bound, "bash", str(HELPER), *args])
        else:
            status = run(args[1], args[2], args[3], args[5:])
            sys.exit(status if status >= 0 else 128 - status)
except (OSError, ValueError, RuntimeError, subprocess.SubprocessError, StopIteration) as error:
    print(f"graph-records: incomplete: {error}", file=sys.stderr)
    sys.exit(INCOMPLETE)
PY
