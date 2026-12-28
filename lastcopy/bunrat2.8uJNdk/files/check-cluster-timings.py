import re
import sys
from pathlib import Path

root, candidate, baseline = Path(sys.argv[1]), sys.argv[2], Path(sys.argv[3])
expected_tree = sys.argv[4] if len(sys.argv) > 4 else None
failed = []
trees = set()

def read(part, parent, name):
    return (parent / part / f"bun-timeout-helper-inventory-v2-{part}" / name).read_text()

for part in ("go", "ts"):
    try:
        identity = dict(line.split("=", 1) for line in read(part, root, "identity.log").splitlines())
        timing = dict(word.split("=", 1) for word in read(part, root, "result.log").split())
        log = read(part, root, "inventory.log").splitlines()
        previous = read(part, baseline, "inventory.log").splitlines()
        trees.add(identity["comparison_tree"])
        wall = int(timing["wall_ms"]) / 1000
        if identity["candidate"] != candidate or identity["part"] != part or timing["part"] != part:
            failed.append(f"{part}: wrong candidate or arm ({identity})")
        if not 0 < wall < 60:
            failed.append(f"{part}: whole stage exceeds the cost bound or has no timing ({wall:.3f}s)")
        pattern = ("^Bun timeout ratchet: no launch inputs or registration sources changed from "
                   if part == "go" else
                   r"^Bun timeout ratchet: compared [1-9][0-9]* commands and [1-9][0-9]* registration sources the change reaches with ")
        summaries = [line for line in log if re.search(pattern, line)]
        if len(summaries) != 1 or not summaries[0].endswith(identity["comparison_base"]):
            failed.append(f"{part}: missing or inconsistent Bun summary: {summaries}")
        errors = {line for line in log if line.startswith("::error")}
        old_errors = {line for line in previous if line.startswith("::error")}
        if new_errors := errors - old_errors:
            failed.append(f"{part}: new diagnostics: {sorted(new_errors)}")
        if timing["exit"] != "0" and not (timing["exit"] == "1" and errors and errors <= old_errors):
            failed.append(f"{part}: unexpected inventory exit {timing['exit']}")
        print(f"{part}: {wall:.3f} s, exit {timing['exit']}, {len(errors)} diagnostics; {summaries}")
    except (OSError, KeyError, ValueError) as exc:
        failed.append(f"{part}: UNKNOWN: {exc}")

if len(trees) != 1:
    failed.append(f"expected one shared comparison tree, got {sorted(trees)}")
if expected_tree is not None and trees != {expected_tree}:
    failed.append(f"comparison tree {sorted(trees)} does not match the pinned tree {expected_tree}")
try:
    unit = read("ts", root, "bun-timeouts-test.log")
    action = re.search(r"^//bazel/casecap:bun_timeouts_test\s+PASSED in ([0-9.]+)s$", unit, re.M)
    if action and 0 < float(action[1]) < 60:
        print(f"uncached Bazel unit action: {action[1]} s")
    else:
        failed.append("TS: no passing uncached unit action under 60 seconds")
except OSError as exc:
    failed.append(f"TS: UNKNOWN: {exc}")
for problem in failed:
    print(problem, file=sys.stderr)
sys.exit(bool(failed))
