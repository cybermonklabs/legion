#!/usr/bin/env bash
# Tests for the daily refresh of the test-times table and its reader, over a stand-in gh that
# serves the runs a case names, and the real test-times writer (TEST_TIMES_REFRESH_TEST_TOOL, the
# built //tools/bazelci/cmd/test-times):
#   - test-times-refresh.sh measure: a passed merge group is read and its artifacts kept only as
#     update reads them, a run whose artifacts do not download and one whose evidence update refuses
#     are each left out by name, the table it writes starts from the last refresh's rows, the
#     committed table is never written, and an empty list or no run left fails by name;
#   - test-times-latest.sh: the newest refresh's table is chosen and named, and the committed table
#     is chosen, with a notice that says why, where the run list cannot be read, no refresh passed,
#     its artifact does not download or holds no table.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
refresh="$script_dir/test-times-refresh.sh"
latest="$script_dir/test-times-latest.sh"
tool=${TEST_TIMES_REFRESH_TEST_TOOL:?the built //tools/bazelci/cmd/test-times}
case $tool in /*) ;; *) tool=$PWD/$tool ;; esac
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
# One removal, of this harness's own root by its exact path.
trap 'rm -rf "$work"' EXIT

head_sha=0123456789abcdef0123456789abcdef01234567

# table <seconds of //:a> <its run>: a table in the writer's own format whose one row is //:a.
table() {
  printf '{\n  "head": "%s",\n  "runs": {\n    "pack": ["1"],\n    "ordinary": [],\n    "pair": []\n  },\n  "targets": {\n    "//:a": {\n      "uncached_seconds": %s,\n      "uncached_runs": ["%s"]\n    }\n  },\n  "limits": {}\n}\n' \
    "$head_sha" "$1" "$2"
}

# new_case <what it tests> <row seconds of //:a>: a fresh case, $case, with a checkout holding a
# committed table whose one row is //:a at the given seconds from run 1, a served directory and a
# stand-in gh.
new_case() {
  echo "case: $1"
  case=$(mktemp -d "$work/case.XXXXXX")
  mkdir -p "$case/checkout/.github/ci" "$case/served" "$case/bin"
  table "$2" 1 > "$case/checkout/.github/ci/test-times.json"
  git -C "$case/checkout" init --quiet
  git -C "$case/checkout" add .
  git -C "$case/checkout" -c user.name=t -c user.email=t@example.com commit --quiet -m table
  : > "$case/served/listed"
  : > "$case/served/refreshes"
  cat > "$case/bin/gh" <<'GH'
#!/usr/bin/env bash
# The stand-in gh: the served directory's lists, records and artifacts, and every call logged. A
# list is served as the answer its --jq filter would give.
set -euo pipefail
served=${STAND_IN_SERVED:?}
echo "$*" >> "$served/calls"
if [ "$1" = api ]; then
  case $2 in
    */actions/workflows/ci.yaml/runs\?*) cat "$served/listed" ;;
    */actions/workflows/test-times-refresh.yaml/runs\?*)
      [ ! -e "$served/refreshes-fail" ] || { echo "HTTP 500: stand-in refuses" >&2; exit 1; }
      cat "$served/refreshes"
      ;;
    */actions/runs/*) cat "$served/${2##*/}/run.json" ;;
    *) echo "stand-in gh: no answer for $2" >&2; exit 1 ;;
  esac
elif [ "$1 $2" = "run download" ]; then
  run=$3
  dir=${*: -1}
  [ -d "$served/$run/artifacts" ] || { echo "no valid artifacts found to download" >&2; exit 1; }
  mkdir -p "$dir"
  cp -R "$served/$run/artifacts/." "$dir/"
else
  echo "stand-in gh: no answer for $*" >&2
  exit 1
fi
GH
  chmod +x "$case/bin/gh"
}

