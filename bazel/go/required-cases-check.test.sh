#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
checker=$script_dir/required-cases-check.sh
judge=$(realpath "${1:?usage: required-cases-check.test.sh <requiredcases>}")
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/required-cases.XXXXXX")
trap 'rm -rf "$work"' EXIT

target=//fixture/pkg:pkg_test
alpha=//fixture/pkg:alpha_test
printf '{"%s": ["TestAlpha", "TestAlpha/one_case", "TestBravo"], "%s": ["TestAlpha"]}\n' "$target" "$alpha" > "$work/cases.json"
printf '{' > "$work/brace.json"
printf '{"%s": ["%s"]}\n' "$alpha" 'TestAlph\ud800' > "$work/surrogate.json"
printf '{"%s": ["TestAlph\377"]}\n' "$alpha" > "$work/latin1.json"
printf '{"%s": ["/sub"]}\n' "$alpha" > "$work/no-top.json"
printf '{"%s": ["%s"]}\n' "$alpha" 'Test\u00e9' > "$work/accented.json"
printf '%s\n' TestAlpha TestBravo TestCharlie TestStore TestStoreTwo > "$work/declared"
printf '%s\n' TestAlpha TestCharlie TestStore > "$work/shard-0"
printf '%s\n' TestBravo TestStoreTwo > "$work/shard-1"

failed=0
run() {
  local name=$1 want=$2 message=$3 shard=$4 cases=$5 got=0 out case_name label=$target variables=() judged=$judge declared=$work/cases.json match=-Fq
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
    label=${target}_shard_$((shard + 1))
    variables=("GO_TEST_SHARD_TESTS=$work/shard-$shard" "GO_TEST_DECLARED_TESTS=$work/declared"
      "TEST_SHARD_INDEX=$shard" TEST_TOTAL_SHARDS=2)
  fi
  while [ "$1" != -- ]; do
    case $1 in
      REPORT=*) printf '%s\n' "${1#REPORT=}" > "$work/test.xml" ;;
      JUDGE=*) judged=${1#JUDGE=} ;;
      CASES=*) declared=${1#CASES=} ;;
      MATCH=line) match=-Fxq ;;
      TEST_TARGET=*) label=${1#TEST_TARGET=} ;;
      *) variables+=("$1") ;;
    esac
    shift
  done
  shift
  out=$(env -i "PATH=$PATH" GO_TEST_WRAP_TESTV=1 "TEST_TARGET=$label" "XML_OUTPUT_FILE=$work/test.xml" "${variables[@]}" \
    "$checker" --name fixture-check --cases "$declared" --judge "$judged" -- "$work/inner.log" -test.paniconexit0 "$@" 2>&1) || got=$?
  if [ "$got" != "$want" ] || ! grep "$match" -- "$message" <<< "$out"; then
    printf '%s: exit %d, want %d and %s\n%s\n' "$name" "$got" "$want" "$message" "$out" >&2
    failed=1
  fi
}

whole='TestAlpha TestAlpha/one_case TestBravo TestCharlie TestStore TestStoreTwo'
first='TestAlpha TestAlpha/one_case TestCharlie'
store='^(TestStore|TestStoreTwo)$'

run "a whole run" 0 "all 3 required cases passed" none "$whole" --
run "the one part of a test" 0 "all 3 required cases passed" none "$whole" "TEST_TARGET=${target}_shard_1" --
run "a second part without its shard's lists" 2 "names no required case of ${target}_shard_2" none "$whole" "TEST_TARGET=${target}_shard_2" --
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

run "a failed required case" 1 "required assertions were skipped or failed: TestBravo" none "TestAlpha TestAlpha/one_case !TestBravo TestCharlie TestStore TestStoreTwo" --
run "a skipped required subtest" 1 "required assertions were skipped or failed: TestAlpha/one_case" none "TestAlpha ~TestAlpha/one_case TestBravo" --
run "a failed case the declaration does not require" 0 "all 3 required cases passed" none "TestAlpha TestAlpha/one_case TestBravo !TestCharlie" --
run "a required case missing from a whole run" 1 "missing passing assertions: TestBravo" none "TestAlpha TestAlpha/one_case TestCharlie" --
run "a repeated testcase" 2 "has an unnamed or repeated testcase 'TestAlpha'" none "$whole TestAlpha" --
run "an unnamed testcase" 2 "has an unnamed or repeated testcase None" none "$whole" REPORT='<testsuites><testsuite><testcase classname="pkg"></testcase></testsuite></testsuites>' --
run "a report that is not rules_go's" 2 "is not rules_go's testsuites report" none "$whole" REPORT='<testsuite><testcase name="TestAlpha"></testcase></testsuite>' --
run "a report that does not parse" 2 "fixture-check: cannot read rules_go's test.xml $work/test.xml: the file ends inside <testsuite>" none "$whole" MATCH=line REPORT='<testsuites><testsuite>' --
run "a target the declaration does not name" 2 "names no required case of //fixture/pkg:other_test" none "$whole" TEST_TARGET=//fixture/pkg:other_test --
run "a check whose runfiles lack the judge" 2 "no requiredcases judge at $work/absent" none "$whole" JUDGE="$work/absent" --

