#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
pairs=$script_dir/release-pairs.sh
shard_wrapper=$script_dir/../../packages/envoy/scripts/dispatch-build-test.sh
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
  if [[ -n ${3:-} ]]; then printf 'EARLIER_PAGE_COMMIT=%s\n' "$3" >> "$work/origin/$pins"; fi
}
commit() {
  git -C "$work/origin" add "$pins"
  GIT_COMMITTER_DATE="$((now - $1 * 3600)) +0000" git -C "$work/origin" commit -q --allow-empty -m "$1 hours"
  if [[ -n ${2:-} ]]; then git -C "$work/origin" tag "$2"; fi
  git -C "$work/origin" rev-parse HEAD
}
zero=0000000000000000000000000000000000000000
pin "$zero" "$zero" "$zero"
floor=$(commit 200 legion-envoy-v91.0.0)
pinned=$(commit 100 legion-envoy-v96.0.0)
too_old=$(commit 60 legion-envoy-v97.0.0)
day_old=$(commit 30 legion-envoy-v98.0.0)
newer=$(commit 20 legion-envoy-v99.0.0)
commit 10 legion-envoy-v100.0.0 > /dev/null
before=$(commit 5 legion-envoy-v101.0.0)
pin "$pinned" "$floor" "$pinned"
release=$(commit 0 legion-envoy-v102.0.0)
pin "$day_old" "$floor" "$floor"
commit -1 legion-envoy-v102.1.0 > /dev/null
pin "$day_old"
commit -2 legion-envoy-v102.2.0 > /dev/null
pin "$day_old" "$floor"
commit -3 legion-envoy-v102.3.0 > /dev/null
git clone -q --depth=1 --branch legion-envoy-v97.0.0 "file://$work/origin" "$work/checkout" 2> /dev/null
cd "$work/checkout"

window() { bash "$pairs" window "$@" 2> "$work/err" || echo "exit $?"; }
entry() { printf '{"tag":"%s","commit":"%s","set":"%s","class":"%s"}' "$@"; }
echo 404 > "$work/answers/legion-envoy-v100.0.0"

echo "Case: a release with releases of 200, 100, 60, 30, 20, 10 and 5 hours before it"
want="[$(entry legion-envoy-v101.0.0 "$before" full window),$(entry legion-envoy-v99.0.0 "$newer" transition window),$(entry legion-envoy-v98.0.0 "$day_old" full window),$(entry legion-envoy-v96.0.0 "$pinned" transition pin),$(entry legion-envoy-v91.0.0 "$floor" rollback-floor pin),$(entry legion-envoy-v96.0.0 "$pinned" earlier-page pin)]"
check "the window runs from the day-old release to the one before, with the older pin, the rollback floor and the earlier page" \
  "$(is "$(window legion-envoy-v102.0.0)" "$want")"
check "the checkout fetched the release's commit" "$(is "$(git rev-parse --verify -q "$release^{commit}")" "$release")"

echo "Case: the release pins the day-old release"
want="[$(entry legion-envoy-v102.0.0 "$release" full window),$(entry legion-envoy-v101.0.0 "$before" transition window),$(entry legion-envoy-v99.0.0 "$newer" transition window),$(entry legion-envoy-v98.0.0 "$day_old" full window),$(entry legion-envoy-v91.0.0 "$floor" rollback-floor pin),$(entry legion-envoy-v91.0.0 "$floor" earlier-page pin)]"
check "the pin is listed once, later releases stay out, and the earlier page has its own entry beside the same commit's floor" \
  "$(is "$(window legion-envoy-v102.1.0)" "$want")"

echo "Case: an extra release"
check "an extra commit joins the window as a transition pair, once" \
  "$(is "$(window legion-envoy-v102.0.0 "$too_old" "$newer" | jq -c '[.[] | select(.commit == "'"$too_old"'" or .commit == "'"$newer"'") | [.tag, .set]]')" \
    '[["legion-envoy-v99.0.0","transition"],["legion-envoy-v97.0.0","transition"]]')"
check "an extra at the earlier page's commit is a transition pair of its own" \
  "$(is "$(window legion-envoy-v102.1.0 "$floor" | jq -c '[.[] | select(.commit == "'"$floor"'") | .set]')" '["transition","rollback-floor","earlier-page"]')"
check "an extra that is not a full commit fails" "$(is "$(window legion-envoy-v102.0.0 abc)" "exit 1")"

echo "Case: builds that serve production, from RELEASE_PAIRS_OBSERVED"
printf '%s\n' "$too_old" "" "$day_old" > "$work/observed"
check "an observed build joins the window with the full set, and one that has the full set already does not" \
  "$(is "$(RELEASE_PAIRS_OBSERVED=$work/observed window legion-envoy-v102.0.0 | jq -c '[.[] | select(.class == "observed") | [.tag, .set]]')" \
    '[["legion-envoy-v97.0.0","full"]]')"
check "an observed build that the window tests in the transition set gets the full set as well" \
  "$(is "$(printf '%s\n' "$newer" > "$work/observed" && RELEASE_PAIRS_OBSERVED=$work/observed window legion-envoy-v102.0.0 | jq -c '[.[] | select(.commit == "'"$newer"'") | [.set, .class]]')" \
    '[["transition","window"],["full","observed"]]')"
