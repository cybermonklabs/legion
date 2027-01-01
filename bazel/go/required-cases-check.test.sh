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
run() {
  local name=$1 want=$2 message=$3 shard=$4 cases=$5 got=0 out case_name label=$target variables=()
  shift 5
  {
    echo '<testsuites><testsuite name="fixture/pkg">'
    for case_name in $cases; do
      printf '<testcase classname="pkg" name="%s" time="0.01"></testcase>\n' "$case_name"
    done
    echo '</testsuite></testsuites>'
  } > "$work/test.xml"
  if [ "$shard" != none ]; then
    label=${target}_shard_$((shard + 1))
    variables=("GO_TEST_SHARD_TESTS=$work/shard-$shard" "GO_TEST_DECLARED_TESTS=$work/declared"
      "TEST_SHARD_INDEX=$shard" TEST_TOTAL_SHARDS=2)
  fi
  while [ "$1" != -- ]; do
    variables+=("$1")
    shift
  done
  shift
  out=$(env -i "PATH=$PATH" GO_TEST_WRAP_TESTV=1 "TEST_TARGET=$label" "XML_OUTPUT_FILE=$work/test.xml" "${variables[@]}" \
    "$checker" --name fixture-check --cases "$work/cases.json" -- "$work/inner.log" -test.paniconexit0 "$@" 2>&1) || got=$?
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

run "a first shard under the name of the whole test" 2 "target label does not name shard 1" 0 "$first TestStore" "TEST_TARGET=$target" --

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

# A tagged test's wrapper gives -test.run <the tag's tests> and exports it as GO_TEST_TAG_SELECTOR.
tag='^(TestAlpha|TestBravo|TestStore)$'
tagged=("GO_TEST_TAG_SELECTOR=$tag")
run "a tagged shard" 0 "all 2 required cases passed" 0 "TestAlpha TestAlpha/one_case TestStore" "${tagged[@]}" -- -test.run "$tag"
run "the next tagged shard" 0 "all 1 required cases passed" 1 "TestBravo" "${tagged[@]}" -- -test.run "$tag"
run "a tagged whole run" 0 "all 3 required cases passed" none "TestAlpha TestAlpha/one_case TestBravo TestStore" "${tagged[@]}" -- -test.run "$tag"
run "a tag that selects no required test" 1 "required tests the tag does not select: TestBravo" 0 "TestAlpha TestAlpha/one_case TestStore" \
  'GO_TEST_TAG_SELECTOR=^(TestAlpha|TestStore)$' -- -test.run '^(TestAlpha|TestStore)$'
run "a tagged shard whose report lacks a required case" 1 "missing passing assertions: TestAlpha/one_case" 0 "TestAlpha TestStore" "${tagged[@]}" -- -test.run "$tag"
run "a tagged shard whose report holds an untagged test" 1 "unexpected: ['TestCharlie']" 0 "TestAlpha TestAlpha/one_case TestCharlie TestStore" "${tagged[@]}" -- -test.run "$tag"
run "a caller's -test.run beside the tag's" 1 "$filter" 0 "TestAlpha TestAlpha/one_case" "${tagged[@]}" -- -test.run "$tag" -test.run '^(TestAlpha)$'
run "a -test.run that is not the tag's selector" 1 "$filter" 0 "TestAlpha TestAlpha/one_case TestStore" "${tagged[@]}" -- -test.run '^(TestAlpha|TestBravo)$'
run "a tag selector that is no list of whole names" 2 "is not one list of whole test names" 0 "TestAlpha TestAlpha/one_case TestStore" 'GO_TEST_TAG_SELECTOR=^TestA' -- -test.run '^TestA'
run "the tag's selector with no GO_TEST_TAG_SELECTOR" 1 "$filter" 0 "TestAlpha TestAlpha/one_case TestStore" -- -test.run "$tag"
run "a selector taken out by the caller's script" 0 "all 3 required cases passed" none "$whole" "${tagged[@]}" --

exit "$failed"
