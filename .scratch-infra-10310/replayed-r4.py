"""Scratch only (INFRA-10310, #21073 round 2): read one daemon_rollback step log for the launch test,
the count line and the fence test.

Usage: python3 -I replayed-r4.py LOG NAME WANT(pass|fail) MESSAGE SUMMARY VERSION
SUMMARY is the expected short test names, comma-separated, in the order the count line gives them
(or "-" for a count of 0). The count line must use the singular form for one name and the plural
form otherwise. Prints REPLAYED lines. A log with a leading GitHub timestamp on each line is read the same.
"""

import re
import sys

path, name, want, message, summary, version = sys.argv[1:7]
test = "TestALaunchFromBeforeTheUpgradeIsMarkedAndTheFirstRecordedBranchStands"
store = "github.com/sjawhar/legion/daemon/internal/store/"
many = " previous daemon tests, subtests or package outputs fail the same way on both schemas, so the replay does not cover them"
one = " previous daemon test, subtest or package output fails the same way on both schemas, so the replay does not cover it"
text = open(path, errors="replace").read()
text = re.sub(r"(?m)^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d+Z ", "", text)
markers = ["Run previous daemon database tests on the untouched release schema",
           "Run previous daemon database tests on the candidate-migrated schema"]
end_marker = " not covered: asserts no newer migration exists\n"
if "Compile previous daemon database tests" not in text:
    print(f"REPLAYED {name} UNKNOWN: the step never compiled the previous daemon's tests")
    raise SystemExit(0)
starts = [text.find(m) for m in markers]
end = text.find(end_marker, max(starts))
if min(starts) < 0 or end < 0:
    print(f"REPLAYED {name} UNKNOWN: the log lacks a schema run or the check's comparison: starts {starts}, comparison at {end}")
    raise SystemExit(0)
end = text.rfind("\n", 0, end) + 1
sections = {"untouched": text[starts[0]:starts[1]], "candidate-migrated": text[starts[1]:end]}
ok = True
for schema, section in sections.items():
    results = re.findall(r"^--- (PASS|FAIL|SKIP): " + re.escape(test) + r" ", section, re.M)
    notes = re.findall(r"^\s+task_launch_branch_test\.go:\d+: (.*)$", section, re.M)
    print(f"REPLAYED {name} {schema}: results {results}; lines {notes[:3]}")
    good = results == [want.upper()] and (all(message in n for n in notes) and len(notes) > 0 if want == "fail" else not notes)
    print(f"REPLAYED {name} {schema} {'MATCH' if good else 'MISMATCH'} (want one {want.upper()}" + (f" and only lines with {message!r})" if want == "fail" else " and no line)"))
    ok &= good
comparison = text[end:]
covered = re.findall(r"^(?:\S*/)?" + re.escape(test) + r" not covered: .*$", comparison, re.M)
want_line = f"{store}{test} not covered: fails on the untouched v{version} schema"
good = covered == [want_line] if want == "fail" else not covered
print(f"REPLAYED {name} launch not-covered lines: {covered} -> {'MATCH' if good else 'MISMATCH'}")
ok &= good
form = r"(\d+)(" + re.escape(many) + "|" + re.escape(one) + r")(?:: (.*))?$"
counts = re.findall(r"^" + form, comparison, re.M)
warnings = re.findall(r"^::warning title=Daemon rollback replay::" + form, comparison, re.M)
old = re.findall(r"^\d+ previous daemon tests or package outputs fail.*$", comparison, re.M)
print(f"REPLAYED {name} count lines: {counts}; warning lines: {warnings}; lines in the old wording: {len(old)}")
names = [] if summary == "-" else [store + n for n in summary.split(",")]
expected = (str(len(names)), one if len(names) == 1 else many, ", ".join(names))
good = counts == [expected] and warnings == ([expected] if names else []) and not old
print(f"REPLAYED {name} count {'MATCH' if good else 'MISMATCH'} (want one count line {expected[0]}{expected[1]}: {expected[2] or '-'}, and {'the same warning' if names else 'no warning'})")
ok &= good
fence = re.findall(r"^\s+fence_test\.go:\d+: .*replay_probe_rows.*$", text, re.M)
good = not fence
print(f"REPLAYED {name} fence-test lines about the probe table: {fence[:2]} -> {'MATCH' if good else 'MISMATCH'} (want none)")
ok &= good
print(f"REPLAYED {name} {'MATCH' if ok else 'MISMATCH'} overall")
