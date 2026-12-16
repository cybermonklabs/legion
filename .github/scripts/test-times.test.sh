#!/usr/bin/env bash
# Harness for .github/scripts/test-times.sh, over a stand-in gh on PATH.
#
# leg: the seconds each test of the verdict ran itself where it passed, to 0.1 s; a cached, failed
# or incomplete test gives no row; no verdict, or one that is no JSON, gives no rows.
# fetch: the newest completed merge group or scheduled run of this repository whose
# selection.json names as many legs as kept their test times gives its summary, the rows its
# selection read (test-times-read.json) overlaid by the legs', and its run id; a run with no test
# times, a missing leg, no test-times-read.json (a run from before it) or a summary that is no
# table is passed over, and where none serves it writes nothing, names why in a notice and exits
# 0.
#
# Run from anywhere: bash .github/scripts/test-times.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
bin="$work/bin"
mkdir -p "$bin"

# The stand-in gh answers from $FIX: runs-<event>.json (the runs of ci.yaml of each event) and
# artifacts/<run>/<artifact>/ (each run's ci-targets and test-times-* artifacts). A file fail-list
# makes the run list fail. It logs each call to $FIX/calls.
cat > "$bin/gh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$FIX/calls"
case "$1:$2" in
  api:repos/owner/repo/actions/workflows/ci.yaml/runs*)
    [ ! -e "$FIX/fail-list" ] || { echo "stand-in gh: list failed" >&2; exit 1; }
    event=${2#*event=}
    jq -r "${4:?}" "$FIX/runs-${event%%&*}.json"
    ;;
  run:download)
    # gh run download <run> -R <repo> -n ci-targets -p <pattern> -D <dir>: each matching artifact
    # in its own directory, or an error where none matches.
    run=$3 dir=${11}
    [ -d "$FIX/artifacts/$run" ] || { echo "no valid artifacts found to download" >&2; exit 1; }
    cp -r "$FIX/artifacts/$run/." "$dir/"
    ;;
  *) echo "stand-in gh: unexpected $*" >&2; exit 2 ;;
esac
SH
chmod +x "$bin/gh"

times() {
  status=0
  out=$(PATH="$bin:$PATH" FIX="$FIX" GITHUB_REPOSITORY=owner/repo GH_TOKEN=stub bash "$script_dir/test-times.sh" "$@" 2>&1) ||
    status=$?
}

# keep <run> <artifact> <json>: run <run>'s artifact <artifact> holds test-times.json <json>.
keep() {
  mkdir -p "$FIX/artifacts/$1/$2"
  printf '%s\n' "$3" > "$FIX/artifacts/$1/$2/test-times.json"
}

# selected <run> <read> <leg>...: run <run>'s ci-targets holds test-times-read.json <read> and a
# selection.json naming each <leg> (<job>-<number>, as targets writes it).
selected() {
  local run=$1 read=$2
  shift 2
  mkdir -p "$FIX/artifacts/$run/ci-targets"
  printf '%s\n' "$@" | jq -R . | jq -s '{legs: (reduce .[] as $leg ({};
    ($leg | capture("^(?<job>.*)-(?<n>[0-9]+)$")) as $m | .[$m.job] += {($m.n): {}}))}' \
    > "$FIX/artifacts/$run/ci-targets/selection.json"
  printf '%s\n' "$read" > "$FIX/artifacts/$run/ci-targets/test-times-read.json"
}

# fixture <name>: merge group runs 300 (complete, an arm64 and a browser leg) and 200 (complete),
# and scheduled runs 350 (one of its two legs kept none) and 100. GitHub starts a merge_group run
# of its own queue alone and a scheduled run of the default branch alone, so neither is a fork's.
fixture() {
  FIX="$work/fix.$1"
  rm -rf "$FIX"
  mkdir -p "$FIX/artifacts"
  printf '{"workflow_runs": [{"id": 300}, {"id": 200}]}\n' > "$FIX/runs-merge_group.json"
  printf '{"workflow_runs": [{"id": 350}, {"id": 100}]}\n' > "$FIX/runs-schedule.json"
  selected 350 '{"targets": {}}' test-arm64-1 test-arm64-2
  keep 350 test-times-test-arm64-1 '{"targets": {"//new:test": {"uncached_seconds": 9}}}'
  selected 300 '{"targets": {"//old:test": {"uncached_seconds": 40}, "//kept:test": {"uncached_seconds": 7}}}' \
    test-arm64-1 test-browser-1
  keep 300 test-times-test-arm64-1 '{"targets": {"//old:test": {"uncached_seconds": 30}}}'
  keep 300 test-times-test-browser-1 '{"targets": {"//web:test": {"uncached_seconds": 300}}}'
  selected 200 '{"targets": {}}' test-arm64-1
  keep 200 test-times-test-arm64-1 '{"targets": {"//older:test": {"uncached_seconds": 5}}}'
  : > "$FIX/calls"
}

