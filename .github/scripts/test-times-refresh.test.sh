#!/usr/bin/env bash
# Tests for .github/scripts/test-times-refresh.sh's measure step, over a stand-in gh that serves a
# list of passed merge-group runs, their records and their artifacts, and the real test-times
# writer (TEST_TIMES_REFRESH_TEST_TOOL, the built //tools/bazelci/cmd/test-times): a run is read
# and its artifacts kept only as update reads them, a run whose artifacts do not download and a
# run whose evidence update refuses are each left out by name, and changed= says whether the
# table moved.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
refresh="$script_dir/test-times-refresh.sh"
tool=${TEST_TIMES_REFRESH_TEST_TOOL:?the built //tools/bazelci/cmd/test-times}
case $tool in /*) ;; *) tool=$PWD/$tool ;; esac
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
# One removal, of this harness's own root by its exact path.
trap 'rm -rf "$work"' EXIT

head_sha=0123456789abcdef0123456789abcdef01234567

# new_case <what it tests> <row seconds of //:a>: a fresh case, $case, with a checkout holding a
# table whose one row is //:a at the given seconds, a served directory and a stand-in gh.
new_case() {
  echo "case: $1"
  case=$(mktemp -d "$work/case.XXXXXX")
  mkdir -p "$case/checkout/.github/ci" "$case/served" "$case/bin"
  # The writer's own format, so that a table nothing changed is written back byte for byte.
  printf '{\n  "head": "%s",\n  "runs": {\n    "pack": ["1"],\n    "ordinary": [],\n    "pair": []\n  },\n  "targets": {\n    "//:a": {\n      "uncached_seconds": %s,\n      "uncached_runs": ["1"]\n    }\n  },\n  "limits": {}\n}\n' \
    "$head_sha" "$2" > "$case/checkout/.github/ci/test-times.json"
  git -C "$case/checkout" init --quiet
  git -C "$case/checkout" add .
  git -C "$case/checkout" -c user.name=t -c user.email=t@example.com commit --quiet -m table
  : > "$case/served/listed"
  cat > "$case/bin/gh" <<'GH'
#!/usr/bin/env bash
# The stand-in gh: the served directory's list, records and artifacts, and every call logged.
set -euo pipefail
served=${STAND_IN_SERVED:?}
echo "$*" >> "$served/calls"
if [ "$1" = api ]; then
  case $2 in
    */actions/workflows/ci.yaml/runs\?*) cat "$served/listed" ;;
    */actions/runs/*) cat "$served/${2##*/}/run.json" ;;
    *) echo "stand-in gh: no answer for $2" >&2; exit 1 ;;
  esac
elif [ "$1 $2" = "run download" ]; then
  run=$3
  dir=${*: -1}
  [ -d "$served/$run/artifacts" ] || { echo "no valid artifacts found to download" >&2; exit 1; }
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

# measure: runs the measure step in the case's checkout; stdout in $out, stderr in $err, exit
# status in $status, and the step's output file at $case/output.
measure() {
  status=0
  : > "$case/output"
  out=$(cd "$case/checkout" && PATH="$case/bin:$PATH" STAND_IN_SERVED="$case/served" GH_TOKEN=t GH_RETRY_SECONDS=0 \
    GITHUB_REPOSITORY=acme/legion GITHUB_OUTPUT="$case/output" bash "$refresh" measure "$case/work" "$tool" \
    2> "$case/err") || status=$?
  err=$(< "$case/err")
}

new_case "a passed run is measured, a gone one and a partial one are each left out by name" 10
served_run 101 100
served_gone 102
served_run 103 50 partial
measure
check "exits 0" "$(is "$status" 0)"
check "the table moved: changed=true" "$(is "$(< "$case/output")" changed=true)"
check "the report rewrites //:a from run 101 alone" "$(contains "$out" '^test-times: //:a: 10 s -> 100 s (1 runs)$')"
check "and keeps the report, the rewrite and the summary, at work/report.txt" \
  "$(is "$(grep -c '^test-times: ' "$case/work/report.txt")|$(contains "$(< "$case/work/report.txt")" '//:a: 10 s -> 100 s')" '2|true')"
check "the table holds the new row" \
  "$(is "$(jq -c '.targets["//:a"]' "$case/checkout/.github/ci/test-times.json")" '{"uncached_seconds":100,"uncached_runs":["101"]}')"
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

new_case "a run within the tolerance leaves the table as it was: changed=false" 100
served_run 201 110
measure
check "exits 0" "$(is "$status" 0)"
check "changed=false" "$(is "$(< "$case/output")" changed=false)"
check "the checkout's table is unchanged" "$(is "$(git -C "$case/checkout" status --porcelain)" '')"

new_case "an empty list fails by name: there is nothing to measure" 10
measure
check "exits 1" "$(is "$status" 1)"
check "names the empty list as UNKNOWN" "$(contains "$out$err" 'UNKNOWN: GitHub listed no passed merge-group run of ci.yaml')"
check "writes no changed=" "$(is "$(< "$case/output")" '')"

new_case "no run left to measure fails by name" 10
served_gone 301
measure
check "exits 1" "$(is "$status" 1)"
check "says none of the listed runs could be measured" "$(contains "$out$err" 'none of the 1 listed runs could be measured')"

summary "test-times-refresh.sh measure"
