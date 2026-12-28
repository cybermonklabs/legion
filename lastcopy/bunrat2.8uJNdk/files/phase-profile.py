import json
import os
import subprocess
import sys
import time
from collections import defaultdict
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, os.environ.get("BAZEL_CHECKER_PATH", str(Path.cwd() / "bazel")))
from bazel_patterns import RuleGraph
from casecap import bun_timeouts as checker

rules, scratch = sys.argv[1:]
started = time.monotonic()
graph = RuleGraph.load(rules)
print(f"saved graph: {len(graph.rules)} rules, loaded in {time.monotonic() - started:.3f}s", flush=True)
assert graph.rules
base = subprocess.check_output(["git", "rev-parse", "HEAD"], text=True).strip()
actual = subprocess.check_output
changed = os.environ.get("PROBE_CHANGE", "packages/dispatch/e2e/release-smoke.test.ts")
assert Path(changed).is_file()
compiler = Path(os.environ["BUN_TIMEOUT_TYPESCRIPT"])
phases = defaultdict(lambda: [0, 0.0, 0.0])

def timed(owner, key):
    original = getattr(owner, key)
    name = f"{owner.__name__}.{key}"
    def wrapper(*args, **kwargs):
        wall, cpu = time.monotonic(), time.process_time()
        try:
            return original(*args, **kwargs)
        finally:
            row = phases[name]
            row[0] += 1
            row[1] += time.monotonic() - wall
            row[2] += time.process_time() - cpu
            if owner is checker:
                print(f"{key}: +{time.monotonic() - wall:.3f}s", flush=True)
    setattr(owner, key, wrapper)

for owner, keys in ((checker, ("tracked_files", "tree_objects", "git_files", "source_candidates", "command_mock_inputs", "parse_sources", "wrap_imports", "reduce_imports")),
                    (checker.Tree, ("reaching", "closure")),
                    (RuleGraph, ("deps", "sources"))):
    for key in keys:
        if hasattr(owner, key):
            timed(owner, key)

def command(args, **kwargs):
    if args[:2] == ["git", "diff"]:
        return changed + "\0"
    return actual(args, **kwargs)

start = time.monotonic()
status = 0
with patch.object(subprocess, "check_output", command), patch.object(checker, "timeout_compiler", return_value=compiler):
    try:
        checker.check(graph, Path(scratch), base)
    except SystemExit as error:
        status = error.code
print(json.dumps({"status": status, "total_wall": round(time.monotonic() - start, 3), "phases": {key: [row[0], round(row[1], 3), round(row[2], 3)] for key, row in phases.items()}}, indent=2), flush=True)
sys.exit(status)
