#!/usr/bin/env bash
# Usage: bazel/graph-records.sh prepare <checker> <destination> <expected HEAD>
#        bazel/graph-records.sh prepare-all <parent> <expected HEAD>
#        bazel/graph-records.sh verify <expected HEAD>
# Exit 0: preparation complete / gate passed; 2: usage; 4: incomplete, never a check verdict.
# Run prepare before the tests and verify after them. Both gates require the expected HEAD
# and no tracked edits (staged or unstaged); untracked output does not change the checked tree.
# Checker findings remain in the log but do not decide preparation's result. The replay tests
# decide those findings. GRAPH_AUDIT_RECORDS belongs only to the later bazel test invocation.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
exec python3 - "$@" <<'PY'
import ast
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile

INCOMPLETE = 4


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
        for env_name in ("GRAPH_AUDIT_RECORDS", "BAZEL_PATTERNS_RECORD", "BAZEL_PATTERNS_STAGING"):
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


args = sys.argv[1:]
if not ((len(args) == 4 and args[0] == "prepare")
        or (len(args) == 3 and args[0] == "prepare-all")
        or (len(args) == 2 and args[0] == "verify")):
    print("usage: graph-records.sh prepare <checker> <destination> <expected HEAD> | "
          "prepare-all <parent> <expected HEAD> | verify <expected HEAD>", file=sys.stderr)
    sys.exit(2)
try:
    if args[0] == "verify":
        gate(args[1])
    else:
        # The targets load the same literal argv; no command is copied here.
        module = ast.parse(Path("bazel/graph_records.bzl").read_text())
        commands = next(ast.literal_eval(node.value) for node in module.body
                        if isinstance(node, ast.Assign)
                        and any(isinstance(target, ast.Name) and target.id == "GRAPH_AUDIT_COMMANDS"
                                for target in node.targets))
        if args[0] == "prepare":
            if args[1] not in commands:
                print(f"graph-records: unknown checker {args[1]!r}", file=sys.stderr)
                sys.exit(2)
            prepare(args[1], commands[args[1]], args[2], args[3])
        else:
            parent = Path(args[1]).absolute()
            parent.mkdir(parents=True, exist_ok=True)
            for name, command in commands.items():
                prepare(name, command, parent / name, args[2])
except (OSError, ValueError, RuntimeError, subprocess.SubprocessError, StopIteration) as error:
    print(f"graph-records: incomplete: {error}", file=sys.stderr)
    sys.exit(INCOMPLETE)
PY