run "a missing declaration" 1 "fixture-check: cannot read the declaration: open $work/absent.json: no such file or directory" none "$whole" MATCH=line CASES="$work/absent.json" --
run "a declaration that does not parse" 1 "fixture-check: $work/brace.json is no JSON object of labels: unexpected end of JSON input" none "$whole" MATCH=line CASES="$work/brace.json" --
fffd='<testsuites><testcase name="TestAlph&#xfffd;"/></testsuites>'
run "a declaration that escapes an unpaired surrogate" 1 "fixture-check: $work/surrogate.json escapes the unpaired surrogate \\ud800" none "" MATCH=line TEST_TARGET="$alpha" \
  CASES="$work/surrogate.json" REPORT="$fffd" --
run "a declaration that is not UTF-8" 1 "fixture-check: $work/latin1.json is not UTF-8" none "" MATCH=line TEST_TARGET="$alpha" CASES="$work/latin1.json" REPORT="$fffd" --
run "a repeated name with a nonbreaking space" 2 "fixture-check: $work/test.xml has an unnamed or repeated testcase 'Test\\xa0Alpha'" none "" MATCH=line TEST_TARGET="$alpha" \
  REPORT='<testsuites><testcase name="TestAlpha"/><testcase name="Test&#xa0;Alpha"/><testcase name="Test&#xa0;Alpha"/></testsuites>' --
run "a name whose literal tab reads as a space" 2 "fixture-check: $work/test.xml has an unnamed or repeated testcase 'a b'" none "" MATCH=line TEST_TARGET="$alpha" \
  REPORT=$'<testsuites><testcase name="TestAlpha"/><testcase name="a\tb"/><testcase name="a b"/></testsuites>' --

malformed() {
  run "$1" 2 "fixture-check: cannot read rules_go's test.xml $work/test.xml: $3" none "" MATCH=line TEST_TARGET="$alpha" REPORT="$2" --
}
passing='<testcase name="TestAlpha"></testcase>'
malformed "a prefix with no namespace" '<testsuites><testcase name="TestAlpha"><x:failure/></testcase></testsuites>' 'unbound prefix x in <x:failure>'
malformed "text after the report" "<testsuites>$passing</testsuites>junk" 'text outside the document element'
malformed "a repeated attribute" '<testsuites><testcase name="TestOther" name="TestAlpha"/></testsuites>' 'duplicate attribute name in <testcase>'
malformed "a CDATA section after the report" "<testsuites>$passing</testsuites><![CDATA[ ]]>" 'text outside the document element'
malformed "a character reference after the report" "<testsuites>$passing</testsuites>&#32;" 'text outside the document element'
malformed "a second element after the report" "<testsuites>$passing</testsuites><testsuites/>" 'a second element <testsuites> after the document element'
malformed "an end tag that closes another element" "<testsuites>$passing</testsuite></testsuites>" 'the end tag </testsuite> closes no element of that name'
malformed "two DOCTYPEs" "<!DOCTYPE a><!DOCTYPE b><testsuites>$passing</testsuites>" 'a markup declaration other than one DOCTYPE, with no internal subset, before the document element'
malformed "an XML declaration after a space" " <?xml version=\"1.0\"?><testsuites>$passing</testsuites>" 'an XML declaration that is malformed or not at the start of the file'
malformed "a malformed XML declaration" "<?xml version=\"1.0\" standalone=\"maybe\"?><testsuites>$passing</testsuites>" 'an XML declaration that is malformed or not at the start of the file'
malformed "a processing instruction target that runs into its data" "<testsuites><?pi=x?>$passing</testsuites>" 'a processing instruction whose target pi holds a colon or runs into its data'
malformed "two attributes with no space between them" '<testsuites><testcase name="TestAlpha"x="1"/></testsuites>' 'no space between two attributes of <testcase>'
malformed "a reference to a surrogate" '<testsuites><testcase name="TestAlpha" x="&#xd800;"/></testsuites>' 'a reference to the surrogate U+D800'
malformed "a control character in a comment" $'<testsuites><!-- \x01 -->'"$passing</testsuites>" 'the character U+0001 at byte 17 is not allowed in XML'
malformed "a prefix bound to the xmlns namespace" "<testsuites xmlns:x=\"http://www.w3.org/2000/xmlns/\">$passing</testsuites>" 'xmlns:x="http://www.w3.org/2000/xmlns/" binds the reserved prefix or namespace of xmlns'
malformed "a prefix undeclared" "<testsuites xmlns:x=\"\">$passing</testsuites>" 'xmlns:x="" undeclares a prefix'
malformed "a default namespace that holds the separator" '<testsuites><testcase name="TestAlpha"><failure xmlns="}"/></testcase></testsuites>' \
  'xmlns="}" binds a namespace that holds }, the separator of an expanded name'
