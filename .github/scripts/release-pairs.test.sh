#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
pairs=$script_dir/release-pairs.sh
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../bazel/sh/test-lib.sh"

mkdir "$work/home" "$work/bin" "$work/answers"
export HOME="$work/home" GIT_CONFIG_NOSYSTEM=1 PATH="$work/bin:$PATH" ANSWERS="$work/answers"
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.test GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.test
git config --global "url.file://$work/origin.insteadOf" https://github.com/cybermonklabs/legion.git
git init -q -b main "$work/origin"
git -C "$work/origin" config uploadpack.allowFilter true
cat > "$work/bin/curl" << 'SH'
#!/usr/bin/env bash
if [[ ${!#} =~ ^https://github\.com/cybermonklabs/legion/releases/download/([^/]+)/SHA256SUMS$ ]]; then
  cat "$ANSWERS/${BASH_REMATCH[1]}" 2> /dev/null || echo 302
else
  echo "curl: not a checksum file of a release: $*" >&2
  exit 2
fi
SH
chmod +x "$work/bin/curl"

now=1798800000
pins=packages/envoy/scripts/dispatch-build-pins.txt
mkdir -p "$work/origin/${pins%/*}"
pin() {
  printf 'PREVIOUS_RELEASE_COMMIT=%s\n' "$1" > "$work/origin/$pins"
  if [[ -n ${2:-} ]]; then printf 'ROLLBACK_FLOOR_COMMIT=%s\n' "$2" >> "$work/origin/$pins"; fi
}
commit() {
  git -C "$work/origin" add "$pins"
  GIT_COMMITTER_DATE="$((now - $1 * 3600)) +0000" git -C "$work/origin" commit -q --allow-empty -m "$1 hours"
  if [[ -n ${2:-} ]]; then git -C "$work/origin" tag "$2"; fi
  git -C "$work/origin" rev-parse HEAD
}
zero=0000000000000000000000000000000000000000
pin "$zero" "$zero"
floor=$(commit 200 legion-envoy-v91.0.0)
pinned=$(commit 100 legion-envoy-v96.0.0)
too_old=$(commit 60 legion-envoy-v97.0.0)
day_old=$(commit 30 legion-envoy-v98.0.0)
newer=$(commit 20 legion-envoy-v99.0.0)
commit 10 legion-envoy-v100.0.0 > /dev/null
before=$(commit 5 legion-envoy-v101.0.0)
pin "$pinned" "$floor"
release=$(commit 0 legion-envoy-v102.0.0)
pin "$day_old" "$floor"
commit -1 legion-envoy-v102.1.0 > /dev/null
pin "$day_old"
commit -2 legion-envoy-v102.2.0 > /dev/null
git clone -q --depth=1 --branch legion-envoy-v97.0.0 "file://$work/origin" "$work/checkout" 2> /dev/null
cd "$work/checkout"

window() { bash "$pairs" window "$@" 2> "$work/err" || echo "exit $?"; }
entry() { printf '{"tag":"%s","commit":"%s","set":"%s"}' "$@"; }
echo 404 > "$work/answers/legion-envoy-v100.0.0"

echo "Case: a release with releases of 200, 100, 60, 30, 20, 10 and 5 hours before it"
want="[$(entry legion-envoy-v101.0.0 "$before" full),$(entry legion-envoy-v99.0.0 "$newer" transition),$(entry legion-envoy-v98.0.0 "$day_old" full),$(entry legion-envoy-v96.0.0 "$pinned" transition),$(entry legion-envoy-v91.0.0 "$floor" rollback-floor)]"
check "the window runs from the day-old release to the one before, with the older pin and the rollback floor" \
  "$(is "$(window legion-envoy-v102.0.0)" "$want")"
check "the checkout fetched the release's commit" "$(is "$(git rev-parse --verify -q "$release^{commit}")" "$release")"

echo "Case: the release pins the day-old release"
want="[$(entry legion-envoy-v102.0.0 "$release" full),$(entry legion-envoy-v101.0.0 "$before" transition),$(entry legion-envoy-v99.0.0 "$newer" transition),$(entry legion-envoy-v98.0.0 "$day_old" full),$(entry legion-envoy-v91.0.0 "$floor" rollback-floor)]"
check "the pin is listed once, and later releases stay out" "$(is "$(window legion-envoy-v102.1.0)" "$want")"

echo "Case: an extra release"
check "an extra commit joins the window as a transition pair, once" \
  "$(is "$(window legion-envoy-v102.0.0 "$too_old" "$newer" | jq -c '[.[] | select(.commit == "'"$too_old"'" or .commit == "'"$newer"'") | [.tag, .set]]')" \
    '[["legion-envoy-v99.0.0","transition"],["legion-envoy-v97.0.0","transition"]]')"
check "an extra that is not a full commit fails" "$(is "$(window legion-envoy-v102.0.0 abc)" "exit 1")"

echo "Case: GitHub does not say whether a release in the window is published"
echo 503 > "$work/answers/legion-envoy-v99.0.0"
check "the window fails" "$(is "$(window legion-envoy-v102.0.0)" "exit 1")"
check "it names the release it could not read" "$(contains "$(< "$work/err")" "cannot tell whether legion-envoy-v99.0.0 is published: GitHub answers 503")"
rm "$work/answers/legion-envoy-v99.0.0"

echo "Case: reads that give nothing"
check "a tag that is not a release tag fails" "$(is "$(window main)" "exit 1")"
check "it says what a release tag is" "$(contains "$(< "$work/err")" "give a release tag")"
check "a release with no tag fails" "$(is "$(window legion-envoy-v104.0.0)" "exit 1")"
check "it names the tag" "$(contains "$(< "$work/err")" "lists no tag legion-envoy-v104.0.0")"
check "pins with no rollback floor fail" "$(is "$(window legion-envoy-v102.2.0)" "exit 1")"
check "it names the missing pin" "$(contains "$(< "$work/err")" "gives no ROLLBACK_FLOOR_COMMIT")"
git init -q --bare "$work/tagless"
alone() { printf '[url "file://%s"]\n\tinsteadOf = https://github.com/cybermonklabs/legion.git\n' "$1" > "$work/alone.gitconfig"; }
alone "$work/tagless"
check "a repository with no release tag fails" "$(is "$(GIT_CONFIG_GLOBAL=$work/alone.gitconfig bash "$pairs" window legion-envoy-v102.0.0 2> "$work/err" || echo "exit $?")" "exit 1")"
check "it names the read" "$(contains "$(< "$work/err")" "lists no legion-envoy-v\* tag")"
alone "$work/missing"
check "a repository that cannot be read fails" \
  "$(is "$(GIT_CONFIG_GLOBAL=$work/alone.gitconfig bash "$pairs" window legion-envoy-v102.0.0 2> "$work/err" || echo "exit $?")" "exit 1")"
check "it names the read" "$(contains "$(< "$work/err")" "cannot read the legion-envoy-v\* tags")"

tree=$work/tree
dispatch=packages/envoy/cmd/dispatch
mkdir -p "$tree/$dispatch"
git -C "$tree" init -q -b main
printf 'package main\n\nfunc TestA(t *testing.T) {\n}\n\nfunc testHelper(t *testing.T) {\n}\n\nfunc TestB(t *testing.T) {\n}\n' > "$tree/$dispatch/twobuild_step_test.go"
printf 'package main\n\nfunc TestC(t *testing.T) {\n}\n' > "$tree/$dispatch/twobuild_forward_repair_test.go"
printf 'package main\n\nfunc TestD(t *testing.T) {\n}\n' > "$tree/$dispatch/twobuild_migrations_test.go"
git -C "$tree" add -A
git -C "$tree" commit -q -m tree
cd "$tree"

echo "Case: the tests of the transition set"
check "each test of the three files, in order" "$(is "$(bash "$pairs" cases | tr '\n' ' ')" "TestA TestB TestC TestD ")"
mv "$dispatch/twobuild_forward_repair_test.go" "$work/moved"
check "a missing file fails" "$(is "$(bash "$pairs" cases > /dev/null 2> "$work/err" || echo "exit $?")" "exit 1")"
check "it names the file" "$(contains "$(< "$work/err")" "has no $dispatch/twobuild_forward_repair_test.go")"
printf 'package main\n' > "$dispatch/twobuild_forward_repair_test.go"
bash "$pairs" cases > /dev/null 2> "$work/err" || :
check "a file with no test fails" "$(is "$(< "$work/err")" "release-pairs: $dispatch/twobuild_forward_repair_test.go declares no test")"
mv "$work/moved" "$dispatch/twobuild_forward_repair_test.go"

cat > "$work/bin/fake-bazel" << 'SH'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$FAKE/calls"
while [[ ${1-} == --* ]]; do shift; done
case ${1-} in
  query) cat "$FAKE/query" 2> /dev/null; exit 0 ;;
  test) ;;
  *) exit 2 ;;
