#!/usr/bin/env bash
# Harness for bazel/go/required-cases-check.sh, the check (bazel/go/defs.bzl, `check`) a Go test
# runs after its tests pass to hold its declared cases, over fixture test.xml reports in the shape
# rules_go writes:
#   passed          every declared case of the target passed, a subtest spelt with underscores;
#                   an undeclared case that failed is not the proof's, and TEST_TARGET's @@ is
#                   dropped;
#   missing         a declared case not in the report, as when it was renamed or removed;
#   skipped, failed, error
#                   a declared case that skipped, failed or erred;
#   filtered        each spelling of -test.run and -test.skip among the test's arguments, and
#                   TESTBRIDGE_TEST_ONLY, which --test_filter sets, refused before the report is read;
#   refused env     a variable the declaration's check refuses (--refuse-env), set, is refused; a
#                   variable it does not name is not;
#   unjudged        without GO_TEST_WRAP_TESTV=1 the report holds no passed case: in CI that fails,
#                   elsewhere the check says so and passes;
#   cannot judge    a target the declaration does not name, an unreadable report, a report that is
#                   not a testsuites document, a repeated case, and a call without the test log.
#
# Run from anywhere: bash bazel/go/required-cases-check.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
checker=$script_dir/required-cases-check.sh

# The reporter of .github/scripts/test-lib.sh, which only the harnesses of //bazel may hold.
PASS=0
FAIL=0
check() {
  if [ "$2" = true ]; then
    echo "  PASS: $1"
    PASS=$((PASS + 1))
  else
    echo "  FAIL: $1"
    FAIL=$((FAIL + 1))
  fi
}
is() { [ "$1" = "$2" ] && echo true || echo false; }
contains() { grep -qF -- "$2" <<< "$1" && echo true || echo false; }
summary() {
  echo
  echo "Results: $PASS passed, $FAIL failed"
  [ "$FAIL" -eq 0 ] || exit 1
  echo "PASS: $1"
}

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

target=//fixture/pkg:pkg_test
cat > "$work/cases.json" <<JSON
{
  "$target": [
    "TestAlpha",
    "TestAlpha/one_case",
    "TestBravo"
  ],
  "//fixture/other:other_test": ["TestOther"]
}
JSON

