#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
checker=$script_dir/required-cases-check.sh
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/required-cases.XXXXXX")
trap 'rm -rf "$work"' EXIT

target=//fixture/pkg:pkg_test
printf '{"%s": ["TestAlpha", "TestAlpha/one_case", "TestBravo"]}\n' "$target" > "$work/cases.json"
printf '%s\n' TestAlpha TestBravo TestCharlie TestStore TestStoreTwo > "$work/declared"
printf '%s\n' TestAlpha TestCharlie TestStore > "$work/shard-0"
printf '%s\n' TestBravo TestStoreTwo > "$work/shard-1"

failed=0
options=(--cases "$work/cases.json")
run() {
  local name=$1 want=$2 message=$3 shard=$4 cases=$5 got=0 out case_name label=$target variables=()
  shift 5
  {
    echo '<testsuites><testsuite name="fixture/pkg">'
    for case_name in $cases; do
      printf '<testcase classname="pkg" name="%s" time="0.01">%s</testcase>\n' "${case_name%:skipped}" \
        "$([[ $case_name != *:skipped ]] || printf '<skipped message="Skipped" type=""></skipped>')"
    done
    echo '</testsuite></testsuites>'
  } > "$work/test.xml"
  if [ "$shard" != none ]; then
    [ "$shard" = 0 ] || label=${target}_shard_$((shard + 1))
    variables=("GO_TEST_SHARD_TESTS=$work/shard-$shard" "GO_TEST_DECLARED_TESTS=$work/declared"
      "TEST_SHARD_INDEX=$shard" TEST_TOTAL_SHARDS=2)
  fi
  while [ "$1" != -- ]; do
    variables+=("$1")
    shift
  done
  shift
  out=$(env -i "PATH=$PATH" GO_TEST_WRAP_TESTV=1 "TEST_TARGET=$label" "XML_OUTPUT_FILE=$work/test.xml" "${variables[@]}" \
    "$checker" --name fixture-check "${options[@]}" -- "$work/inner.log" -test.paniconexit0 "$@" 2>&1) || got=$?
  if [ "$got" != "$want" ] || ! grep -Fq -- "$message" <<< "$out"; then
    printf '%s: exit %d, want %d and %s\n%s\n' "$name" "$got" "$want" "$message" "$out" >&2
    failed=1
  fi
}

whole='TestAlpha TestAlpha/one_case TestBravo TestCharlie TestStore TestStoreTwo'
first='TestAlpha TestAlpha/one_case TestCharlie'
store='^(TestStore|TestStoreTwo)$'

run "a whole run" 0 "all 3 required cases passed" none "$whole" --
run "a shard" 0 "all 2 required cases passed" 0 "$first TestStore" --
run "a shard that skips other tests" 0 "all 2 required cases passed" 0 "$first" -- -test.skip "$store"
run "the next shard that skips other tests" 0 "all 1 required cases passed" 1 "TestBravo" -- -test.skip "$store"

run "a skipped test in the report" 1 "unexpected: ['TestStore']" 0 "$first TestStore" -- -test.skip "$store"
run "a shard whose report lacks a test it does not skip" 1 "missing: ['TestCharlie']" 0 "TestAlpha TestAlpha/one_case" -- -test.skip "$store"
run "a required subtest missing from the report" 1 "missing passing assertions: TestAlpha/one_case" 0 "TestAlpha TestCharlie" -- -test.skip "$store"
run "a skip of a required test" 1 "-test.skip names required tests: TestAlpha" 0 "TestCharlie" -- -test.skip '^(TestAlpha|TestStore)$'
run "a skip of another shard's required test" 1 "-test.skip names required tests: TestBravo" 0 "$first" -- -test.skip '^(TestBravo|TestStore)$'
run "a skip of a test the binary lacks" 1 "-test.skip names tests missing from the binary: TestGone" 0 "$first" -- -test.skip '^(TestGone|TestStore)$'
run "a skip with no list of the binary's tests" 2 "-test.skip needs the binary's test inventory" none "$whole" -- -test.skip "$store"

