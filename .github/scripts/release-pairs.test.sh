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

window() { bash "$pairs" window "$1" 2> "$work/err" || echo "exit $?"; }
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
tagless() { GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0="url.file://$work/tagless.insteadOf" GIT_CONFIG_VALUE_0=https://github.com/cybermonklabs/legion.git "$@"; }
check "a repository with no release tag fails" "$(is "$(tagless window legion-envoy-v102.0.0)" "exit 1")"
check "it names the read" "$(contains "$(< "$work/err")" "lists no legion-envoy-v\* tag")"
check "a repository that cannot be read fails" \
  "$(is "$(GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0="url.file://$work/missing.insteadOf" GIT_CONFIG_VALUE_0=https://github.com/cybermonklabs/legion.git window legion-envoy-v102.0.0)" "exit 1")"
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
check "a missing file fails" "$(is "$(bash "$pairs" cases 2> "$work/err" || echo "exit $?")" "exit 1")"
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
events='' filter=''
for arg; do
  case $arg in
    --build_event_json_file=*) events=${arg#*=} ;;
    --test_arg=-test.run=*) filter=${arg#*=-test.run=} ;;
  esac
done
name=${filter#^(}
name=${name%%)*}
log=$FAKE/test.log
: > "$log"
if [[ -n $name && ! -e $FAKE/nothing-$name ]]; then
  if [[ $filter == */* && ! -e $FAKE/nosub-$name ]]; then printf '    --- PASS: %s/rollback-floor (0.00s)\n' "$name" >> "$log"; fi
  printf -- '--- PASS: %s (0.00s)\n' "$name" >> "$log"
fi
if [[ -n $events ]]; then
  jq -cn --arg uri "file://$log" \
    '{id: {testResult: {label: "//packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test"}}, testResult: {testActionOutput: [{name: "test.log", uri: $uri}]}}' > "$events"
fi
[[ ! -e $FAKE/fail-$name ]] || exit 3
SH
chmod +x "$work/bin/fake-bazel"
export FAKE=$work/fake RELEASE_PAIRS_BAZEL="fake-bazel --startup"
mkdir "$FAKE"
previous=$(printf 'a%.0s' {1..40})
run_set() {
  rm -f -- "$FAKE/calls"
  bash "$pairs" test "$1" "$previous" --config=remote > "$work/out" 2> "$work/err" || echo "exit $?"
}
calls() { sed -n "$1"p "$FAKE/calls"; }

echo "Case: the transition set"
check "it passes" "$(is "$(run_set transition)" "")"
check "one bazel test a test, then the previous schema" "$(is "$(wc -l < "$FAKE/calls" | tr -d ' ')" 5)"
check "each takes the release, one unsharded test, then the caller's options" \
  "$(contains "$(calls 3)" "test --config=ci .*--repo_env=TWO_BUILDS_PREVIOUS=$previous .*--test_sharding_strategy=disabled --test_arg=-test.run=^(TestC)\\$ .*--config=remote -- //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test$")"
check "the previous schema target runs whole" \
  "$(contains "$(calls 5)" "--repo_env=TWO_BUILDS_PREVIOUS=$previous .*--config=remote -- //packages/envoy/cmd/dispatch:dispatch_previous_schema_test$")"
check "the startup options come first" "$(contains "$(calls 1)" "^--startup test ")"
touch "$FAKE/nothing-TestC"
check "a filter that ran nothing fails" "$(is "$(run_set transition)" "exit 1")"
check "it names the test" "$(contains "$(< "$work/err")" "TestC (the test log shows no pass of it, so the filter ran nothing)")"
check "the other tests still ran" "$(is "$(wc -l < "$FAKE/calls" | tr -d ' ')" 5)"
rm "$FAKE/nothing-TestC"
touch "$FAKE/fail-TestB"
check "a failed test fails the set" "$(is "$(run_set transition)" "exit 1")"
check "it names the test and Bazel's exit" "$(contains "$(< "$work/err")" "TestB (bazel exit 3)")"
rm "$FAKE/fail-TestB"

echo "Case: the rollback floor"
check "it passes" "$(is "$(run_set rollback-floor)" "")"
check "it runs the step tests alone" "$(is "$(wc -l < "$FAKE/calls" | tr -d ' ')" 2)"
check "each its rollback-floor subtest" "$(contains "$(calls 2)" "--test_arg=-test.run=^(TestB)\\$/^rollback-floor\\$ ")"
touch "$FAKE/nosub-TestA" "$FAKE/nosub-TestB"
check "no rollback-floor subtest fails" "$(is "$(run_set rollback-floor)" "exit 1")"
check "it says so" "$(contains "$(< "$work/err")" "ran a rollback-floor subtest")"
rm "$FAKE/nosub-TestA" "$FAKE/nosub-TestB"

echo "Case: the full set"
printf '//packages/dispatch:e2e_cross_build_previous\n//packages/dispatch:e2e_multiprocess_two_builds_1\n' > "$FAKE/query"
check "it passes" "$(is "$(run_set full)" "")"
check "one bazel test of the four targets and the end-to-end tests" \
  "$(contains "$(calls 2)" "--config=remote -- //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_documents_test //packages/envoy/cmd/dispatch:dispatch_previous_schema_test //packages/envoy/cmd/dispatch:dispatch_issue_rls_previous_test //packages/dispatch:e2e_cross_build_previous //packages/dispatch:e2e_multiprocess_two_builds_1$")"
check "it takes the release" "$(contains "$(calls 2)" "--repo_env=TWO_BUILDS_PREVIOUS=$previous ")"
: > "$FAKE/query"
check "a query that names no end-to-end test fails" "$(is "$(run_set full)" "exit 1")"
bash "$pairs" test full abc > /dev/null 2> "$work/err" || :
check "a commit that is not a full commit fails" "$(contains "$(< "$work/err")" "give a full commit")"

echo "Case: the evidence"
jq -cn --arg c "$previous" '[{tag: "legion-envoy-v2.0.0", commit: $c, set: "full"}, {tag: "", commit: ("b" * 40), set: "rollback-floor"}]' > "$work/window"
job() { jq -cn --arg name "$1" --arg conclusion "$2" '{name: $name, conclusion: $conclusion, html_url: ("https://example.test/" + $name)}'; }
{ job window success; job "pair full $previous" success; job "pair rollback-floor $(printf 'b%.0s' {1..40})" success; } > "$work/jobs"
evidence() { bash "$pairs" evidence legion-envoy-v3.0.0 "$release" "$work/window" "$work/jobs" > "$work/out" 2> "$work/err" || echo "exit $?"; }
check "each pair succeeded" "$(is "$(evidence)" "")"
check "the file names the release, its commit and each pair" \
  "$(is "$(jq -c '[.release, .commit, (.pairs[] | [.tag, .set, .conclusion, .job_url])]' "$work/out")" \
    "[\"legion-envoy-v3.0.0\",\"$release\",[\"legion-envoy-v2.0.0\",\"full\",\"success\",\"https://example.test/pair full $previous\"],[\"\",\"rollback-floor\",\"success\",\"https://example.test/pair rollback-floor $(printf 'b%.0s' {1..40})\"]]")"
{ job "pair full $previous" failure; } > "$work/jobs"
check "a failed pair and a pair with no job fail" "$(is "$(evidence)" "exit 1")"
check "the file still says so" "$(is "$(jq -c '[.pairs[].conclusion]' "$work/out")" '["failure","missing"]')"
check "the error names both" "$(contains "$(< "$work/err")" "full beside legion-envoy-v2.0.0 ($previous): failure; rollback-floor beside  (b*): missing")"
echo '[]' > "$work/window"
check "an empty window fails" "$(is "$(evidence)" "exit 1")"
check "it writes no file" "$(is "$(wc -c < "$work/out" | tr -d ' ')" 0)"

summary "the release pairs"