check "a name that is no file fails" "$(is "$(RELEASE_PAIRS_OBSERVED=$work/none window legion-envoy-v102.0.0)" "exit 1")"
check "it names the file" "$(contains "$(< "$work/err")" "RELEASE_PAIRS_OBSERVED names $work/none, which is no file")"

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
check "pins with no earlier page fail" "$(is "$(window legion-envoy-v102.3.0)" "exit 1")"
check "it names the missing pin" "$(contains "$(< "$work/err")" "gives no EARLIER_PAGE_COMMIT")"
git init -q --bare "$work/tagless"
alone() { printf '[url "file://%s"]\n\tinsteadOf = https://github.com/cybermonklabs/legion.git\n' "$1" > "$work/alone.gitconfig"; }
alone "$work/tagless"
check "a repository with no release tag fails" "$(is "$(GIT_CONFIG_GLOBAL=$work/alone.gitconfig bash "$pairs" window legion-envoy-v102.0.0 2> "$work/err" || echo "exit $?")" "exit 1")"
check "it names the read" "$(contains "$(< "$work/err")" "lists no legion-envoy-v\* tag")"
alone "$work/missing"
check "a repository that cannot be read fails" \
  "$(is "$(GIT_CONFIG_GLOBAL=$work/alone.gitconfig bash "$pairs" window legion-envoy-v102.0.0 2> "$work/err" || echo "exit $?")" "exit 1")"
check "it names the read" "$(contains "$(< "$work/err")" "cannot read the legion-envoy-v\* tags")"

echo "Case: a run again of some pairs"
window legion-envoy-v102.0.0 > "$work/window-102"
select_pairs() { bash "$pairs" select "$work/window-102" "$@" 2> "$work/err" || echo "exit $?"; }
check "a pair of the window keeps its entry" \
  "$(is "$(select_pairs "earlier-page:$pinned")" "[$(entry legion-envoy-v96.0.0 "$pinned" earlier-page pin)]")"
check "a pair the recomputed window lacks is kept as named, in the order given, once" \
  "$(is "$(select_pairs "transition:$too_old" "full:$before" "transition:$too_old" "transition:$zero")" \
    "[$(entry "" "$too_old" transition extra),$(entry legion-envoy-v101.0.0 "$before" full window),$(entry "" "$zero" transition extra)]")"
check "a pair of another commit's set takes that commit's tag" \
  "$(is "$(select_pairs "transition:$floor" | jq -c '.[0] | [.tag, .set, .class]')" '["legion-envoy-v91.0.0","transition","pin"]')"
check "a malformed pair fails" "$(is "$(select_pairs "nightly:$before")" "exit 1")"
check "it says what a pair is" "$(contains "$(< "$work/err")" "set:commit, with set full, transition, rollback-floor or earlier-page")"

tree=$work/tree
dispatch=packages/envoy/cmd/dispatch
mkdir -p "$tree/$dispatch"
git -C "$tree" init -q -b main
printf 'package main\n\nfunc TestA(t *testing.T) {\n}\n\nfunc testHelper(t *testing.T) {\n}\n\nfunc TestB(t *testing.T) {\n}\n' > "$tree/$dispatch/twobuild_step_test.go"
printf 'package main\n\nfunc TestC(t *testing.T) {\n}\n' > "$tree/$dispatch/twobuild_forward_repair_test.go"
printf 'package main\n\nfunc TestD(t *testing.T) {\n}\n' > "$tree/$dispatch/twobuild_migrations_test.go"
git -C "$tree" add -A
git -C "$tree" commit -q -m tree
tested=$(git -C "$tree" rev-parse HEAD)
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

