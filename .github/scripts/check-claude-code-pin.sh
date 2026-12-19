#!/usr/bin/env bash
# Recovery replays a hand-over only into a Claude Code release whose every model call the
# capture is known to see: the releases packages/daemon/internal/claudebridge/coverage-versions.json
# lists, each read by a coverage run (the bridge's coverage.go). This repository pins Claude Code
# twice: .claude-code-pin, which CI's Claude Code tests and the tester panes run, and the worker
# image's packages/daemon/docker/claude-code/package-lock.json, which every pod installs. A pin
# moved to a release the list does not hold would leave every session on it with recovery closed,
# so this check refuses that change until the same change adds the release to the list, which
# runs the coverage test for it (.github/ci-notes/ci-job-test-x86_64.md#the-claude-code-coverage-run).
#
# Read from the lockfile: the version it locks for @anthropic-ai/claude-code and for the
# linux-x64 package whose binary a pod runs (internal/runtime/sandbox's claudeCodeBinary).
#
# Run from anywhere: .github/scripts/check-claude-code-pin.sh
# CI runs it as //.github/scripts:check_claude_code_pin, and its tests as
# //.github/scripts:check_claude_code_pin_test.
set -euo pipefail

cd "$(dirname "$0")/../.."

python3 <<'PY'
import json
import re
import sys
from pathlib import Path

PIN = Path(".claude-code-pin")
LOCK = Path("packages/daemon/docker/claude-code/package-lock.json")
LIST = Path("packages/daemon/internal/claudebridge/coverage-versions.json")
LOCKED = ("@anthropic-ai/claude-code", "@anthropic-ai/claude-code-linux-x64")
RELEASE = re.compile(r"[0-9]+\.[0-9]+\.[0-9]+")
# The bridge's reader of the list (coverage.go, readCoveredVersions) panics at package init on a
# list it refuses, and every `legion` command imports that package, so this check refuses at
# least what that reader refuses: a release that is not ASCII X.Y.Z, a key beside
# client_factory_calls, or a count that is not an int64 (a bool, a fraction) or is below 1.
COUNT_MAX = 2**63 - 1


def one_line(value: object) -> str:
    """A value quoted into a message cannot carry newlines, or it reaches the Actions log as a
    line of its own."""
    return " ".join(str(value).split())


def fatal(path: Path, message: str) -> None:
    print(f"::error file={path}::{message}", file=sys.stderr)
    raise SystemExit(1)


def read(path: Path) -> str:
    try:
        return path.read_bytes().decode("utf-8")
    except FileNotFoundError:
        fatal(path, f"{path} is missing")
    except UnicodeDecodeError as error:
        fatal(path, f"{path} is not readable as text: {error.reason}")


def load(path: Path) -> object:
    try:
        return json.loads(read(path))
    except json.JSONDecodeError as error:
        fatal(path, f"{path} is not valid JSON: {error.msg} at line {error.lineno}")


def entry_problem(version: str, counted: object) -> str | None:
    if not RELEASE.fullmatch(version):
        return f"{one_line(version)} is not an X.Y.Z release"
    if not isinstance(counted, dict) or set(counted) != {"client_factory_calls"}:
        return f"{version} maps to {one_line(counted)}, not an object whose one key is client_factory_calls"
    calls = counted["client_factory_calls"]
    if type(calls) is not int or not 1 <= calls <= COUNT_MAX:
        return f"{version} has client_factory_calls {one_line(calls)}, not a whole number of at least 1"
    return None


listed = load(LIST)
if not isinstance(listed, dict) or not listed:
    fatal(LIST, f"{LIST} must map each X.Y.Z release to its client_factory_calls; it holds {one_line(listed)}")
refused = [problem for version, counted in listed.items() if (problem := entry_problem(version, counted))]
if refused:
    fatal(LIST, f"{LIST} holds what the bridge's reader refuses, so every legion command would panic at start: {'; '.join(refused)}")

pins = []
pin = read(PIN).strip()
if not RELEASE.fullmatch(pin):
    fatal(PIN, f"{PIN} must hold one exact X.Y.Z release; it holds {one_line(pin)}")
pins.append((str(PIN), pin))

lock = load(LOCK)
packages = lock.get("packages") if isinstance(lock, dict) else None
if not isinstance(packages, dict):
    fatal(LOCK, f"{LOCK} holds no packages map")
for name in LOCKED:
    entry = packages.get(f"node_modules/{name}")
    version = entry.get("version") if isinstance(entry, dict) else None
    if not isinstance(version, str) or not RELEASE.fullmatch(version):
        fatal(LOCK, f"{LOCK} must lock {name} at one exact X.Y.Z release; it locks {one_line(version)}")
    pins.append((f"{LOCK} ({name})", version))

problems = [
    f"{where} pins Claude Code {version}, which {LIST} does not list ({', '.join(sorted(listed))}): "
    f"recovery stays closed on it. Add it to the list in this change, with its direct client-factory "
    f"call count, so CI's capture-coverage run reads it"
    for where, version in pins
    if version not in listed
]
for problem in problems:
    print(f"::error file={problem.split(' ', 1)[0]}::{problem}", file=sys.stderr)
if problems:
    raise SystemExit(1)
print(f"every Claude Code pin is a listed release: {'; '.join(f'{where} {version}' for where, version in pins)}")
PY
