#!/usr/bin/env bash
# Under 2 s of deliberate wall-clock work. Fake clocks cannot exercise Bun's real timeout.
set -euo pipefail
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
runfiles=$scratch/runfiles
mkdir -p "$runfiles/_main/bazel/bun" "$runfiles/_main/pkg"
ln -s "$TEST_SRCDIR/$BUN_CAP_TEST_BUN" "$runfiles/bun"
ln -s "$TEST_SRCDIR/$BUN_CAP_TEST_CHECKER" "$runfiles/check"
printf 'test\nbun test --timeout 80000\n' > "$runfiles/script"
ln -s "$TEST_SRCDIR/_main/bazel/bun/case-caps.ts" "$runfiles/_main/bazel/bun/case-caps.ts"
ln -s "$TEST_SRCDIR/_main/bazel/bun/case-table-title.ts" "$runfiles/_main/bazel/bun/case-table-title.ts"
runner="$TEST_SRCDIR/_main/bazel/bun/runner.sh"
printf '%s\t2\n' '["pkg/mixed.test.ts","controltitle"]' \
  '["pkg/mixed.test.ts","dollar $afalse","body"]' \
  '["pkg/mixed.test.ts","nested","seeded"]' > "$runfiles/_main/fragment.tsv"
cat > "$runfiles/_main/pkg/mixed.test.ts" <<'EOF'
import { beforeAll, describe, test } from 'bun:test';
let ready = false;
beforeAll(async () => { await Bun.sleep(180); ready = true; }, 2000);
describe('nested', () => {
  test.each(['seeded'])('%s', async () => {
    if (!ready) throw new Error('the retained hook never completed');
    await Bun.sleep(180);
  });
  test('new native timeout', () => Bun.sleep(180));
  test('new reported timeout', {timeout: 2000}, () => Bun.sleep(180));
  test('premature exit', () => process.exit(0));
});
describe.each([[{a: null, b: false}], [{a: "another", b: true}]])('dollar $a:$b', () => {
  test('body', () => Bun.sleep(180));
});
test.each([["control\vtitle"], ["different title"]])('%s', () => Bun.sleep(180));
EOF

run() (
  export TEST_SRCDIR=$runfiles TEST_TMPDIR=$scratch/$1 XML_OUTPUT_FILE=$scratch/$1.xml
  export LEGION_CASE_CAPS=_main/fragment.tsv LEGION_CASE_CAP_TARGET=//pkg:mixed
  mkdir "$TEST_TMPDIR"
  shift
  bash "$runner" bun - pkg --junit --case-cap-checker check script _main/bazel/bun/case-caps.ts -- bun run test --timeout=100 "$@"
)
run seeded --test-name-pattern '^nested seeded$'
run dollar --test-name-pattern '^dollar \$afalse body$'
grep -F 'name="dollar $afalse"' "$scratch/dollar.xml"
run control --test-name-pattern '^control.title$'
grep -F 'name="controltitle"' "$scratch/control.xml"

# Get expected labels from the pinned Bun itself. No case in the fixture may run.
title_status=0
TITLE_EXPECTED="$scratch/emulated.json" "$runfiles/bun" test \
  "$TEST_SRCDIR/_main/bazel/bun/case-table-title.fixture.ts" --test-name-pattern='^$' \
  --reporter=junit "--reporter-outfile=$scratch/native-titles.xml" || title_status=$?
[ "$title_status" -eq 1 ]
python3 - "$scratch" <<'PY'
import json
import sys
import xml.etree.ElementTree as ET
from pathlib import Path

root = Path(sys.argv[1])
report = ET.parse(root / "native-titles.xml").getroot()
assert report.tag == "testsuites" and report.get("name") == "bun test" and report.get("failures") == "0"
expected = json.loads((root / "emulated.json").read_text())
native = {}
for suite in report.findall("./testsuite/testsuite"):
    rows = suite.findall("testcase")
    assert all(row.find("skipped") is not None and row.get("time") == "0" for row in rows)
    native[suite.attrib["name"]] = [row.attrib["name"] for row in rows]
assert native.keys() == expected.keys()
for suite, titles in native.items():
    assert titles == expected[suite], (suite, titles, expected[suite])
assert sum(map(len, native.values())) == int(report.attrib["tests"]) > 500
print(f"native Bun agrees with all {report.attrib['tests']} generated titles")
PY

if run native --test-name-pattern 'new native timeout' > "$scratch/native.log" 2>&1; then
  echo 'native Bun accepted an unlisted case that crossed its default' >&2
  exit 1
fi
if run reported --test-name-pattern 'new reported timeout' > "$scratch/reported.log" 2>&1; then
  echo 'the Bazel runner suppressed a case-cap checker failure' >&2
  exit 1
fi
grep -F 'timed out after 100ms' "$scratch/native.log"
grep -F 'Bun command default' "$scratch/reported.log"
grep -F 'new reported timeout' "$scratch/reported.xml"
if run missing --test-name-pattern 'premature exit' > "$scratch/missing.log" 2>&1; then
  echo 'the Bazel runner accepted a successful command with no producer report' >&2
  exit 1
fi
grep -F 'instrumentation' "$scratch/missing.log"
if run retry --retry=1 > "$scratch/retry.log" 2>&1; then
  echo 'the Bazel runner accepted a retry declaration' >&2
  exit 1
fi
grep -F -- '--retry=1 is not allowed' "$scratch/retry.log"
printf 'test\nbun test && bun test\n' > "$runfiles/script"
if run command > "$scratch/command.log" 2>&1; then
  echo 'the Bazel runner accepted a shell command instead of one literal Bun test' >&2
  exit 1
fi
grep -F 'not one literal bun test command' "$scratch/command.log"