# The Go targets run through the real shard wrapper, dispatch-build-test.sh: dispatch_twobuild_previous_test in
# three shards with one dedicated group, as Bazel's shard_count runs it, and the others and each unsharded
# case once. A test argument the wrapper refuses fails that target here as it does on the build service.
cat > "$work/bin/tagged-tests" << 'SH'
#!/usr/bin/env bash
if [[ $3 == --sequential ]]; then echo TestGroupA; else echo '^(TestGroupA|TestPool)$'; fi
SH
cat > "$work/bin/inner" << 'SH'
#!/usr/bin/env bash
[[ $1 == -test.list ]] && echo TestGroupA
SH
cat > "$work/bin/go-test" << 'SH'
#!/usr/bin/env bash
[[ ${1-} != --tagged ]] || { shift 4; set -- "$1" -test.run '^(TestGroupA|TestPool)$' "${@:2}"; }
shift
run='' skip=''
while (($# > 0)); do
  case $1 in
    -test.run) run=$2 && shift ;;
    -test.run=*) run=${1#*=} ;;
    -test.skip) skip=$2 && shift ;;
    -test.skip=*) skip=${1#*=} ;;
  esac
  shift
done
echo "go-test: -test.run $run -test.skip $skip"
build() { printf '    twobuild_harness_test.go:99: %s holds the build of commit %s\n' "$1" "$2"; }
if [[ -n $FAKE_PREV && ! -e $FAKE/nobuild-${FAKE_LABEL##*:} ]]; then
  build DISPATCH_PREVIOUS_BUILD "$(cat "$FAKE/loaded" 2> /dev/null || printf %s "$FAKE_PREV")"
fi
name=${run#^(}
name=${name%%)*}
if [[ $name != *'|'* ]]; then
  [[ ! -e $FAKE/nothing-$name ]] || exit 0
  if [[ $run == */* && ! -e $FAKE/nosub-$name ]]; then
    build DISPATCH_ROLLBACK_FLOOR_BUILD "$(cat "$FAKE/floor")"
    printf '    --- PASS: %s/rollback-floor (0.00s)\n' "$name"
  fi
  printf -- '--- PASS: %s (0.00s)\n' "$name"
  [[ ! -e $FAKE/fail-$name ]] || exit 3
else
  printf -- '--- PASS: TestPool (0.00s)\n'
fi
SH
cat > "$work/bin/fake-bazel" << 'SH'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$FAKE/calls"
while [[ ${1-} == --* ]]; do shift; done
case ${1-} in
  query)
    case ${!#} in
      *dispatch_previous_release*) cat "$FAKE/query-previous" 2> /dev/null ;;
      *dispatch_earlier_page_release*) cat "$FAKE/query-earlier" 2> /dev/null ;;
      *) cat "$FAKE/query-all" 2> /dev/null ;;
    esac
    exit 0
    ;;
  test) shift ;;
  *) exit 2 ;;
esac
events='' prev='' sharded=1 args=() labels=()
while (($# > 0)); do
  case $1 in
    --build_event_json_file=*) events=${1#*=} ;;
    --repo_env=TWO_BUILDS_PREVIOUS=*) prev=${1#*=TWO_BUILDS_PREVIOUS=} ;;
    --test_sharding_strategy=disabled) sharded=0 ;;
    --test_arg=*) args+=("${1#--test_arg=}") ;;
    --) shift && labels=("$@") && break ;;
  esac
  shift
done
go_target() {
  local label=$1 log=$2 status=0 index
  local -a env=(TEST_SRCDIR="$FAKE" FAKE="$FAKE" FAKE_PREV="$prev" FAKE_LABEL="$label" DISPATCH_TWOBUILD_DEDICATED_TESTS=TestGroupA)
  local -a wrapper=(bash "$SHARD_WRAPPER" --wrapper "$BIN/go-test" --tagged "$BIN/tagged-tests" twobuild packages/envoy/cmd/dispatch "$BIN/inner")
  if [[ $label == *:dispatch_twobuild_previous_test && $sharded == 1 ]]; then
    for index in 0 1 2; do
      env "${env[@]}" TEST_TMPDIR="$(mktemp -d)" TEST_TOTAL_SHARDS=3 TEST_SHARD_INDEX=$index TEST_SHARD_STATUS_FILE="$FAKE/shard-status" \
        "${wrapper[@]}" ${args[@]+"${args[@]}"} >> "$log" 2>&1 || status=$?
    done
  else
    env "${env[@]}" TEST_TMPDIR="$(mktemp -d)" "${wrapper[@]}" ${args[@]+"${args[@]}"} >> "$log" 2>&1 || status=$?
  fi
  return "$status"
}
browser_target() {
  local label=$1 log=$2 name=${1##*:} commit
  if grep -qxF -- "$label" "$FAKE/query-earlier" 2> /dev/null; then commit=$(cat "$FAKE/earlier"); else commit=${prev:-$(cat "$FAKE/pinned")}; fi
  [[ -e $FAKE/nobuild-$name ]] || printf 'cross-build-run: DISPATCH_PREVIOUS_BUILD holds the build of commit %s\n' "$commit" >> "$log"
  [[ ! -e $FAKE/fail-$name ]]
}
failed=0
for label in "${labels[@]}"; do
  log=$FAKE/test-$RANDOM$RANDOM.log
  : > "$log"
  status=PASSED
  case $label in
    //packages/envoy/cmd/dispatch:*) go_target "$label" "$log" || status=FAILED ;;
    *) browser_target "$label" "$log" || status=FAILED ;;
  esac
  [[ $status == PASSED ]] || failed=1
  if [[ -n $events ]]; then
    jq -cn --arg label "$label" --arg uri "file://$log" \
      '{id: {testResult: {label: $label}}, testResult: {testActionOutput: [{name: "test.log", uri: $uri}]}}' >> "$events"
    [[ -e $FAKE/nosummary-${label##*:} ]] ||
      jq -cn --arg label "$label" --arg status "$status" '{id: {testSummary: {label: $label}}, testSummary: {overallStatus: $status}}' >> "$events"
  fi
done
((failed == 0)) || exit 3
SH
chmod +x "$work/bin/tagged-tests" "$work/bin/inner" "$work/bin/go-test" "$work/bin/fake-bazel"
export FAKE=$work/fake BIN=$work/bin SHARD_WRAPPER=$shard_wrapper RELEASE_PAIRS_BAZEL="fake-bazel --startup" RELEASE_PAIRS_RESULT=$work/result.json
mkdir "$FAKE"
previous=$(printf 'a%.0s' {1..40})
floor=$(printf 'b%.0s' {1..40})
earlier=$(printf 'c%.0s' {1..40})
printf %s "$floor" > "$FAKE/floor"
printf %s "$earlier" > "$FAKE/earlier"
printf %s "$zero" > "$FAKE/pinned"
compat=//packages/dispatch:e2e_cross_build_previous_compatibility
count_zero=//packages/dispatch:e2e_cross_build_previous_count_zero
roll=//packages/dispatch:e2e_multiprocess_two_builds_3_roll_to_a
printf '%s\n' "$compat" "$count_zero" "$roll" > "$FAKE/query-all"
printf '%s\n' "$compat" "$roll" > "$FAKE/query-previous"
printf '%s\n' "$count_zero" > "$FAKE/query-earlier"
run_set() {
  rm -f -- "$FAKE/calls" "$RELEASE_PAIRS_RESULT"
  bash "$pairs" test "$1" "${2:-$previous}" --config=remote > "$work/out" 2> "$work/err" || echo "exit $?"
}
calls() { sed -n "$1"p "$FAKE/calls"; }
result() { jq -c "$1" "$RELEASE_PAIRS_RESULT"; }

echo "Case: the shard wrapper, run as the fake Bazel runs it"
wrapper_run() {
  env TEST_SRCDIR="$FAKE" TEST_TMPDIR="$(mktemp -d)" FAKE_PREV='' FAKE_LABEL=x DISPATCH_TWOBUILD_DEDICATED_TESTS=TestGroupA \
    TEST_TOTAL_SHARDS=3 TEST_SHARD_INDEX=2 TEST_SHARD_STATUS_FILE="$FAKE/shard-status" \
    bash "$shard_wrapper" --wrapper "$work/bin/go-test" --tagged "$work/bin/tagged-tests" twobuild packages/envoy/cmd/dispatch \
    "$work/bin/inner" "$@" > /dev/null 2>&1 || echo "exit $?"
}
check "a shard with no test argument runs" "$(is "$(wrapper_run)" "")"
check "a shard refuses -test.skip=/^rollback-floor\$, as the build service's wrapper does" "$(is "$(wrapper_run '-test.skip=/^rollback-floor$')" "exit 2")"

echo "Case: the transition set"
check "it passes" "$(is "$(run_set transition)" "")"
check "one bazel test a test, then the previous schema" "$(is "$(wc -l < "$FAKE/calls" | tr -d ' ')" 5)"
check "each takes the release, one unsharded test, then the caller's options" \
  "$(contains "$(calls 3)" "test --config=ci .*--repo_env=TWO_BUILDS_PREVIOUS=$previous .*--test_sharding_strategy=disabled --test_arg=-test.run=^(TestC)\\$ .*--config=remote -- //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test$")"
check "each skips the rollback-floor subtests, which are not this release's, where the wrapper takes that unsharded" \
  "$(contains "$(calls 3)" "--test_arg=-test.skip=/\\^rollback-floor\\$ --config=remote")"
check "the previous schema target runs whole" \
  "$(contains "$(calls 5)" "--repo_env=TWO_BUILDS_PREVIOUS=$previous .*--config=remote -- //packages/envoy/cmd/dispatch:dispatch_previous_schema_test$")"
check "the startup options come first" "$(contains "$(calls 1)" "^--startup test ")"
check "the result names each case, its status and the build its log says it loaded" \
  "$(is "$(result '[.set, .commit, .tested, .conclusion, .failures, (.cases | map([.case, .status, .loaded.DISPATCH_PREVIOUS_BUILD[0]]))]')" \
    "[\"transition\",\"$previous\",\"$tested\",\"success\",[],[[\"TestA\",\"passed\",\"$previous\"],[\"TestB\",\"passed\",\"$previous\"],[\"TestC\",\"passed\",\"$previous\"],[\"TestD\",\"passed\",\"$previous\"],[\"//packages/envoy/cmd/dispatch:dispatch_previous_schema_test\",\"passed\",\"$previous\"]]]")"
printf 'd%.0s' {1..40} > "$FAKE/loaded"
run_set transition > /dev/null
check "it names another build when the tests loaded one" "$(is "$(result '.loaded.DISPATCH_PREVIOUS_BUILD')" "[\"$(< "$FAKE/loaded")\"]")"
rm "$FAKE/loaded"
touch "$FAKE/nothing-TestC"
check "a filter that ran nothing fails" "$(is "$(run_set transition)" "exit 1")"
check "it names the test" "$(contains "$(< "$work/err")" "TestC (the test log shows no pass of it, so the filter ran nothing)")"
check "the other tests still ran" "$(is "$(wc -l < "$FAKE/calls" | tr -d ' ')" 5)"
check "the result says so" "$(is "$(result '[.conclusion, (.failures | length), (.cases[] | select(.case == "TestC") | .status)]')" '["failure",1,"absent"]')"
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
check "each case is the subtest, with the rollback floor it loaded" \
  "$(is "$(result '[.set, .conclusion, (.cases | map([.case, .loaded.DISPATCH_ROLLBACK_FLOOR_BUILD[0]]))]')" \
    "[\"rollback-floor\",\"success\",[[\"TestA/rollback-floor\",\"$floor\"],[\"TestB/rollback-floor\",\"$floor\"]]]")"
touch "$FAKE/nosub-TestA" "$FAKE/nosub-TestB"
check "no rollback-floor subtest fails" "$(is "$(run_set rollback-floor "$floor")" "exit 1")"
check "it says so" "$(contains "$(< "$work/err")" "ran a rollback-floor subtest")"
rm "$FAKE/nosub-TestA" "$FAKE/nosub-TestB"

echo "Case: the full set"
check "it passes" "$(is "$(run_set full)" "")"
check "one bazel test of the four Dispatch targets, with no test argument, which each shard of the wrapper takes" \
  "$(contains "$(calls 4)" "test --config=ci .*--repo_env=TWO_BUILDS_PREVIOUS=$previous .*--config=remote -- //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_documents_test //packages/envoy/cmd/dispatch:dispatch_previous_schema_test //packages/envoy/cmd/dispatch:dispatch_issue_rls_previous_test$")"
check "which gives no test argument" "$(is "$(calls 4 | grep -c -- --test_arg)" 0)"
check "then one of the end-to-end tests whose data names the previous release, not the earlier page's" \
  "$(contains "$(calls 5)" "--config=remote -- $compat $roll$")"
check "both take the release" "$(is "$(grep -c -- "--repo_env=TWO_BUILDS_PREVIOUS=$previous " "$FAKE/calls")" 2)"
check "the result has each case passed beside the release" \
  "$(is "$(result '[.conclusion, (.cases | map(select(.status == "passed" and .loaded.DISPATCH_PREVIOUS_BUILD == ["'"$previous"'"])) | length)]')" '["success",6]')"
sed 's/run_bazel "${caller\[@\]}" -- "${go\[@\]}"/run_bazel "--test_arg=-test.skip=\/^rollback-floor$" "${caller[@]}" -- "${go[@]}"/' "$pairs" > "$work/skipping.sh"
check "the copy gives the Dispatch targets that skip" "$(is "$(grep -c 'run_bazel "--test_arg=-test.skip=/^rollback-floor\$" "${caller\[@\]}" -- "${go\[@\]}"' "$work/skipping.sh")" 1)"
check "a set that gives the shards -test.skip=/^rollback-floor\$ fails, as the wrapper refuses it" \
  "$(is "$(bash "$work/skipping.sh" test full "$previous" > /dev/null 2> "$work/err" || echo "exit $?")" "exit 1")"
check "it names the Dispatch targets" "$(contains "$(< "$work/err")" "//packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test (failed)")"
: > "$FAKE/query-all"
check "a query that names no end-to-end test fails" "$(is "$(run_set full)" "exit 1")"
printf '%s\n' "$compat" "$count_zero" "$roll" > "$FAKE/query-all"
printf '%s\n' "$compat" "$count_zero" "$roll" > "$FAKE/query-previous"
check "an end-to-end test whose data names both releases fails" "$(is "$(run_set full)" "exit 1")"
check "it names the test" "$(contains "$(< "$work/err")" "$count_zero names both the previous release and the earlier page's release")"
printf '%s\n' "$compat" "$roll" > "$FAKE/query-previous"
: > "$FAKE/query-earlier"
check "an end-to-end test whose data names neither fails" "$(is "$(run_set full)" "exit 1")"
check "it names the test" "$(contains "$(< "$work/err")" "$count_zero names neither")"
printf '%s\n' "$count_zero" > "$FAKE/query-earlier"
bash "$pairs" test full abc > /dev/null 2> "$work/err" || :
check "a commit that is not a full commit fails" "$(contains "$(< "$work/err")" "give a full commit")"

echo "Case: the earlier page"
check "it passes" "$(is "$(run_set earlier-page "$earlier")" "")"
check "one bazel test of the end-to-end tests whose data names the earlier page's release" \
  "$(contains "$(calls 4)" "--config=remote -- $count_zero$")"
check "with no previous release, which those tests do not read" "$(is "$(grep -c TWO_BUILDS_PREVIOUS "$FAKE/calls")" 0)"
check "each case loaded the earlier page's commit" \
  "$(is "$(result '[.set, .commit, .conclusion, (.cases | map([.case, .status, .loaded.DISPATCH_PREVIOUS_BUILD[0]]))]')" \
    "[\"earlier-page\",\"$earlier\",\"success\",[[\"$count_zero\",\"passed\",\"$earlier\"]]]")"

echo "Case: the record of a run"
jq -cn --arg p "$previous" --arg f "$floor" --arg e "$earlier" '[{tag: "legion-envoy-v2.0.0", commit: $p, set: "full"},
  {tag: "legion-envoy-v1.0.0", commit: $p, set: "transition"}, {tag: "", commit: $f, set: "rollback-floor"},
  {tag: "", commit: $e, set: "earlier-page"}]' > "$work/window"
results=$work/results
mkdir "$results"
keep() {
  run_set "$1" "$2" > /dev/null
  jq --argjson attempt "$3" '. + {attempt: $attempt, run_url: "https://example.test/\(.set)/\($attempt)"}' "$RELEASE_PAIRS_RESULT" \
    > "$results/$1-$2-$3.json"
}
keep full "$previous" 1
keep transition "$previous" 1
keep rollback-floor "$floor" 1
keep earlier-page "$earlier" 1
record() { bash "$pairs" record legion-envoy-v3.0.0 "$tested" "${1:-0}" 7 1 "$work/window" "$results" > "$work/record" 2> "$work/err" || echo "exit $?"; }
conclusions() { jq -c '[.pairs[] | [.set, .conclusion]]' "$work/record"; }
problems() { jq -r --arg set "$1" '.pairs[] | select(.set == $set) | .failures | join("; ")' "$work/record"; }
all_ok='[["full","success"],["transition","success"],["rollback-floor","success"],["earlier-page","success"]]'
check "each pair succeeded" "$(is "$(record)" "")"
check "the record names the release, its commit, the run and each pair" \
  "$(is "$(jq -c '[.release, .commit, .run, .attempt, .round, (.pairs | length)]' "$work/record")" "[\"legion-envoy-v3.0.0\",\"$tested\",7,1,0,4]")"
check "each pair succeeded" "$(is "$(conclusions)" "$all_ok")"
check "check passes it" "$(is "$(bash "$pairs" check "$work/record" 2>&1 || echo "exit $?")" "")"
check "missing names nothing" "$(is "$(bash "$pairs" missing "$work/record")" "")"
edit() { jq "$2" "$results/$1" > "$work/edited" && mv "$work/edited" "$results/$1"; }
keep_copy() { cp "$results/$1" "$work/kept"; }
put_back() { mv "$work/kept" "$results/$1"; }
keep_copy "full-$previous-1.json"
edit "full-$previous-1.json" 'del(.cases[] | select(.case == "//packages/envoy/cmd/dispatch:dispatch_twobuild_previous_documents_test"))'
record > /dev/null
check "a full result with one required case absent fails" "$(is "$(conclusions)" '[["full","failure"],["transition","success"],["rollback-floor","success"],["earlier-page","success"]]')"
check "it names the case" "$(contains "$(problems full)" "the roster case //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_documents_test has no result")"
put_back "full-$previous-1.json"
keep_copy "full-$previous-1.json"
edit "full-$previous-1.json" "del(.cases[] | select(.case == \"$roll\"))"
record > /dev/null
check "a full result with no two-build web case fails" "$(contains "$(problems full)" "no e2e_multiprocess_two_builds case has a result")"
put_back "full-$previous-1.json"
keep_copy "full-$previous-1.json"
edit "full-$previous-1.json" "(.cases[] | select(.case == \"$compat\") | .loaded) = {}"
record > /dev/null
check "a full result where one case shows no build fails" "$(is "$(problems full)" "$compat shows no build of DISPATCH_PREVIOUS_BUILD")"
put_back "full-$previous-1.json"
keep_copy "full-$previous-1.json"
edit "full-$previous-1.json" ".cases += [{case: \"$count_zero\", status: \"passed\", loaded: {DISPATCH_PREVIOUS_BUILD: [\"$earlier\"]}}]"
record > /dev/null
check "a full result that counts an earlier page case, which loaded another build, fails" \
  "$(is "$(problems full)" "$count_zero loaded DISPATCH_PREVIOUS_BUILD of $earlier, not $previous")"
put_back "full-$previous-1.json"
keep_copy "earlier-page-$earlier-1.json"
edit "earlier-page-$earlier-1.json" '.cases = []'
record > /dev/null
check "an earlier page result with its only case absent fails" "$(is "$(problems earlier-page)" "no end-to-end case of the earlier page has a result")"
put_back "earlier-page-$earlier-1.json"
keep_copy "earlier-page-$earlier-1.json"
edit "earlier-page-$earlier-1.json" '.cases[0].loaded = {}'
record > /dev/null
check "an earlier page result whose case shows no build fails" "$(is "$(problems earlier-page)" "$count_zero shows no build of DISPATCH_PREVIOUS_BUILD")"
put_back "earlier-page-$earlier-1.json"
keep_copy "transition-$previous-1.json"
edit "transition-$previous-1.json" 'del(.cases[] | select(.case | endswith(":dispatch_previous_schema_test")))'
record > /dev/null
check "a transition result without the previous schema case fails" "$(contains "$(problems transition)" "the roster case //packages/envoy/cmd/dispatch:dispatch_previous_schema_test has no result")"
put_back "transition-$previous-1.json"
keep_copy "transition-$previous-1.json"
edit "transition-$previous-1.json" '(.cases[] | select(.case == "TestA") | .loaded) = {}'
record > /dev/null
check "a transition case that opens no previous build is no failure" "$(is "$(conclusions)" "$all_ok")"
put_back "transition-$previous-1.json"
keep_copy "full-$previous-1.json"
edit "full-$previous-1.json" ".tested = \"$zero\""
check "a result for another commit than the release's fails" "$(is "$(record)" "")"
check "as a failure" "$(is "$(jq -r '.pairs[0].conclusion' "$work/record")" failure)"
check "it names both commits" "$(is "$(problems full)" "the leg tested $zero, not the release commit $tested")"
check "check fails it" "$(is "$(bash "$pairs" check "$work/record" 2> "$work/err" || echo "exit $?")" "exit 1")"
check "and names the pair" "$(contains "$(< "$work/err")" "full beside legion-envoy-v2.0.0 ($previous): failure")"
put_back "full-$previous-1.json"
mv "$results/rollback-floor-$floor-1.json" "$work/kept"
record > /dev/null
check "a pair with no result is missing" "$(is "$(conclusions)" '[["full","success"],["transition","success"],["rollback-floor","missing"],["earlier-page","success"]]')"
check "missing names it to run again" "$(is "$(bash "$pairs" missing "$work/record")" "rollback-floor:$floor")"
check "it counts the runs again before this one" "$(is "$(jq -c '.pairs[2] | [.conclusion, .retries]' "$work/record")" '["missing",0]')"
record 2 > /dev/null
check "in round 2 a pair with no result is terminal-missing" "$(is "$(jq -c '.pairs[2] | [.conclusion, .retries]' "$work/record")" '["terminal-missing",2]')"
check "which missing does not name to run again" "$(is "$(bash "$pairs" missing "$work/record")" "")"
check "and check fails" "$(is "$(bash "$pairs" check "$work/record" > /dev/null 2>&1 || echo "exit $?")" "exit 1")"
mv "$work/kept" "$results/rollback-floor-$floor-1.json"
jq -n --arg f "$floor" '{set: "rollback-floor", commit: $f, conclusion: "cancelled", loaded: {}, failures: ["the pair script wrote no result"], attempt: 2}' \
  > "$results/rollback-floor-$floor-2.json"
record > /dev/null
check "a later attempt that was cancelled is missing, not the earlier result" "$(is "$(jq -r '.pairs[2].conclusion' "$work/record")" missing)"
check "it says why" "$(contains "$(problems rollback-floor)" "no usable result: cancelled")"
jq '.conclusion = "missing"' "$results/rollback-floor-$floor-2.json" > "$work/edited" && mv "$work/edited" "$results/rollback-floor-$floor-2.json"
record > /dev/null
check "and so is one the workflow wrote as missing" "$(is "$(bash "$pairs" missing "$work/record")" "rollback-floor:$floor")"
rm "$results/rollback-floor-$floor-2.json"
jq '.loaded.DISPATCH_PREVIOUS_BUILD = ["'"$floor"'"] | .cases[0].loaded.DISPATCH_PREVIOUS_BUILD = ["'"$floor"'"] | .attempt = 2' \
  "$results/full-$previous-1.json" > "$results/full-$previous-2.json"
record > /dev/null
check "the latest attempt decides" "$(is "$(jq -r '.pairs[0].conclusion' "$work/record")" failure)"
rm "$results/full-$previous-2.json"
check "a round out of range fails" "$(is "$(record 3)" "exit 1")"
echo '[]' > "$results/junk.json"
check "a file that is no result fails" "$(is "$(record)" "exit 1")"
rm "$results/junk.json"
echo '[]' > "$work/window-empty"
check "an empty window fails" \
  "$(is "$(bash "$pairs" record legion-envoy-v3.0.0 "$tested" 0 7 1 "$work/window-empty" "$results" > "$work/record" 2> /dev/null || echo "exit $?")" "exit 1")"
check "it writes no record" "$(is "$(wc -c < "$work/record" | tr -d ' ')" 0)"

echo "Case: dispatch-two-builds.json from the records of several runs"
records=$work/records
mkdir "$records"
write_record() {
  local run=$1 round=$2
  shift 2
  jq -n --arg tested "$tested" --argjson run "$run" --argjson round "$round" \
    '{release: "legion-envoy-v3.0.0", commit: $tested, run: $run, attempt: 1, round: $round,
      pairs: [$ARGS.positional[] | split("=") | {tag: "", set: (.[0] | split(":")[0]), commit: (.[0] | split(":")[1]), conclusion: .[1]}]}' \
    --args "$@" > "$records/dispatch-two-builds-$run-1.json"
}
merge() { bash "$pairs" merge legion-envoy-v3.0.0 "$records"/*.json 2> "$work/err" | jq -c '[.pairs[] | [.set, .commit[0:1], .conclusion, .run]]'; }
write_record 10 0 "full:$previous=success" "rollback-floor:$floor=success"
write_record 30 0 "transition:$earlier=success"
check "a run that finished first keeps its pairs beside the window" \
  "$(is "$(merge)" '[["full","a","success",10],["rollback-floor","b","success",10],["transition","c","success",30]]')"
write_record 20 0 "transition:$floor=failure"
check "a run that started before and finished after the other (C, then B) leaves both" \
  "$(is "$(merge)" '[["full","a","success",10],["rollback-floor","b","success",10],["transition","b","failure",20],["transition","c","success",30]]')"
write_record 40 1 "rollback-floor:$floor=missing"
check "a later run with no result keeps the earlier result" "$(contains "$(merge)" '\["rollback-floor","b","success",10\]')"
write_record 50 2 "rollback-floor:$floor=failure"
check "a later final result does not replace the first" "$(contains "$(merge)" '\["rollback-floor","b","success",10\]')"
check "the file names each run and its round" \
  "$(is "$(bash "$pairs" merge legion-envoy-v3.0.0 "$records"/*.json | jq -c '[.runs[] | [.run, .round]]')" '[[10,0],[20,0],[30,0],[40,1],[50,2]]')"
rm "$records"/dispatch-two-builds-{10,20,30,50}-1.json
check "a pair that every run missed is missing" "$(is "$(merge)" '[["rollback-floor","b","missing",40]]')"
write_record 60 2 "rollback-floor:$floor=terminal-missing"
write_record 70 0 "rollback-floor:$floor=success"
check "terminal-missing is final as well" "$(is "$(merge)" '[["rollback-floor","b","terminal-missing",60]]')"
rm "$records"/dispatch-two-builds-{60,70}-1.json
jq '.commit = "'"$zero"'"' "$records/dispatch-two-builds-40-1.json" > "$records/dispatch-two-builds-41-1.json"
check "records of two commits do not merge" "$(is "$(bash "$pairs" merge legion-envoy-v3.0.0 "$records"/*.json > /dev/null 2>&1 || echo "exit $?")" "exit 1")"
check "a record of another release fails" \
  "$(is "$(bash "$pairs" merge legion-envoy-v9.0.0 "$records/dispatch-two-builds-40-1.json" > /dev/null 2>&1 || echo "exit $?")" "exit 1")"

cat > "$work/bin/gh" << 'SH'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$GHF/calls"
case "$1 $2" in
  'workflow run')
    tries=$(($(cat "$GHF/tries" 2> /dev/null || echo 0) + 1))
    echo "$tries" > "$GHF/tries"
    if ((tries <= $(cat "$GHF/refuse" 2> /dev/null || echo 0))); then echo 'HTTP 502: Bad Gateway' >&2 && exit 1; fi
    printf '%s\n' "$*" >> "$GHF/started"
    ;;
  'release download')
    out=
    for ((i = 1; i <= $#; i++)); do if [[ ${!i} == -O ]]; then j=$((i + 1)) && out=${!j}; fi; done
    cp "$GHF/assets/$3/dispatch-two-builds.json" "$out"
    ;;
  api\ *)
    shift
    [[ $1 != --paginate ]] || shift
    path=$1 filter=
    if [[ ${2-} == --jq ]]; then filter=$3; fi
    case $path in
      */releases\?per_page=100) cat "$GHF/releases.json" ;;
      */runs\?event=workflow_dispatch\&created=%3E%3D*\&per_page=100) jq -r "$filter" "$GHF/runs.json" ;;
      */contents/.github/scripts/release-pairs.sh\?ref=*)
        tag=${path#*ref=}
        if [[ -e $GHF/none-$tag ]]; then echo 'gh: Not Found (HTTP 404)' >&2 && exit 1; fi
        if [[ -e $GHF/broken-$tag ]]; then echo 'gh: Server Error (HTTP 502)' >&2 && exit 1; fi
        ;;
      *) echo "gh: no answer for $*" >&2 && exit 2 ;;
    esac
    ;;
  *) echo "gh: no answer for $*" >&2 && exit 2 ;;
esac
SH
chmod +x "$work/bin/gh"
export GHF=$work/gh GITHUB_REPOSITORY=cybermonklabs/legion RELEASE_PAIRS_RETRY_DELAY=0
mkdir -p "$GHF/assets"

echo "Case: a start of the workflow"
start() { rm -f "$GHF/tries" "$GHF/started" "$GHF/calls"; bash "$pairs" start main "$@" > "$work/out" 2> "$work/err" || echo "exit $?"; }
check "it starts a workflow_dispatch run with each input" "$(is "$(start legion-envoy-v3.0.0 "$previous" "full:$floor" 1)" "")"
check "at the ref, once" \
  "$(is "$(< "$GHF/started")" "workflow run dispatch-release-pairs.yaml -R cybermonklabs/legion --ref main -f release=legion-envoy-v3.0.0 -f extra=$previous -f retry=full:$floor -f round=1")"
echo 2 > "$GHF/refuse"
check "two refused tries and a third that starts it pass" "$(is "$(start legion-envoy-v3.0.0 "" "" 0)" "")"
check "after three tries" "$(is "$(grep -c '^workflow run' "$GHF/calls")" 3)"
echo 3 > "$GHF/refuse"
check "three refused tries fail" "$(is "$(start legion-envoy-v3.0.0 "" "" 0)" "exit 1")"
check "it names the release" "$(contains "$(< "$work/err")" "did not start for legion-envoy-v3.0.0 after three tries")"
check "and tried three times, no more" "$(is "$(grep -c '^workflow run' "$GHF/calls")" 3)"
rm "$GHF/refuse"
check "a malformed pair fails before any try" "$(is "$(start legion-envoy-v3.0.0 "" "nightly:$floor" 0)" "exit 1")"
check "it tried nothing" "$(is "$(if [[ -f $GHF/calls ]]; then grep -c '^workflow run' "$GHF/calls"; else echo 0; fi)" 0)"

echo "Case: the scheduled reconcile"
clock=$(date -u +%s)
at() { date -u -d "@$((clock - $1 * 60))" +%Y-%m-%dT%H:%M:%SZ; }
jq -n --arg fresh "$(at 5)" --arg a "$(at 30)" --arg b "$(at 60)" --arg c "$(at 90)" --arg d "$(at 120)" --arg d2 "$(at 125)" \
  --arg e "$(at 150)" --arg f "$(at 180)" --arg g "$(at 200)" --arg old "$(at 4000)" '
  def rel($tag; $at; $assets): {tag_name: $tag, draft: false, published_at: $at, assets: ([$assets[] | {name: .}] + [{name: "SHA256SUMS"}])};
  [rel("legion-envoy-v9.0.0"; $fresh; []), rel("legion-envoy-v8.0.0"; $a; []),
    rel("legion-envoy-v7.0.0"; $b; ["dispatch-two-builds-5-1.json", "dispatch-two-builds.json"]),
    rel("legion-envoy-v6.0.0"; $c; ["dispatch-two-builds-4-1.json", "dispatch-two-builds.json"]),
    rel("legion-envoy-v5.0.0"; $d; []), rel("legion-envoy-v4.1.0"; $d2; ["dispatch-two-builds-3-1.json"]),
    rel("legion-envoy-v4.0.0"; $e; []),
    rel("legion-envoy-v3.0.0"; $f; []), rel("legion-envoy-v2.0.0"; $g; []), rel("legion-envoy-v1.0.0"; $old; [])]' > "$GHF/releases.json"
jq -n '{workflow_runs: ([{status: "in_progress", display_title: "Dispatch release pairs · legion-envoy-v5.0.0"},
  {status: "completed", display_title: "Dispatch release pairs · legion-envoy-v8.0.0"}] +
  [range(6) | {status: "completed", display_title: "Dispatch release pairs · legion-envoy-v4.0.0"}])}' > "$GHF/runs.json"