# served_run <id> <seconds of //:a> [partial]: a passed merge-group run the stand-in lists and
# serves, whose test-arm64 leg 1 executed //:a in the given seconds, with files update does not
# read beside the ones it does. partial: its selection says it started a second leg it holds no
# artifact of.
served_run() {
  local id=$1 seconds=$2 dir=$case/served/$1
  mkdir -p "$dir/artifacts/ci-targets/parts" "$dir/artifacts/bazel-bep-test-arm64-1/ordinary" \
    "$dir/artifacts/bazel-bep-test-arm64-1/go-tests"
  echo "$id" >> "$case/served/listed"
  jq -n --argjson id "$id" '{id: $id, event: "merge_group", head_sha: "'"$head_sha"'", path: ".github/workflows/ci.yaml",
    conclusion: "success"}' > "$dir/run.json"
  local legs='{"test-arm64": {"1": {"labels": ["//:a"]}}, "test-x86_64": {"1": {"labels": []}}, "test-browser": {"1": {"labels": []}}}'
  if [ "${3:-}" = partial ]; then
    legs='{"test-arm64": {"1": {"labels": ["//:a"]}, "2": {"labels": ["//:b"]}}, "test-x86_64": {"1": {"labels": []}}, "test-browser": {"1": {"labels": []}}}'
  fi
  jq -n --arg id "$id" --argjson legs "$legs" '{run_id: $id, run_attempt: "1", complete: true, started: ["test-arm64"], legs: $legs}' \
    > "$dir/artifacts/ci-targets/selection.json"
  echo "//:a" > "$dir/artifacts/ci-targets/parts/test-arm64-1.txt"
  jq -nc --arg seconds "${seconds}s" '{id: {testResult: {label: "//:a", run: 1, shard: 1, attempt: 1}},
    testResult: {status: "PASSED", testAttemptDuration: $seconds, cachedLocally: false, executionInfo: {cachedRemotely: false}}}' \
    > "$dir/artifacts/bazel-bep-test-arm64-1/ordinary/bep.json"
  echo "a log update does not read" > "$dir/artifacts/bazel-bep-test-arm64-1/ordinary/test.log"
  echo "a ledger update does not read" > "$dir/artifacts/bazel-bep-test-arm64-1/go-tests/ledger.json"
}

# served_gone <id>: a run the stand-in lists whose artifacts do not download.
served_gone() {
  mkdir -p "$case/served/$1"
  echo "$1" >> "$case/served/listed"
  jq -n --argjson id "$1" '{id: $id, event: "merge_group", head_sha: "'"$head_sha"'", path: ".github/workflows/ci.yaml",
    conclusion: "success"}' > "$case/served/$1/run.json"
}

# served_refresh <id> <the table its artifact holds, or a file's text>: the latest successful refresh
# the stand-in names, with its test-times artifact; with no second argument, one that does not
# download.
served_refresh() {
  echo "$1" > "$case/served/refreshes"
  if [ "$#" -gt 1 ]; then
    mkdir -p "$case/served/$1/artifacts"
    printf '%s' "$2" > "$case/served/$1/artifacts/test-times.json"
    echo "the report" > "$case/served/$1/artifacts/report.txt"
  fi
}

# step_env: the environment a step's script runs in, beside the stand-in gh.
step_env() {
  env PATH="$case/bin:$PATH" STAND_IN_SERVED="$case/served" GH_TOKEN=t GH_RETRY_SECONDS=0 \
    GITHUB_REPOSITORY=acme/legion GITHUB_SERVER_URL=https://github.com "$@"
}

# measure <measured>: runs the measure step in the case's checkout from the given measured table;
# stdout in $out, stderr in $err, exit status in $status.
measure() {
  status=0
  out=$(cd "$case/checkout" && step_env bash "$refresh" measure "$case/work" "$tool" "$1" 2> "$case/err") || status=$?
  err=$(< "$case/err")
}

# fetch: runs the targets job's fetch in the case's checkout as its select step does; stdout (the
# path chosen) in $out, stderr in $err, exit status in $status.
fetch() {
  status=0
  out=$(cd "$case/checkout" && step_env bash "$latest" "$case/fetched" 2> "$case/err") || status=$?
  err=$(< "$case/err")
}

committed=.github/ci/test-times.json

new_case "a passed run is measured, a gone one and a partial one are each left out by name" 10
served_run 101 100
served_gone 102
served_run 103 50 partial
measure "$committed"
check "exits 0" "$(is "$status" 0)"
check "the report rewrites //:a from run 101 alone" "$(contains "$out" '^test-times: //:a: 10 s -> 100 s (1 runs)$')"
check "and keeps the report, the rewrite and the summary, at work/report.txt" \
  "$(is "$(grep -c '^test-times: ' "$case/work/report.txt")|$(contains "$(< "$case/work/report.txt")" '//:a: 10 s -> 100 s')" '2|true')"
check "the table it keeps holds the new row" \
  "$(is "$(jq -c '.targets["//:a"]' "$case/work/test-times.json")" '{"uncached_seconds":100,"uncached_runs":["101"]}')"