# report <file> <case>[=skipped|=failure|=error]...: a rules_go testsuites report holding each
# case, with the given element inside it.
report() {
  local file=$1 entry name state
  shift
  {
    echo '<testsuites><testsuite name="fixture/pkg">'
    for entry in "$@"; do
      name=${entry%%=*}
      state=
      [ "$entry" = "$name" ] || state=${entry#*=}
      if [ -n "$state" ]; then
        echo "<testcase classname=\"pkg\" name=\"$name\" time=\"0.01\"><$state message=\"fixture\"></$state></testcase>"
      else
        echo "<testcase classname=\"pkg\" name=\"$name\" time=\"0.01\"></testcase>"
      fi
    done
    echo '</testsuite></testsuites>'
  } > "$file"
}
report "$work/passed.xml" TestAlpha TestAlpha/one_case TestBravo TestUndeclared=failure

# run <name> [<variable>=<value>...] -- [<check option>...] -- <check argument>...: runs the check
# with only PATH, the given variables and GO_TEST_WRAP_TESTV=1, TEST_TARGET=$target and
# XML_OUTPUT_FILE=$work/passed.xml unless given; its stderr in $work/<name>.err, its stdout in
# $work/<name>.out and its status in $work/<name>.status.
run() {
  local name=$1 status=0
  shift
  local variables=(GO_TEST_WRAP_TESTV=1 "TEST_TARGET=$target" "XML_OUTPUT_FILE=$work/passed.xml")
  while [ "$1" != -- ]; do
    variables+=("$1")
    shift
  done
  shift
  env -i "PATH=$PATH" "${variables[@]}" "$checker" --name fixture-check --cases "$work/cases.json" "$@" \
    > "$work/$name.out" 2> "$work/$name.err" || status=$?
  echo "$status" > "$work/$name.status"
}
status() { cat "$work/$1.status"; }
err() { cat "$work/$1.err"; }

echo "passed"
run passed -- -- "$work/inner.log" -test.v -test.timeout=900s
check "it passes" "$(is "$(status passed)" 0)"
check "it counts the declared cases on stdout" "$(contains "$(cat "$work/passed.out")" "fixture-check: $target: all 3 required cases passed")"
run passed_at "TEST_TARGET=@@$target" -- -- "$work/inner.log"
check "TEST_TARGET's @@ is dropped" "$(is "$(status passed_at)" 0)"
run passed_at_one "TEST_TARGET=@$target" -- -- "$work/inner.log"
check "TEST_TARGET's @ is dropped" "$(is "$(status passed_at_one)" 0)"

echo "missing"
report "$work/missing.xml" TestAlpha TestBravo
run missing "XML_OUTPUT_FILE=$work/missing.xml" -- -- "$work/inner.log"
check "it fails" "$(is "$(status missing)" 1)"
check "it names the missing case" "$(contains "$(err missing)" "fixture-check: $target: missing passing assertions: TestAlpha/one_case")"

for state in skipped failure error; do
  echo "$state"
  report "$work/$state.xml" TestAlpha TestAlpha/one_case "TestBravo=$state"
  run "$state" "XML_OUTPUT_FILE=$work/$state.xml" -- -- "$work/inner.log"
  check "it fails" "$(is "$(status "$state")" 1)"
  check "it names the case" "$(contains "$(err "$state")" "fixture-check: $target: required assertions were skipped or failed: TestBravo")"
done

echo "filtered"
for spelling in "-test.run ^TestAlpha\$" "-test.run=^TestAlpha\$" "--test.run ^TestAlpha\$" "--test.run=^TestAlpha\$" \
  "-test.skip ^TestBravo\$" "-test.skip=^TestBravo\$" "--test.skip ^TestBravo\$" "--test.skip=^TestBravo\$"; do
  read -r -a filter <<< "$spelling"
  run filtered -- -- "$work/inner.log" -test.v "${filter[@]}"
  check "${filter[0]} is refused" "$(is "$(status filtered)" 1)"
  check "${filter[0]} is named as a test-name filter" \
    "$(contains "$(err filtered)" "fixture-check: the test ran with ${filter[0]}, a test-name filter, instead of the complete assertions")"
done
run bridge TESTBRIDGE_TEST_ONLY=TestAlpha -- -- "$work/inner.log"
check "TESTBRIDGE_TEST_ONLY is refused" "$(is "$(status bridge)" 1)"
check "it names --test_filter" \
  "$(contains "$(err bridge)" "fixture-check: the test ran with TESTBRIDGE_TEST_ONLY=TestAlpha (--test_filter), a test-name filter, instead of the complete assertions")"
run bridge_unread "XML_OUTPUT_FILE=$work/absent.xml" TESTBRIDGE_TEST_ONLY=TestAlpha -- -- "$work/inner.log"
check "a filter is refused before the report is read" "$(is "$(status bridge_unread)" 1)"

echo "refused env"
run render PRODUCTION_RENDER_OUT=/out -- --refuse-env PRODUCTION_RENDER_OUT -- "$work/inner.log"
check "a refused variable fails it" "$(is "$(status render)" 1)"
check "it names the variable" \
  "$(contains "$(err render)" "fixture-check: the test ran with PRODUCTION_RENDER_OUT set, which the proof refuses")"
run render_second OTHER_OUT=1 -- --refuse-env PRODUCTION_RENDER_OUT --refuse-env OTHER_OUT -- "$work/inner.log"
check "each refused variable is held" "$(is "$(status render_second)" 1)"
run render_empty PRODUCTION_RENDER_OUT= -- --refuse-env PRODUCTION_RENDER_OUT -- "$work/inner.log"
check "an empty refused variable is not set" "$(is "$(status render_empty)" 0)"
run render_unrefused PRODUCTION_RENDER_OUT=/out -- -- "$work/inner.log"
check "a variable the check does not refuse passes" "$(is "$(status render_unrefused)" 0)"

echo "unjudged"
run unjudged_ci GO_TEST_WRAP_TESTV= CI=true -- -- "$work/inner.log"
check "in CI it cannot judge" "$(is "$(status unjudged_ci)" 2)"
check "it names --config=ci" "$(contains "$(err unjudged_ci)" "CI runs bazel test with --config=ci, which sets it")"
run unjudged GO_TEST_WRAP_TESTV= TESTBRIDGE_TEST_ONLY=TestAlpha -- -- "$work/inner.log"
check "elsewhere it passes" "$(is "$(status unjudged)" 0)"
check "it says the proof is not judged" \
  "$(contains "$(err unjudged)" "fixture-check: GO_TEST_WRAP_TESTV is not 1 outside CI, so the proof is not judged; run with --config=ci to judge it")"

echo "cannot judge"
run undeclared TEST_TARGET=//fixture/pkg:third_test -- -- "$work/inner.log"
check "a target the declaration does not name cannot be judged" "$(is "$(status undeclared)" 2)"
check "it names the declaration and the target" \
  "$(contains "$(err undeclared)" "fixture-check: $work/cases.json names no required case of //fixture/pkg:third_test")"
run unreadable "XML_OUTPUT_FILE=$work/absent.xml" -- -- "$work/inner.log"
check "an unreadable report cannot be judged" "$(is "$(status unreadable)" 2)"
check "it names the report" "$(contains "$(err unreadable)" "fixture-check: cannot read rules_go's test.xml $work/absent.xml")"
echo '<testsuite name="x"></testsuite>' > "$work/suite.xml"
run suite "XML_OUTPUT_FILE=$work/suite.xml" -- -- "$work/inner.log"
check "a report that is not a testsuites document cannot be judged" "$(is "$(status suite)" 2)"
report "$work/repeated.xml" TestAlpha TestAlpha TestAlpha/one_case TestBravo
run repeated "XML_OUTPUT_FILE=$work/repeated.xml" -- -- "$work/inner.log"
check "a repeated case cannot be judged" "$(is "$(status repeated)" 2)"
check "it names the case" "$(contains "$(err repeated)" "has an unnamed or repeated testcase 'TestAlpha'")"
run usage -- --
check "a call without the test log is refused" "$(is "$(status usage)" 2)"
status=0
env -i "PATH=$PATH" "$checker" --cases "$work/cases.json" -- "$work/inner.log" 2> "$work/no_name.err" || status=$?
check "a call without --name is refused" "$(is "$status" 2)"

summary "required-cases-check.sh passes a run whose declared cases all passed, and fails a filtered, refused, renamed, skipped or failed one"
