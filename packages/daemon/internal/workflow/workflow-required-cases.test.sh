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
assert len(cases) == len(set(cases)) == 160, "workflow proof must have 160 distinct cases"
# The first proof is followed by the regression proof, then by the check-state cases.
assert cases.index(regression) == 14, "expected 14 held-merge-close, 133 regression and 13 check-state cases"
assert cases[13] == "TestAStoppedTasksPullRequestMovesNoTaskAndItsMergeIsTheIssuesMerge/a_stopped_at_its_merge"
assert cases[146] == "TestASecondFailOfTheSameCheckJoinsTheOpenChange"
assert len(cases[14:147]) == 133
assert cases[147] == "TestOnlyTheStateEventMovesTheTester"
assert cases[-1] == "TestAnUnmetFenceAtAJointStepTellsTheArchitectOnceAndMovesNothing"

def report(name, omitted=None, skipped=None):
    root = ET.Element("testsuites")
    suite = ET.SubElement(root, "testsuite")
    for case in cases:
        if case != omitted:
            element = ET.SubElement(suite, "testcase", name=case)
            if case == skipped:
                ET.SubElement(element, "skipped")
    ET.ElementTree(root).write(pathlib.Path(out) / name, encoding="utf-8")

report("passed.xml")
report("missing.xml", omitted=regression)
report("skipped.xml", skipped=regression)
PY

run_check() {
  local report=$1
  shift
  env -i "PATH=$PATH" "TEST_SRCDIR=$TEST_SRCDIR" "GO_TEST_WRAP_TESTV=1" \
    "TEST_TARGET=$target" "XML_OUTPUT_FILE=$work/$report.xml" \
    "$checker" "$work/inner.log" "$@"
}

run_check passed > "$work/passed.out"
grep -Fq -- "all 160 required cases passed" "$work/passed.out"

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

echo "workflow proof requires 14 held-merge-close, 133 regression and 13 check-state cases, and refuses missing, skipped or filtered results"