check "the committed table is not written" "$(is "$(git -C "$case/checkout" status --porcelain)" '')"
check "the gone run is left out by name" "$(contains "$out$err" 'run 102 is left out: its record or its artifacts did not download')"
check "the partial run is left out by name, with update's refusal" \
  "$(contains "$out$err" 'run 103 is left out: .*bazel-bep-test-arm64-2.*partial')"
check "of run 101 only what update reads is kept" \
  "$(is "$(cd "$case/work/runs/101" && find . -type f | sort | tr '\n' ' ')" \
    './bazel-bep-test-arm64-1/ordinary/bep.json ./ci-targets/selection.json ./run.json ')"
check "the left-out runs' directories are gone" \
  "$(is "$(find "$case/work/runs" -mindepth 1 -maxdepth 1 -printf '%f ')" '101 ')"
check "the list asks for passed merge groups of ci.yaml, 25 of them" \
  "$(contains "$(< "$case/served/calls")" 'actions/workflows/ci.yaml/runs?event=merge_group&status=success&per_page=25')"

new_case "the table starts from the last refresh's rows: a run within the tolerance of them keeps them" 10
table 100 150 > "$case/measured.json"
served_run 201 110
measure "$case/measured.json"
check "exits 0" "$(is "$status" 0)"
check "//:a keeps the last refresh's 100 s from run 150, not the committed 10 s" \
  "$(is "$(jq -c '.targets["//:a"]' "$case/work/test-times.json")" '{"uncached_seconds":100,"uncached_runs":["150"]}')"
check "and the report rewrites no row" "$(contains "$out" '^test-times: 0 rows rewritten and 0 added from 1 runs')"

new_case "an empty list fails by name: there is nothing to measure" 10
measure "$committed"
check "exits 1" "$(is "$status" 1)"
check "names the empty list as UNKNOWN" "$(contains "$out$err" 'UNKNOWN: GitHub listed no passed merge-group run of ci.yaml')"
check "writes no table" "$(is "$([ -e "$case/work/test-times.json" ] && echo written || echo none)" none)"

new_case "no run left to measure fails by name" 10
served_gone 301
measure "$committed"
check "exits 1" "$(is "$status" 1)"
check "says none of the listed runs could be measured" "$(contains "$out$err" 'none of the 1 listed runs could be measured')"

new_case "the fetch chooses the newest refresh's table and names it" 10
served_refresh 501 "$(table 100 150)"
fetch
check "exits 0" "$(is "$status" 0)"
check "prints the downloaded table's path, alone, on stdout" "$(is "$out" "$case/fetched/test-times.json")"
check "which holds the refresh's row" "$(is "$(jq -c '.targets["//:a"].uncached_seconds' "$case/fetched/test-times.json")" 100)"
check "and says whose table it is" \
  "$(contains "$err" '^test times: the table of test-times-refresh.yaml run 501 [(]https://github.com/acme/legion/actions/runs/501[)]$')"
check "it asks for the latest successful refresh on main" \
  "$(contains "$(< "$case/served/calls")" 'actions/workflows/test-times-refresh.yaml/runs?branch=main&status=success&per_page=1')"

new_case "the fetch falls back to the committed table where no refresh has passed" 10
fetch
check "exits 0" "$(is "$status" 0)"
check "prints the committed table's path, alone" "$(is "$out" "$committed")"
check "and says why in a notice" \
  "$(contains "$err" "^::notice::test times: the committed $committed, since test-times-refresh.yaml has no successful run on main$")"

new_case "the fetch falls back where the run list cannot be read" 10
touch "$case/served/refreshes-fail"
fetch
check "exits 0" "$(is "$status" 0)"
check "prints the committed table's path, alone" "$(is "$out" "$committed")"
check "and says why" "$(contains "$err" "since the list of test-times-refresh.yaml's runs could not be read$")"

new_case "the fetch falls back where the refresh's artifact does not download" 10
served_refresh 502
fetch
check "exits 0" "$(is "$status" 0)"
check "prints the committed table's path, alone" "$(is "$out" "$committed")"
check "and says why" "$(contains "$err" 'since the test-times artifact of test-times-refresh.yaml run 502 did not download$')"

new_case "the fetch falls back where the artifact holds no table" 10
served_refresh 503 '{"targets": {}}'
fetch
check "exits 0" "$(is "$status" 0)"
check "prints the committed table's path, alone" "$(is "$out" "$committed")"
check "and says why" "$(contains "$err" 'since the test-times artifact of test-times-refresh.yaml run 503 holds no table$')"

summary "test-times-refresh.sh and test-times-latest.sh"
