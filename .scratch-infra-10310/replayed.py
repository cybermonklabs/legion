"""Scratch only (INFRA-10310): read one daemon_rollback step log for TEST.

Usage: python3 -I replayed.py LOG NAME WANT(pass|fail) MESSAGE TEST VERSION
Prints REPLAYED lines: per schema run, the test's result lines and its lines from
migration_deployed_order_test.go (the test's only file), and the check's not-covered lines for it.
A log with a leading GitHub timestamp on each line is read the same.
"""

import re
import sys

path, name, want, message, test, version = sys.argv[1:7]
text = open(path, errors="replace").read()
text = re.sub(r"(?m)^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d+Z ", "", text)
compiled = "Compile previous daemon database tests"
markers = ["Run previous daemon database tests on the untouched release schema",
           "Run previous daemon database tests on the candidate-migrated schema"]
# compareReplay prints this line first, after both schema runs end; what follows is the check's summary.
summary = " not covered: asserts no newer migration exists\n"
if compiled not in text:
    print(f"REPLAYED {name} UNKNOWN: the step never compiled the previous daemon's tests")
    raise SystemExit(0)
starts = [text.find(m) for m in markers]
end = text.find(summary, max(starts))
if min(starts) < 0 or end < 0:
    print(f"REPLAYED {name} UNKNOWN: the log lacks a schema run or the check's summary: starts {starts}, summary at {end}")
    raise SystemExit(0)
end = text.rfind("\n", 0, end) + 1
sections = {"untouched": text[starts[0]:starts[1]], "candidate-migrated": text[starts[1]:end]}
ok = True
for schema, section in sections.items():
    results = re.findall(r"^--- (PASS|FAIL|SKIP): " + re.escape(test) + r" ", section, re.M)
    notes = re.findall(r"^\s+migration_deployed_order_test\.go:\d+: (.*)$", section, re.M)
    print(f"REPLAYED {name} {schema}: results {results}; lines {notes[:3]}")
    good = results == [want.upper()] and len(notes) > 0 and all(message in n for n in notes)
    print(f"REPLAYED {name} {schema} {'MATCH' if good else 'MISMATCH'} (want one {want.upper()} and only lines with {message!r})")
    ok &= good
covered = re.findall(r"^(?:\S*/)?" + re.escape(test) + r" not covered: .*$", text[end:], re.M)
print(f"REPLAYED {name} not-covered lines for the test: {covered}")
want_line = f"{test} not covered: fails on the untouched v{version} schema"
good = (covered and all(c.endswith(want_line) for c in covered)) if want == "fail" else not covered
print(f"REPLAYED {name} not-covered {'MATCH' if good else 'MISMATCH'} (want {repr(want_line) if want == 'fail' else 'none'})")
ok &= bool(good)
print(f"REPLAYED {name} {'MATCH' if ok else 'MISMATCH'} overall")