esac
events='' filter='' prev=''
for arg; do
  case $arg in
    --build_event_json_file=*) events=${arg#*=} ;;
    --test_arg=-test.run=*) filter=${arg#*=-test.run=} ;;
    --repo_env=TWO_BUILDS_PREVIOUS=*) prev=${arg#*=TWO_BUILDS_PREVIOUS=} ;;
  esac
done
name=${filter#^(}
name=${name%%)*}
log=$FAKE/test-$RANDOM$RANDOM.log
: > "$log"
if [[ -n $prev ]]; then
  printf '    twobuild_harness_test.go:99: DISPATCH_PREVIOUS_BUILD holds the build of commit %s\n' "$(cat "$FAKE/loaded" 2> /dev/null || printf %s "$prev")" >> "$log"
fi
if [[ -n $name && ! -e $FAKE/nothing-$name ]]; then
  if [[ $filter == */* && ! -e $FAKE/nosub-$name ]]; then
    printf '    twobuild_harness_test.go:99: DISPATCH_ROLLBACK_FLOOR_BUILD holds the build of commit %s\n' "$(cat "$FAKE/floor")" >> "$log"
    printf '    --- PASS: %s/rollback-floor (0.00s)\n' "$name" >> "$log"
  fi
  printf -- '--- PASS: %s (0.00s)\n' "$name" >> "$log"
fi
if [[ -n $events ]]; then
  jq -cn --arg uri "file://$log" \
    '{id: {testResult: {label: "//packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test"}}, testResult: {testActionOutput: [{name: "test.log", uri: $uri}]}}' > "$events"
fi
[[ ! -e $FAKE/fail-$name ]] || exit 3
SH
chmod +x "$work/bin/fake-bazel"
export FAKE=$work/fake RELEASE_PAIRS_BAZEL="fake-bazel --startup" RELEASE_PAIRS_RESULT=$work/result.json
mkdir "$FAKE"
previous=$(printf 'a%.0s' {1..40})
floor=$(printf 'b%.0s' {1..40})
printf %s "$floor" > "$FAKE/floor"
run_set() {
  rm -f -- "$FAKE/calls" "$RELEASE_PAIRS_RESULT"
  bash "$pairs" test "$1" "${2:-$previous}" --config=remote > "$work/out" 2> "$work/err" || echo "exit $?"
}
calls() { sed -n "$1"p "$FAKE/calls"; }
result() { jq -c "$1" "$RELEASE_PAIRS_RESULT"; }

echo "Case: the transition set"
check "it passes" "$(is "$(run_set transition)" "")"
check "one bazel test a test, then the previous schema" "$(is "$(wc -l < "$FAKE/calls" | tr -d ' ')" 5)"
check "each takes the release, one unsharded test, then the caller's options" \
  "$(contains "$(calls 3)" "test --config=ci .*--repo_env=TWO_BUILDS_PREVIOUS=$previous .*--test_sharding_strategy=disabled --test_arg=-test.run=^(TestC)\\$ .*--config=remote -- //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test$")"
check "each skips the rollback-floor subtests, which are not this release's" \
  "$(contains "$(calls 3)" "--test_arg=-test.skip=/\\^rollback-floor\\$ --config=remote")"
check "the previous schema target runs whole" \
  "$(contains "$(calls 5)" "--repo_env=TWO_BUILDS_PREVIOUS=$previous .*--config=remote -- //packages/envoy/cmd/dispatch:dispatch_previous_schema_test$")"
check "the startup options come first" "$(contains "$(calls 1)" "^--startup test ")"
check "the result names the build the tests loaded" \
  "$(is "$(result '[.set, .commit, .conclusion, .loaded, .failures]')" "[\"transition\",\"$previous\",\"success\",{\"DISPATCH_PREVIOUS_BUILD\":[\"$previous\"]},[]]")"
printf 'd%.0s' {1..40} > "$FAKE/loaded"
run_set transition > /dev/null
check "it names another build when the tests loaded one" "$(is "$(result '.loaded.DISPATCH_PREVIOUS_BUILD | length')" 1)"
check "as the logs say" "$(is "$(result '.loaded.DISPATCH_PREVIOUS_BUILD[0]')" "\"$(< "$FAKE/loaded")\"")"
rm "$FAKE/loaded"
touch "$FAKE/nothing-TestC"
check "a filter that ran nothing fails" "$(is "$(run_set transition)" "exit 1")"
check "it names the test" "$(contains "$(< "$work/err")" "TestC (the test log shows no pass of it, so the filter ran nothing)")"
check "the other tests still ran" "$(is "$(wc -l < "$FAKE/calls" | tr -d ' ')" 5)"
check "the result says so" "$(is "$(result '[.conclusion, (.failures | length)]')" '["failure",1]')"
rm "$FAKE/nothing-TestC"
touch "$FAKE/fail-TestB"
check "a failed test fails the set" "$(is "$(run_set transition)" "exit 1")"
check "it names the test and Bazel's exit" "$(contains "$(< "$work/err")" "TestB (bazel exit 3)")"
rm "$FAKE/fail-TestB"

echo "Case: the rollback floor"
check "it passes" "$(is "$(run_set rollback-floor "$floor")" "")"
check "it runs the step tests alone" "$(is "$(wc -l < "$FAKE/calls" | tr -d ' ')" 2)"
check "each its rollback-floor subtest" "$(contains "$(calls 2)" "--test_arg=-test.run=^(TestB)\\$/^rollback-floor\\$ ")"
check "beside the checkout's own rollback floor, not a previous release" "$(is "$(grep -c TWO_BUILDS_PREVIOUS "$FAKE/calls")" 0)"
check "the result names the rollback floor the tests loaded" \
  "$(is "$(result '[.set, .conclusion, .loaded]')" "[\"rollback-floor\",\"success\",{\"DISPATCH_ROLLBACK_FLOOR_BUILD\":[\"$floor\"]}]")"
touch "$FAKE/nosub-TestA" "$FAKE/nosub-TestB"
check "no rollback-floor subtest fails" "$(is "$(run_set rollback-floor "$floor")" "exit 1")"
check "it says so" "$(contains "$(< "$work/err")" "ran a rollback-floor subtest")"
rm "$FAKE/nosub-TestA" "$FAKE/nosub-TestB"

echo "Case: the full set"
printf '//packages/dispatch:e2e_cross_build_previous\n//packages/dispatch:e2e_multiprocess_two_builds_1\n' > "$FAKE/query"
check "it passes" "$(is "$(run_set full)" "")"
check "one bazel test of the four Dispatch targets, skipping the rollback-floor subtests" \
  "$(contains "$(calls 2)" "--test_arg=-test.skip=/\\^rollback-floor\\$ --config=remote -- //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_documents_test //packages/envoy/cmd/dispatch:dispatch_previous_schema_test //packages/envoy/cmd/dispatch:dispatch_issue_rls_previous_test$")"
check "then one of the end-to-end tests" \
  "$(contains "$(calls 3)" "--config=remote -- //packages/dispatch:e2e_cross_build_previous //packages/dispatch:e2e_multiprocess_two_builds_1$")"
check "which takes no Go test argument" "$(is "$(calls 3 | grep -c -- --test_arg)" 0)"
check "both take the release" "$(is "$(grep -c -- "--repo_env=TWO_BUILDS_PREVIOUS=$previous " "$FAKE/calls")" 3)"
: > "$FAKE/query"
check "a query that names no end-to-end test fails" "$(is "$(run_set full)" "exit 1")"
bash "$pairs" test full abc > /dev/null 2> "$work/err" || :
check "a commit that is not a full commit fails" "$(contains "$(< "$work/err")" "give a full commit")"

echo "Case: the evidence"
jq -cn --arg c "$previous" --arg f "$floor" '[{tag: "legion-envoy-v2.0.0", commit: $c, set: "full"}, {tag: "", commit: $f, set: "rollback-floor"}]' > "$work/window"
results=$work/results
mkdir "$results"
pair_result() {
  jq -cn --arg set "$1" --arg commit "$2" --arg conclusion "$3" --arg variable "$4" --arg loaded "$5" --argjson attempt "$6" \
    '{set: $set, commit: $commit, conclusion: $conclusion, loaded: (if $loaded == "" then {} else {($variable): [$loaded]} end),
      failures: [], attempt: $attempt, run_url: ("https://example.test/\($set)/\($attempt)")}' > "$results/$1-$2-$6.json"
}
pair_result full "$previous" success DISPATCH_PREVIOUS_BUILD "$previous" 1
pair_result rollback-floor "$floor" success DISPATCH_ROLLBACK_FLOOR_BUILD "$floor" 1
evidence() { bash "$pairs" evidence legion-envoy-v3.0.0 "$release" "$work/window" "$results" "$@" > "$work/out" 2> "$work/err" || echo "exit $?"; }
check "each pair succeeded" "$(is "$(evidence)" "")"
check "the file names the release, its commit and each pair with the build its tests loaded" \
  "$(is "$(jq -c '[.release, .commit, (.pairs[] | [.tag, .set, .conclusion, .loaded[0], .run_url])]' "$work/out")" \
    "[\"legion-envoy-v3.0.0\",\"$release\",[\"legion-envoy-v2.0.0\",\"full\",\"success\",\"$previous\",\"https://example.test/full/1\"],[\"\",\"rollback-floor\",\"success\",\"$floor\",\"https://example.test/rollback-floor/1\"]]")"
mv "$results/rollback-floor-$floor-1.json" "$work/kept"
check "a file with one result removed fails" "$(is "$(evidence)" "exit 1")"
check "its pair stays in the file as missing" "$(is "$(jq -c '[.pairs[].conclusion]' "$work/out")" '["success","missing"]')"
check "the error names it" "$(contains "$(< "$work/err")" "rollback-floor beside  (b*): missing")"
check "missing names it to run again" "$(is "$(bash "$pairs" missing "$work/window" "$work/out")" "rollback-floor:$floor")"
mv "$work/kept" "$results/rollback-floor-$floor-1.json"
pair_result full "$previous" success DISPATCH_PREVIOUS_BUILD "$floor" 2
check "a later attempt whose tests loaded another commit fails" "$(is "$(evidence)" "exit 1")"
check "it is a wrong build" "$(contains "$(< "$work/err")" "full beside legion-envoy-v2.0.0 ($previous): wrong build")"
check "and missing names nothing" "$(is "$(bash "$pairs" missing "$work/window" "$work/out")" "")"
pair_result full "$previous" success DISPATCH_PREVIOUS_BUILD "" 3
check "an attempt whose tests loaded no build fails" "$(is "$(evidence)" "exit 1")"
check "it is unknown" "$(is "$(jq -r '.pairs[0].conclusion' "$work/out")" "unknown")"
pair_result full "$previous" failure DISPATCH_PREVIOUS_BUILD "$previous" 4
check "a failed attempt fails" "$(is "$(evidence)" "exit 1")"
check "the latest attempt decides" "$(is "$(jq -r '.pairs[0].conclusion' "$work/out")" "failure")"
pair_result full "$previous" success DISPATCH_PREVIOUS_BUILD "$previous" 5
jq -cn --arg c "$previous" '{release: "legion-envoy-v3.0.0", commit: "x", pairs: [{tag: "", commit: ("e" * 40), set: "transition", conclusion: "success"},
  {tag: "legion-envoy-v2.0.0", commit: $c, set: "full", conclusion: "failure"}]}' > "$work/earlier"
check "an earlier file's other pairs stay, and the window's pairs replace its own" "$(is "$(evidence "$work/earlier")" "")"
check "in that order" "$(is "$(jq -c '[.pairs[] | [.set, .conclusion]]' "$work/out")" '[["transition","success"],["full","success"],["rollback-floor","success"]]')"
jq '.release = "legion-envoy-v9.0.0"' "$work/earlier" > "$work/other"
check "an earlier file of another release fails" "$(is "$(evidence "$work/other")" "exit 1")"
echo '[]' > "$results/junk.json"
check "a file that is no result fails" "$(is "$(evidence)" "exit 1")"
rm "$results/junk.json"
echo '[]' > "$work/window"
check "an empty window fails" "$(is "$(evidence)" "exit 1")"
check "it writes no file" "$(is "$(wc -c < "$work/out" | tr -d ' ')" 0)"

summary "the release pairs"
