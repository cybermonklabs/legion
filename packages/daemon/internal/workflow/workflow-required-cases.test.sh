#!/usr/bin/env bash
# Exercise workflow_test's check against its declaration, including a missing regression result.
set -euo pipefail

checker=./${1:?expected the required-cases check rootpath}
cases=packages/daemon/internal/workflow/held-merge-close.json
target=//packages/daemon/internal/workflow:workflow_test
regression=TestANewFailedCheckJoinsTheOpenChangeInTheSameRead
work=${TEST_TMPDIR:?Bazel sets TEST_TMPDIR}/workflow-required-cases
mkdir -p "$work"

python3 - "$cases" "$target" "$regression" "$work" <<'PY'
import json
import pathlib
import sys
import xml.etree.ElementTree as ET

path, target, regression, out = sys.argv[1:]
with open(path) as source:
    declarations = json.load(source)
assert set(declarations) == {target}, declarations.keys()
cases = declarations[target]
assert len(cases) == len(set(cases)) == 147, "workflow proof must have 147 distinct cases"
# The first proof is followed by the regression proof in the declaration.
assert cases.index(regression) == 14, "expected 14 held-merge-close and 133 regression cases"
assert cases[13] == "TestAStoppedTasksPullRequestMovesNoTaskAndItsMergeIsTheIssuesMerge/a_stopped_at_its_merge"
assert cases[-1] == "TestASecondFailOfTheSameCheckJoinsTheOpenChange"
assert len(cases[14:]) == 133

def report(name, selected=cases, omitted=None, skipped=None):
    root = ET.Element("testsuites")
    suite = ET.SubElement(root, "testsuite")
    for case in selected:
        if case != omitted:
            element = ET.SubElement(suite, "testcase", name=case)
            if case == skipped:
                ET.SubElement(element, "skipped")
    ET.ElementTree(root).write(pathlib.Path(out) / name, encoding="utf-8")

report("passed.xml")
report("missing.xml", omitted=regression)
report("skipped.xml", skipped=regression)

work = pathlib.Path(out)
parents = {case.split("/", 1)[0] for case in cases}
other_parents = parents - {regression}
shard_cases = [case for case in cases if case.split("/", 1)[0] == regression]
regression_case = regression + "/J01_resolved_A_new_B"

for name, tests in {
    "declared": parents,
    "incomplete-declaration": other_parents,
    "shard": {regression},
    "other-shard": other_parents,
}.items():
    (work / (name + ".txt")).write_text("".join(test + "\n" for test in sorted(tests)))
report("shard.xml", selected=shard_cases)
report("missing-in-shard.xml", selected=shard_cases, omitted=regression_case)
report("other-shard.xml", selected=[case for case in cases if case not in shard_cases])
PY

run_check() {
  local report=$1
  shift
  env -i "PATH=$PATH" "TEST_SRCDIR=$TEST_SRCDIR" "GO_TEST_WRAP_TESTV=1" \
    "TEST_TARGET=$target" "XML_OUTPUT_FILE=$work/$report.xml" \
    "$checker" "$work/inner.log" "$@"
}

run_check passed > "$work/passed.out"
grep -Fq -- "all 147 required cases passed" "$work/passed.out"

status=0
run_check missing > "$work/missing.out" 2> "$work/missing.err" || status=$?
[[ $status == 1 ]]
grep -Fq -- "missing passing assertions: $regression" "$work/missing.err"

status=0
run_check skipped > "$work/skipped.out" 2> "$work/skipped.err" || status=$?
[[ $status == 1 ]]
grep -Fq -- "required assertions were skipped or failed: $regression" "$work/skipped.err"

status=0
run_check passed -test.run=TestANewFailedCheckJoinsTheOpenChangeInTheSameRead > "$work/filter.out" 2> "$work/filter.err" || status=$?
[[ $status == 1 ]]
grep -Fq -- "a test-name filter" "$work/filter.err"

echo "workflow proof requires 14 held-merge-close and 133 regression cases, and refuses missing, skipped or filtered results"

run_shard() {
  local report=$1 shard_list=$2 declared_list=$3
  env -i "PATH=$PATH" "TEST_SRCDIR=$TEST_SRCDIR" "GO_TEST_WRAP_TESTV=1" \
    "TEST_TARGET=${target}_shard_2" "XML_OUTPUT_FILE=$work/$report.xml" \
    "TEST_TOTAL_SHARDS=2" "TEST_SHARD_INDEX=1" \
    "GO_TEST_SHARD_TESTS=$work/$shard_list.txt" "GO_TEST_DECLARED_TESTS=$work/$declared_list.txt" \
    "$checker" "$work/inner.log"
}

status=0
run_shard missing-in-shard shard declared > "$work/shard-missing.out" 2> "$work/shard-missing.err" || status=$?
[[ $status == 1 ]]
grep -Fq -- "missing passing assertions: $regression/J01_resolved_A_new_B" "$work/shard-missing.err"

status=0
run_shard other-shard other-shard incomplete-declaration > "$work/removed.out" 2> "$work/removed.err" || status=$?
[[ $status == 1 ]]
grep -Fq -- "required tests missing from the binary: $regression" "$work/removed.err"

status=0
run_shard other-shard shard declared > "$work/wrong-shard.out" 2> "$work/wrong-shard.err" || status=$?
[[ $status == 1 ]]
grep -Fq -- "test.xml does not match the shard's test list" "$work/wrong-shard.err"

run_shard shard shard declared > "$work/shard.out"
grep -Fq -- "${target}_shard_2: all" "$work/shard.out"
run_shard other-shard other-shard declared > "$work/other-shard.out"
grep -Fq -- "${target}_shard_2: all" "$work/other-shard.out"

echo "each shard requires its own cases and refuses a missing subtest, a removed parent test, or the wrong report"
