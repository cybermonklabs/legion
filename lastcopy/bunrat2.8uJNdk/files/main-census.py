import os
import subprocess
import sys
import time
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, os.environ.get("BAZEL_CHECKER_PATH", str(Path.cwd() / "bazel")))
from bazel_patterns import RuleGraph
from casecap import bun_timeouts as checker

base, rulefile, scratch = sys.argv[1:]
assert subprocess.check_output(["git", "rev-parse", base], text=True).strip() == base
graph = RuleGraph.load(rulefile)
tracked = checker.tracked_files(base)
assert len(graph.rules) > 0 and checker._CHECK_PATH in tracked
compiler = Path(os.environ["BUN_TIMEOUT_TYPESCRIPT"])
output = subprocess.check_output

def command(args, **kwargs):
    return "" if args[:2] == ["git", "diff"] else output(args, **kwargs)

reduce = checker.reduce_imports
unknown = []

def collect(scanned, inputs, ids, *args):
    reduced = reduce(scanned, inputs, ids, *args)
    unknown.extend(f"{path}:{call['line']}\t{call['kind']} {call['key']}\t{' '.join(call['raw'].split())}"
                   for path, key in ids["head"].items() for call in reduced[key]["calls"]
                   if call["raw"] is not None and call["resolved"] is None
                   and call["map"] is None and not call["passthrough"])
    return reduced

start = time.monotonic()
with (
    patch.object(subprocess, "check_output", command),
    patch.object(checker, "tracked_files", lambda rev=None: tracked.copy()),
    patch.object(checker, "registration_scope", return_value=None),
    patch.object(checker, "timeout_compiler", return_value=compiler),
    patch.object(checker, "reduce_imports", collect),
):
    print(f"Main source census: {base}; saved graph: {len(graph.rules)} rules", flush=True)
    checker.check(graph, Path(scratch), base)
if out := os.environ.get("OPAQUE_OUT"):
    Path(out).write_text("\n".join(sorted(unknown)) + "\n")
print(f"Unresolved operands: {len(unknown)}; {len({item.split(':', 1)[0] for item in unknown})} files", flush=True)
print(f"Local census wall: {time.monotonic() - start:.3f} s", flush=True)