filter="a test-name filter, instead of the complete assertions"
for pattern in TestStore '^TestStore$' '^(TestStore|TestStoreTwo)' '(TestStore|TestStoreTwo)$' '^(TestStore.*)$' '^(TestAlpha/one_case)$' '^(TestStore)$/^one$' '^()$' '^(TestStore|)$' ''; do
  run "the skip pattern '$pattern'" 1 "$filter" 0 "$first" -- -test.skip "$pattern"
done
run "a skip with no pattern" 1 "$filter" 0 "$first" -- -test.skip
run "two skips" 1 "$filter" 0 "$first" -- -test.skip "$store" -test.skip '^(TestCharlie)$'
for argument in "-test.skip=$store" "--test.skip=$store" "-test.run=^(TestAlpha)\$" "--test.run=^(TestAlpha)\$"; do
  run "the argument $argument" 1 "$filter" 0 "$first" -- "$argument"
done
run "--test.skip" 1 "$filter" 0 "$first" -- --test.skip "$store"
run "-test.run" 1 "$filter" 0 "$first" -- -test.run '^(TestAlpha|TestCharlie)$'
run "-test.run beside an allowed skip" 1 "$filter" 0 "$first" -- -test.skip "$store" -test.run '^(TestAlpha|TestCharlie)$'
run "--test_filter" 1 "TESTBRIDGE_TEST_ONLY=TestAlpha" 0 "$first" TESTBRIDGE_TEST_ONLY=TestAlpha -- -test.skip "$store"

child="$whole TestAlpha/planted:skipped"
other='TestAlpha TestAlpha/one_case TestBravo TestCharlie:skipped'
run "a skipped subtest of a required test, by default" 0 "all 3 required cases passed" none "$child" --
run "a skipped test no list names, by default" 0 "all 3 required cases passed" none "$other" --
run "a skipped required test, by default" 1 "skipped or failed: TestBravo" none 'TestAlpha TestAlpha/one_case TestBravo:skipped' --
options=()
run "no declaration, by default" 2 "--cases may be left out only with --refuse-skips" none "$whole" --

refused="skipped cases, which this check refuses:"
options=(--cases "$work/cases.json" --refuse-skips)
run "no skip, refusing skips" 0 "all 3 required cases passed, none of the 6 reported cases was skipped" none "$whole" --
run "a skipped subtest of a required test, refusing skips" 1 "$refused TestAlpha/planted" none "$child" --
run "a skipped test no list names, refusing skips" 1 "$refused TestCharlie" none "$other" --
run "a missing required case, refusing skips" 1 "missing passing assertions: TestBravo" none 'TestAlpha TestAlpha/one_case' --
printf '{"//fixture/pkg:other_test": ["TestAlpha"]}\n' > "$work/other.json"
options=(--cases "$work/other.json" --refuse-skips)
run "a declaration that does not name the target, refusing skips" 2 "names no required case of $target" none "$whole" --

options=(--refuse-skips)
run "no declaration and no skip" 0 "none of the 6 reported cases was skipped" none "$whole" --
run "no declaration and a skipped test" 1 "$refused TestCharlie" none "$other" --
run "no declaration and a skipped subtest" 1 "$refused TestAlpha/planted" none "$child" --
run "no declaration and no case" 1 "test.xml holds no passed case" none "" --
run "no declaration and a filter" 1 "$filter" none TestAlpha -- -test.run '^(TestAlpha)$'
run "no declaration, a shard that skips other tests" 0 "none of the 3 reported cases was skipped" 0 "$first" -- -test.skip "$store"
run "no declaration, a shard with a skipped subtest" 1 "$refused TestAlpha/planted" 0 "$first TestAlpha/planted:skipped" -- -test.skip "$store"
run "no declaration, a shard that lost a test" 1 "missing: ['TestCharlie']" 0 "TestAlpha TestAlpha/one_case" -- -test.skip "$store"
options=(--selected --refuse-skips)
run "no declaration, the target's own selection" 0 "none of the 1 reported cases was skipped" none TestBravo -- -test.skip '^(TestAlpha)$|^TestCharlie$/^one$'
run "no declaration, a skip in the target's own selection" 1 "$refused TestBravo/planted" none 'TestBravo TestBravo/planted:skipped' -- -test.skip '^(TestAlpha)$|^TestCharlie$/^one$'

exit "$failed"