mkdir -p "$GHF/assets/legion-envoy-v7.0.0" "$GHF/assets/legion-envoy-v6.0.0"
jq -n '{pairs: [{set: "full", commit: "'"$previous"'", conclusion: "success"}]}' > "$GHF/assets/legion-envoy-v7.0.0/dispatch-two-builds.json"
jq -n '{pairs: [{set: "full", commit: "'"$previous"'", conclusion: "success"}, {set: "earlier-page", commit: "'"$earlier"'", conclusion: "missing"},
  {set: "rollback-floor", commit: "'"$floor"'", conclusion: "missing"}, {set: "transition", commit: "'"$zero"'", conclusion: "terminal-missing"}]}' \
  > "$GHF/assets/legion-envoy-v6.0.0/dispatch-two-builds.json"
touch "$GHF/none-legion-envoy-v3.0.0"
reconcile() { rm -f "$GHF/tries" "$GHF/started" "$GHF/calls"; bash "$pairs" reconcile main > "$work/out" 2> "$work/err" || echo "exit $?"; }
check "it passes" "$(is "$(reconcile)" "")"
check "it starts the release with no record, the missing pairs of another, and the one whose record has no file" \
  "$(is "$(sed 's/ -R cybermonklabs\/legion --ref main//' "$GHF/started")" "$(printf '%s\n' \
    "workflow run dispatch-release-pairs.yaml -f release=legion-envoy-v8.0.0 -f extra= -f retry= -f round=0" \
    "workflow run dispatch-release-pairs.yaml -f release=legion-envoy-v6.0.0 -f extra= -f retry=earlier-page:$earlier rollback-floor:$floor -f round=0" \
    "workflow run dispatch-release-pairs.yaml -f release=legion-envoy-v4.1.0 -f extra= -f retry= -f round=0")")"