echo "case: leg keeps the seconds each passed test ran itself"
FIX="$work/fix.leg"
mkdir -p "$FIX"
cat > "$FIX/verdict.json" <<'JSON'
{"outcome": "FAIL", "complete": true, "targets": [
  {"label": "//a:ran", "outcome": "PASS", "executed_seconds": 12.345},
  {"label": "//a:cached", "outcome": "PASS", "executed_seconds": 0},
  {"label": "//a:failed", "outcome": "FAIL", "executed_seconds": 3600},
  {"label": "//a:cut", "outcome": "INCOMPLETE", "executed_seconds": 40}]}
JSON
times leg "$FIX/verdict.json" "$FIX/out"
check "exits 0" "$(is "$status" 0)"
check "keeps //a:ran at 12.3 s alone" "$(is "$(jq -c . "$FIX/out/test-times.json")" '{"targets":{"//a:ran":{"uncached_seconds":12.3}}}')"
times leg "$FIX/none.json" "$FIX/empty"
check "no verdict keeps no rows" "$(is "$(jq -c . "$FIX/empty/test-times.json")" '{"targets":{}}')"
check "and warns, since a leg that kept none lost its measurements" \
  "$(contains "$out" "::warning::test times: there is no verdict at $FIX/none.json, so this leg keeps none of the times its tests ran")"
times leg "$FIX/none.json" "$FIX/empty-part" --empty-part
check "a validated empty part keeps no rows and owes no warning" \
  "$(is "$(jq -c . "$FIX/empty-part/test-times.json"):$out" '{"targets":{}}:')"
printf '{"outcome": "FAIL", "targ' > "$FIX/cut.json"
times leg "$FIX/cut.json" "$FIX/cut"
check "a verdict that is no JSON exits 0" "$(is "$status" 0)"
check "and keeps no rows" "$(is "$(jq -c . "$FIX/cut/test-times.json")" '{"targets":{}}')"
check "and warns" "$(contains "$out" "the verdict at $FIX/cut.json is no judgment this reads")"

echo "case: fetch reads the newest complete run of this repository's main, by its id"
fixture fetch
times fetch "$work/got"
check "exits 0" "$(is "$status" 0)"
check "reads merge group run 300, not scheduled run 350, which lacks a leg" \
  "$(is "$(cat "$work/got/run")" 300)"
check "overlays the previous rows with the legs'" \
  "$(is "$(jq -c '.targets' "$work/got/test-times.json")" \
    '{"//old:test":{"uncached_seconds":30},"//kept:test":{"uncached_seconds":7},"//web:test":{"uncached_seconds":300}}')"
check "names the newer run it passed over" \
  "$(contains "$out" "::notice::test times: newer runs passed over: run 350 kept no test times for its leg(s) test-arm64-2")"

echo "case: fetch passes over a run with a summary that is no table"
fixture not-table
keep 300 test-times-test-browser-1 '{"rows": {"//web:test": {"uncached_seconds": 300}}}'
rm -rf "$work/got"
times fetch "$work/got"
check "reads run 200" "$(is "$(cat "$work/got/run")" 200)"
check "keeps its rows alone" "$(is "$(jq -c '.targets' "$work/got/test-times.json")" '{"//older:test":{"uncached_seconds":5}}')"

echo "case: fetch passes over a run whose selection kept no test-times-read.json"
fixture before
rm "$FIX/artifacts/300/ci-targets/test-times-read.json"
rm -rf "$work/got"
times fetch "$work/got"
check "reads run 200" "$(is "$(cat "$work/got/run")" 200)"
rm -rf "$FIX/artifacts/200" "$FIX/artifacts/100" "$work/got"
times fetch "$work/got"
check "and, with no other run to read, names why" "$(contains "$out" "run 300 kept no selection with the times it read")"

echo "case: a run's own selection carries rows forward"
fixture carry
selected 300 '{"targets": {"//old:test": {"uncached_seconds": 40}, "//kept:test": {"uncached_seconds": 7}, "//web:test": {"uncached_seconds": 1}}}' \
  test-arm64-1 test-browser-1
rm -rf "$work/got"
times fetch "$work/got"
check "a leg's measurement replaces the row it read, and the rows no leg measured stay" \
  "$(is "$(jq -c '.targets | to_entries | map("\(.key)=\(.value.uncached_seconds)") | join(" ")' "$work/got/test-times.json")" \
    '"//old:test=30 //kept:test=7 //web:test=300"')"

for why in "list:the runs of ci.yaml could not be listed" \
  "none:no completed merge group or scheduled run of main kept every leg's test times"; do
  name=${why%%:*}
  echo "case: fetch with $name writes nothing and fails nothing"
  fixture "$name"
  case $name in
    list) touch "$FIX/fail-list" ;;
    none) rm -rf "$FIX/artifacts/300" "$FIX/artifacts/200" "$FIX/artifacts/100" ;;
  esac
  rm -rf "$work/got"
  times fetch "$work/got"
  check "exits 0" "$(is "$status" 0)"
  check "writes no table and no run" "$(is "$(find "$work/got" -type f | wc -l)" 0)"
  check "names why in a notice" "$(contains "$out" "::notice::test times: ${why#*:}")"
done
check "names the run that lacked a leg" "$(contains "$out" "run 350 kept no test times for its leg(s) test-arm64-2")"

summary "test-times.sh"
