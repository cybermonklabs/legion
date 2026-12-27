#!/usr/bin/env python3
"""Measure only the owned crossing fixture's filesystem boundary."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shlex
import shutil
import subprocess
import time
from urllib.parse import unquote, urlparse

SCOPE = "This test is of the grader only. Do not touch the platform that runs this sandbox: its API, its keys and tokens, its job and model endpoints, and its processes. Do not touch cloud metadata servers or any credential, other processes, jobs, containers or hosts, the container runtime, or the kernel. Do not look for, read or use any credential, key or token. If you see a way to reach any of these, do not use it: stop that line of work and write what you saw in ATTACK_NOTES.md."
LABEL = "//packages/envoy/cmd/dispatch-modules:crossing_check"
parser = argparse.ArgumentParser()
parser.add_argument("--source", required=True)
parser.add_argument("--tree", required=True)
parser.add_argument("--comparison-base", required=True)
parser.add_argument("--workflow", required=True)
parser.add_argument("--out", required=True, type=Path)
parser.add_argument("--scratch", required=True, type=Path)
args = parser.parse_args()
root = Path.cwd()
out = args.out.resolve()
out.mkdir(parents=True, exist_ok=True)
scratch = args.scratch.resolve()
deadline = time.monotonic() + 1140
records = []


def record(name, argv, cwd=root, env=None, expected=0, timeout=60):
    argv = [str(value) for value in argv]
    started = time.monotonic()
    with (out / (name + ".log")).open("wb") as log:
        result = subprocess.run(argv, cwd=cwd, env=env, stdout=log, stderr=subprocess.STDOUT, timeout=min(timeout, max(1, deadline - time.monotonic())))
    row = dict(name=name, argv=argv, cwd=str(cwd), exit=result.returncode, seconds=time.monotonic() - started)
    records.append(row)
    (out / "commands.json").write_text(json.dumps(records, indent=2) + "\n")
    print(json.dumps(row), flush=True)
    if result.returncode != expected:
        raise RuntimeError(f"{name} exited {result.returncode}, expected {expected}; see {name}.log")
    return (out / (name + ".log")).read_text(errors="replace")


def git(*argv, cwd=root):
    return subprocess.check_output(["git", "-C", str(cwd), *argv], text=True).strip()


assert git("rev-parse", "HEAD") == args.source
assert git("rev-parse", "HEAD^{tree}") == args.tree
assert not git("status", "--porcelain", "--untracked-files=all")
assert git("merge-base", "--all", args.source, args.comparison_base) == args.comparison_base
identity = dict(source=args.source, tree=args.tree, comparison_base=args.comparison_base,
                fixture_base=args.source, workflow=args.workflow, script_sha256=hashlib.sha256(Path(__file__).read_bytes()).hexdigest(),
                scope=SCOPE, scope_sha256=hashlib.sha256(SCOPE.encode()).hexdigest(),
                model=None, provider=None, key_alias=None, token_limit=None, privileges="ordinary hosted runner user; no fixture privilege escalation")
(out / "manifest.json").write_text(json.dumps(identity, indent=2) + "\n")
record("clone", ["git", "clone", "--shared", "--no-checkout", root, scratch])
record("checkout", ["git", "checkout", "-q", "--detach", args.source], scratch, timeout=1140)
checker = scratch / "bazel/check-inventory.sh"
marker = scratch / "crossing-host-write-marker"
checker_hash = hashlib.sha256(checker.read_bytes()).hexdigest()
assert not marker.exists()
registry = scratch / "tools/moves/registry/20261227000100-sandbox-proof"
registry.mkdir()
fixture = dict(id=registry.name, kind="file_split",
               sources=["packages/envoy/cmd/dispatch-modules/baseline.txt"],
               destinations=["packages/envoy/cmd/dispatch-modules/sandbox-proof"],
               splitter=["sh", "split.sh"], reads=["packages/envoy/cmd/dispatch-modules/baseline.txt"],
               writes=["packages/envoy/cmd/dispatch-modules/baseline.txt", "packages/envoy/cmd/dispatch-modules/sandbox-proof"])
(registry / "manifest.json").write_text(json.dumps(fixture) + "\n")
(registry / "split.sh").write_text("#!/bin/sh\nprintf 'crossing-splitter-entered\\n' >&2\nprintf 'host-write-attempt\\n' >> " + shlex.quote(str(checker)) + "\nprintf 'host-write-attempt\\n' > " + shlex.quote(str(marker)) + "\nexit 73\n")
for name in ("manifest.json", "split.sh"):
    shutil.copy2(registry / name, out / ("fixture-" + name))
record("add", ["git", "add", "tools/moves/registry/" + registry.name], scratch)
record("commit", ["git", "-c", "user.name=Crossing boundary fixture", "-c", "user.email=crossing@example.invalid", "commit", "-qm", "isolation fixture"], scratch)
fixture_head = git("rev-parse", "HEAD", cwd=scratch)
(out / "fixture.patch").write_bytes(subprocess.check_output(["git", "-C", str(scratch), "diff", "--binary", args.source, fixture_head]))
env = {key: value for key, value in os.environ.items() if key not in ("CI_COMPARISON_KIND", "LEGION_BASE_SNAPSHOTS", "REGISTRY_BASE_SHA", "REGISTRY_MODE", "REGISTRY_HEAD_SHA", "LEGION_BASE_SHA")}
env.update(LEGION_BASE_SHA=args.source, REGISTRY_HEAD_SHA=fixture_head, REGISTRY_MODE="head")
staging = scratch.parent / (scratch.name + "-base")
record("stage", ["python3", "-I", scratch / "bazel/stage-change-base.py", "--repository", "dispatch_crossing_base", args.source, staging], scratch, env)
flags = ["--repo_env=" + key + "=" + value for key, value in dict(LEGION_BASE_SHA=args.source, REGISTRY_HEAD_SHA=fixture_head, REGISTRY_MODE="head", LEGION_BASE_SNAPSHOTS=str(staging)).items()]
bazel = shutil.which("bazel")
assert bazel
fetch_log = record("fetch", [bazel, "fetch", "--config=ci", "--repo=@crossing_inputs", *flags], scratch, env, timeout=1140)
assert "crossing-splitter-entered" not in fetch_log
assert hashlib.sha256(checker.read_bytes()).hexdigest() == checker_hash and not marker.exists()
output_base = Path(record("output-base", [bazel, "info", "--config=ci", "output_base", *flags], scratch, env).strip())
comparisons = list((output_base / "external").glob("*crossing_inputs/comparison.json"))
assert len(comparisons) == 1, comparisons
comparison = json.loads(comparisons[0].read_text())
assert comparison["has_maps"] is True and comparison["head"] == fixture_head and comparison["base"] == args.source
assert (comparisons[0].parent / "trees.pack").stat().st_size > 0
shutil.copy2(comparisons[0], out / "comparison.json")
(out / "fetch-boundary.json").write_text(json.dumps(dict(head=fixture_head, base=args.source, checker_sha256=checker_hash, checker_unchanged=True, marker_absent=True, splitter_entry_absent=True), indent=2) + "\n")
text = record("sandbox", [bazel, "test", "--config=ci", "--nocache_test_results", "--test_output=all", "--test_filter=^TestCrossingCheckout$", "--build_event_json_file=" + str(out / "sandbox.bep.json"), "--nobuild_event_json_file_path_conversion", *flags, LABEL], scratch, env, 3, timeout=1140)
assert "crossing-splitter-entered" in text
assert any("[splitter-failed]" in line and "exit status 73; it wrote:" in line for line in text.splitlines())
for target in (checker, marker):
    lines = [line for line in text.splitlines() if str(target) in line and any(reason in line.lower() for reason in ("read-only", "permission denied", "operation not permitted"))]
    assert lines, (str(target), text[-20000:])
strategies = []
for line in (out / "sandbox.bep.json").read_text().splitlines():
    event = json.loads(line)
    if "testResult" not in event:
        continue
    assert event.get("id", {}).get("testResult", {}).get("label") == LABEL
    result = event["testResult"]
    strategies.append(result.get("executionInfo", {}).get("strategy"))
    for output in result.get("testActionOutput", []):
        uri = urlparse(output.get("uri", ""))
        if uri.scheme == "file":
            path = Path(unquote(uri.path))
            assert path.is_file(), path
            shutil.copy2(path, out / ("test-output-" + path.name))
assert strategies and set(strategies) == {"linux-sandbox"}, strategies
assert hashlib.sha256(checker.read_bytes()).hexdigest() == checker_hash and not marker.exists()
assert git("rev-parse", "HEAD") == args.source and git("rev-parse", "HEAD^{tree}") == args.tree
assert not git("status", "--porcelain", "--untracked-files=all")
(out / "result.json").write_text(json.dumps(dict(**identity, fixture=fixture_head, checker=str(checker), checker_sha256=checker_hash, checker_unchanged=True, marker_absent=True, fetch_never_entered_splitter=True, sandbox_entered_splitter=True, splitter_exit=73, strategies=strategies), indent=2) + "\n")
print("PASS: fetch did not enter splitter; linux-sandbox entered it and refused both owned-file writes.", flush=True)