check "it leaves a release published in the last 15 minutes to its publisher's start" "$(is "$(contains "$(< "$work/out")" "v9")" false)"
check "it leaves a release that a run is testing" "$(contains "$(< "$work/out")" "a run of dispatch-release-pairs.yaml is testing legion-envoy-v5.0.0")"
check "it leaves a release that six runs tested" "$(contains "$(< "$work/out")" "legion-envoy-v4.0.0 has had 6 runs in two days, so it gets no more from here")"
check "it stops at the first release with no release-pairs.sh" "$(contains "$(< "$work/out")" "legion-envoy-v3.0.0 and each older release hold no release-pairs.sh")"
check "and asks nothing of the older ones" "$(is "$(grep -c 'legion-envoy-v2.0.0\|legion-envoy-v1.0.0' "$GHF/calls")" 0)"
echo 1 > "$GHF/refuse"
check "a start refused once still starts" "$(is "$(reconcile)" "")"
echo 9 > "$GHF/refuse"
check "starts that fail fail the reconcile" "$(is "$(reconcile)" "exit 1")"
check "it counts them" "$(contains "$(< "$work/err")" "3 runs did not start")"
rm "$GHF/refuse"
touch "$GHF/broken-legion-envoy-v8.0.0"
check "a contents read that fails, not a 404, fails the reconcile" "$(is "$(reconcile)" "exit 1")"
check "it names the release" "$(contains "$(< "$work/err")" "cannot tell whether legion-envoy-v8.0.0 holds release-pairs.sh")"
check "and starts nothing" "$(is "$(if [[ -f $GHF/started ]]; then wc -l < "$GHF/started" | tr -d ' '; else echo 0; fi)" 0)"

summary "the release pairs"
