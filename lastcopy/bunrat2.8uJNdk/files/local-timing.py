import os
import subprocess
import sys
import time
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path.cwd() / "bazel"))
from bazel_patterns import RuleGraph
from casecap import bun_timeouts as checker

rules, scratch = sys.argv[1:]
start = time.monotonic()
graph = RuleGraph.load(rules)
base = subprocess.check_output(["git", "rev-parse", "HEAD"], text=True).strip()
print(f"saved graph: {len(graph.rules)} rules; loaded in {time.monotonic() - start:.3f}s", flush=True)
assert graph.rules
output = subprocess.check_output
compiler = Path(os.environ["BUN_TIMEOUT_TYPESCRIPT"])
for part, path in [("go", "bazel/casecap/check.go"), ("ts", "packages/dispatch/e2e/release-smoke.test.ts"), ("full", "bazel/casecap/bun_timeouts.py")]:
    assert Path(path).is_file()
    def command(args, **kwargs):
        if args[:2] == ["git", "diff"]:
            return path + "\0"
        return output(args, **kwargs)
    start = time.monotonic()
    status = 0
    with patch.object(subprocess, "check_output", command), patch.object(checker, "timeout_compiler", lambda: compiler):
        try:
            checker.check(graph, Path(scratch), base)
        except SystemExit as exit:
            status = exit.code
    print(f"{part}: status={status} wall={time.monotonic() - start:.3f}s", flush=True)
