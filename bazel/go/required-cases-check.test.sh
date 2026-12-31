#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
checker=$script_dir/required-cases-check.sh
judge=$(realpath "${1:?usage: required-cases-check.test.sh <requiredcases>}")
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/required-cases.XXXXXX")
trap 'rm -rf "$work"' EXIT

target=//fixture/pkg:pkg_test
printf '{"%s": ["TestAlpha", "TestAlpha/one_case", "TestBravo"]}\n' "$target" > "$work/cases.json"
printf '%s\n' TestAlpha TestBravo TestCharlie TestStore TestStoreTwo > "$work/declared"
printf '%s\n' TestAlpha TestCharlie TestStore > "$work/shard-0"
printf '%s\n' TestBravo TestStoreTwo > "$work/shard-1"

failed=0
run() {
  local name=$1 want=$2 message=$3 shard=$4 cases=$5 got=0 out case_name label=$target variables=() judged=$judge
  shift 5
  {
    echo '<testsuites><testsuite name="fixture/pkg">'
    for case_name in $cases; do
      case $case_name in
        !*) printf '<testcase classname="pkg" name="%s" time="0.01"><failure message="Failed"></failure></testcase>\n' "${case_name#!}" ;;
        '~'*) printf '<testcase classname="pkg" name="%s" time="0.01"><skipped message="Skipped"></skipped></testcase>\n' "${case_name#'~'}" ;;
        *) printf '<testcase classname="pkg" name="%s" time="0.01"></testcase>\n' "$case_name" ;;
      esac
    done
    echo '</testsuite></testsuites>'
  } > "$work/test.xml"
  if [ "$shard" != none ]; then
    [ "$shard" = 0 ] || label=${target}_shard_$((shard + 1))
    variables=("GO_TEST_SHARD_TESTS=$work/shard-$shard" "GO_TEST_DECLARED_TESTS=$work/declared"
      "TEST_SHARD_INDEX=$shard" TEST_TOTAL_SHARDS=2)
  fi
  while [ "$1" != -- ]; do
    case $1 in
      REPORT=*) printf '%s\n' "${1#REPORT=}" > "$work/test.xml" ;;
      JUDGE=*) judged=${1#JUDGE=} ;;
      TEST_TARGET=*) label=${1#TEST_TARGET=} ;;
      *) variables+=("$1") ;;
    esac
    shift
  done
  shift
  out=$(env -i "PATH=$PATH" GO_TEST_WRAP_TESTV=1 "TEST_TARGET=$label" "XML_OUTPUT_FILE=$work/test.xml" "${variables[@]}" \
    "$checker" --name fixture-check --cases "$work/cases.json" --judge "$judged" -- "$work/inner.log" -test.paniconexit0 "$@" 2>&1) || got=$?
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

run "a failed required case" 1 "required assertions were skipped or failed: TestBravo" none "TestAlpha TestAlpha/one_case !TestBravo TestCharlie TestStore TestStoreTwo" --
run "a skipped required subtest" 1 "required assertions were skipped or failed: TestAlpha/one_case" none "TestAlpha ~TestAlpha/one_case TestBravo" --
run "a failed case the declaration does not require" 0 "all 3 required cases passed" none "TestAlpha TestAlpha/one_case TestBravo !TestCharlie" --
run "a required case missing from a whole run" 1 "missing passing assertions: TestBravo" none "TestAlpha TestAlpha/one_case TestCharlie" --
run "a repeated testcase" 2 "has an unnamed or repeated testcase 'TestAlpha'" none "$whole TestAlpha" --
run "an unnamed testcase" 2 "has an unnamed or repeated testcase None" none "$whole" REPORT='<testsuites><testsuite><testcase classname="pkg"></testcase></testsuite></testsuites>' --
run "a report that is not rules_go's" 2 "is not rules_go's testsuites report" none "$whole" REPORT='<testsuite><testcase name="TestAlpha"></testcase></testsuite>' --
run "a report that does not parse" 2 "cannot read rules_go's test.xml" none "$whole" REPORT='<testsuites><testsuite>' --
run "a target the declaration does not name" 2 "names no required case of //fixture/pkg:other_test" none "$whole" TEST_TARGET=//fixture/pkg:other_test --
run "a check whose runfiles lack the judge" 2 "no requiredcases judge at $work/absent" none "$whole" JUDGE="$work/absent" --

exit "$failed"