malformed "a prefix bound by reference to a namespace that holds the separator" \
  '<testsuites><testcase name="TestAlpha"><x:failure xmlns:x="&#x7d;"/></testcase></testsuites>' 'xmlns:x="}" binds a namespace that holds }, the separator of an expanded name'
malformed "a public id with a character XML refuses there" "<!DOCTYPE testsuites PUBLIC \"^\" \"\"><testsuites>$passing</testsuites>" \
  'a markup declaration other than one DOCTYPE, with no internal subset, before the document element'
accented=$'<testsuites><testcase name="Test\xc3\xa9"/></testsuites>'
run "a spaced ISO-8859-1 declaration on a report that lacks the required case" 2 \
  "fixture-check: cannot read rules_go's test.xml $work/test.xml: xml: encoding \"ISO-8859-1\" declared but Decoder.CharsetReader is nil" none "" \
  MATCH=line TEST_TARGET="$alpha" CASES="$work/accented.json" REPORT="<?xml version=\"1.0\" encoding = \"ISO-8859-1\"?>$accented" --
malformed "a spaced UTF-16 declaration on an ASCII report" $'<?xml version="1.0" encoding\t=\t\'UTF-16\'?>'"<testsuites>$passing</testsuites>" \
  'xml: encoding "UTF-16" declared but Decoder.CharsetReader is nil'
malformed "a spaced version 1.1" $'<?xml version\n=\r\n"1.1"?>'"<testsuites>$passing</testsuites>" 'xml: unsupported version "1.1"; only version 1.0 is supported'
run "a spaced UTF-8 declaration" 0 "fixture-check: $alpha: all 1 required cases passed" none "" MATCH=line TEST_TARGET="$alpha" \
  CASES="$work/accented.json" REPORT="<?xml version = '1.0' encoding = \"utf-8\" ?>$accented" --

shard_run() {
  printf '%s' "$3" > "$work/shard-alpha"
  printf '%s' "$4" > "$work/declared-alpha"
  run "$1" "$2" "$5" 0 "TestAlpha" MATCH=line TEST_TARGET="${alpha}_shard_1" GO_TEST_SHARD_TESTS="$work/shard-alpha" GO_TEST_DECLARED_TESTS="$work/declared-alpha" "${@:6}" --
}
shard_run "a shard list whose blank entry the binary's list lacks" 2 $'TestAlpha\n\n' $'TestAlpha\n' \
  "fixture-check: ${alpha}_shard_1: the shard's test list is empty or names tests absent from the binary"
shard_run "a blank entry in both lists" 1 $'TestAlpha\n\n' $'TestAlpha\n\n' \
  "fixture-check: ${alpha}_shard_1: test.xml does not match the shard's test list (missing: ['']; unexpected: [])"
shard_run "lists that each end in one newline" 0 $'TestAlpha\n' $'TestAlpha\n' "fixture-check: ${alpha}_shard_1: all 1 required cases passed"
shard_run "empty lists" 2 '' '' "fixture-check: ${alpha}_shard_1: the shard's test list is empty or names tests absent from the binary"
shard_run "a binary's list that is not UTF-8" 2 $'TestAlpha\n' $'TestAlpha\n\377\n' \
  "fixture-check: ${alpha}_shard_1: cannot read the binary's test inventories: $work/declared-alpha is not UTF-8"
shard_run "a required case with no top-level test" 1 $'TestAlpha\n' $'TestAlpha\n\n' \
  "fixture-check: $work/no-top.json: $alpha requires '/sub', which names no top-level test" CASES="$work/no-top.json"

exit "$failed"
