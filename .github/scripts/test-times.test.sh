#!/usr/bin/env bash
# Harness for .github/scripts/test-times.sh, over a stand-in gh on PATH and a stand-in writer.
#
# fetch: the newest successful push or dispatch run of test-times.yaml on main, of this repository,
# gives its table and its run id; with no such run, a list or a download that fails, or a file that
# is no table, it writes nothing, prints a notice naming why, and exits 0.
# write: with no earlier table, the newest 5 group runs (merge groups, the train's force-march/
# dispatches and main's schedule; no other dispatch, no other branch's schedule, no fork's run);
# with one, only the group runs newer than every run it read; the newest scheduled run read bounds
# the pair limits; with none new the table is kept as it was and the writer does not run; a table
# that exists but cannot be fetched fails the write, as does a run that kept no bep.json.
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

# The stand-in gh answers from $FIX: times-runs.json (the runs of test-times.yaml), artifact/
# (the test-times artifact, or no directory where the download fails), ci-<event>.json (the runs
# of ci.yaml of each event), run-<id>.json, artifacts-<id>.json, zips/<artifact id>.zip and
# seed.json (main's committed table at the seed commit). A file named fail-<what> makes that call
# fail. It logs each call to $FIX/calls.
cat > "$bin/gh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$FIX/calls"
filter=.
args=()
while [ $# -gt 0 ]; do
  case $1 in
    --jq) filter=$2; shift 2 ;;
    --paginate) shift ;;
    -H) shift 2 ;;
    *) args+=("$1"); shift ;;
  esac
done
answer() {
  [ ! -e "$FIX/fail-$1" ] || { echo "stand-in gh: $1 failed" >&2; exit 1; }
  jq -r "$filter" "$2"
}
case "${args[0]}:${args[1]}" in
  api:repos/owner/repo/actions/workflows/test-times.yaml/runs*) answer list "$FIX/times-runs.json" ;;
  run:download)
    [ -d "$FIX/artifact" ] || { echo "stand-in gh: no artifact matches" >&2; exit 1; }
    cp "$FIX/artifact/test-times.json" "${args[8]}/"
    ;;
  api:repos/owner/repo/actions/workflows/ci.yaml/runs*)
    event=${args[1]#*event=}
    list="$FIX/ci-${event%%&*}.json"
    # GitHub's own branch= and per_page= filters, which the list's jq filter leaves to the API.
    if [[ ${args[1]} == *branch=main* ]]; then
      jq '.workflow_runs |= map(select(.head_branch == "main"))' "$list" > "$list.main"
      list="$list.main"
    fi
    if [[ ${args[1]} == *per_page=1 ]]; then
      jq '.workflow_runs |= .[:1]' "$list" > "$list.first"
      list="$list.first"
    fi
    answer list "$list"
    ;;
  api:repos/owner/repo/actions/runs/*/artifacts*)
    id=${args[1]#repos/owner/repo/actions/runs/}
    answer artifacts "$FIX/artifacts-${id%%/*}.json"
    ;;
  api:repos/owner/repo/actions/runs/*/jobs*) echo '{"jobs":[]}' ;;
  api:repos/owner/repo/actions/runs/*) cat "$FIX/run-${args[1]##*/}.json" ;;
  api:repos/owner/repo/actions/artifacts/*/zip)
    id=${args[1]#repos/owner/repo/actions/artifacts/}
    cat "$FIX/zips/${id%%/*}.zip"
    ;;
  api:repos/owner/repo/contents/.github/ci/test-times.json\?ref=8a83649a4a96cfc62b37c0ec9ba92ed31b9b771a)
    answer seed "$FIX/seed.json"
    ;;
  *) echo "stand-in gh: unexpected $*" >&2; exit 2 ;;
esac
SH
# The stand-in writer logs its arguments and adds a row to the table at --out, as the writer
# would.
cat > "$bin/writer" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$FIX/writer"
out=${*: -1}
[ -f "$out" ] || echo '{"runs": {"group": []}, "targets": {}, "limits": {}}' > "$out"
jq '.targets["//new:test"] = {"uncached_seconds": 1}' "$out" > "$out.new" && mv "$out.new" "$out"
SH
chmod +x "$bin/gh" "$bin/writer"

# fixture: a fresh $FIX with one table run (2001) holding a table that read group runs up to 105,
# and the group-route candidates of ci.yaml: train dispatches 104-107, a named dispatch 108 on
# another branch, a fork's train dispatch 109, a merge group 103, main's schedule 102 and a
# branch's schedule 110. Every candidate kept one leg artifact with ordinary/bep.json.
fixture() {
  FIX="$work/fix.$1"
  rm -rf "$FIX"
  mkdir -p "$FIX/artifact" "$FIX/zips"
  local own='"head_repository": {"full_name": "owner/repo"}'
  cat > "$FIX/times-runs.json" <<JSON
{"workflow_runs": [
  {"id": 2003, "event": "pull_request", "head_repository": {"full_name": "fork/repo"}},
  {"id": 2002, "event": "push", "head_repository": {"full_name": "fork/repo"}},
  {"id": 2001, "event": "push", $own}
]}
JSON
  echo '{"runs": {"group": ["104", "105"]}, "targets": {"//old:test": {"uncached_seconds": 9}}, "limits": {}}' \
    > "$FIX/artifact/test-times.json"
  # main's committed table in its own form, with the fields the artifact does not hold.
  echo '{"head": "61b3", "runs": {"pack": ["90", "91"]}, "supplemental_heads": {"91": "9442"},
    "targets": {"//seed:test": {"uncached_seconds": 700, "uncached_runs": ["90", "91"]}},
    "limits": {"test-arm64": {"ordinary_minutes": null, "pair_minutes": 180, "setup_minutes": null}}}' > "$FIX/seed.json"
  run() { printf '{"id": %s, "event": "%s", "head_branch": "%s", %s}' "$1" "$2" "$3" "${4:-$own}"; }
  printf '{"workflow_runs": [%s, %s, %s, %s, %s, %s]}\n' \
    "$(run 109 workflow_dispatch force-march/gM9 '"head_repository": {"full_name": "fork/repo"}')" \
    "$(run 108 workflow_dispatch legion/named)" "$(run 107 workflow_dispatch force-march/gM7)" \
    "$(run 106 workflow_dispatch force-march/gM6)" "$(run 105 workflow_dispatch force-march/gM5)" \
    "$(run 104 workflow_dispatch force-march/gM4)" > "$FIX/ci-workflow_dispatch.json"
  printf '{"workflow_runs": [%s]}\n' "$(run 103 merge_group gh-readonly-queue/main/pr-1)" > "$FIX/ci-merge_group.json"
  printf '{"workflow_runs": [%s, %s]}\n' "$(run 110 schedule other)" "$(run 102 schedule main)" > "$FIX/ci-schedule.json"
  local id
  for id in 102 103 104 105 106 107 108 109 110; do
    echo "{\"id\": $id}" > "$FIX/run-$id.json"
    echo "{\"artifacts\": [{\"id\": 9$id, \"name\": \"bazel-bep-test-arm64-1\", \"expired\": false}," \
      "{\"id\": 8$id, \"name\": \"ci-targets\", \"expired\": false}]}" > "$FIX/artifacts-$id.json"
    python3 - "$FIX/zips/9$id.zip" <<'PY'
import sys, zipfile
with zipfile.ZipFile(sys.argv[1], "w") as z:
    z.writestr("ordinary/bep.json", "{}\n")
    z.writestr("ordinary/test.log", "a test's log, which the write leaves out\n")
PY
  done
  : > "$FIX/calls"
}

times() {
  status=0
  out=$(PATH="$bin:$PATH" FIX="$FIX" GITHUB_REPOSITORY=owner/repo GH_TOKEN=stub TEST_TIMES="$bin/writer" \
    bash "$script_dir/test-times.sh" "$@" 2>&1) || status=$?
}

echo "case: fetch writes the newest table of this repository's push run, and its run"
fixture fetch
times fetch "$work/got"
check "exits 0" "$(is "$status" 0)"
check "writes the table" "$(is "$(jq -c '.targets' "$work/got/test-times.json")" '{"//old:test":{"uncached_seconds":9}}')"
check "writes run 2001, not the fork's or the pull request's" "$(is "$(cat "$work/got/run")" 2001)"
check "prints no notice" "$(is "$out" "")"

for why in "no-run:test-times.yaml has no successful run on main" \
  "list:the runs of test-times.yaml could not be listed" \
  "download:the test-times artifact of run 2001 could not be downloaded" \
  "no-table:the test-times artifact of run 2001 holds no table" \
  "not-json:the test-times artifact of run 2001 holds no table"; do
  name=${why%%:*}
  echo "case: fetch with $name writes nothing and fails nothing"
  fixture "$name"
  case $name in
    no-run) echo '{"workflow_runs": []}' > "$FIX/times-runs.json" ;;
    list) touch "$FIX/fail-list" ;;
    download) rm -rf "$FIX/artifact" ;;
    no-table) echo '{"limits": {}}' > "$FIX/artifact/test-times.json" ;;
    not-json) echo '{"targets": ' > "$FIX/artifact/test-times.json" ;;
  esac
  rm -rf "$work/got"
  times fetch "$work/got"
  check "exits 0" "$(is "$status" 0)"
  check "writes no table and no run" "$(is "$(find "$work/got" -type f | wc -l)" 0)"
  check "names why in a notice" "$(contains "$out" "::notice::test times: ${why#*:}; each selected test runs at its estimate")"
done

echo "case: write merges only the group runs newer than the table read"
fixture newer
times write "$work/write"
check "exits 0" "$(is "$status" 0)"
check "runs the writer once over train runs 106 and 107 alone, with main's newest schedule for the pair limits" \
  "$(is "$(cat "$FIX/writer")" "table --artifacts $(sed -n 's/.*--artifacts \([^ ]*\) .*/\1/p' "$FIX/writer") --group-runs 106,107 --pair-runs 102 --out $work/write/test-times.json")"
check "keeps the earlier rows and adds the writer's" \
  "$(is "$(jq -c '.targets | keys' "$work/write/test-times.json")" '["//new:test","//old:test"]')"
check "downloads no artifact but the legs' bazel-bep-*" "$(is "$(grep -c 'artifacts/8' "$FIX/calls" || true)" 0)"
runs=$(sed -n 's/.*--artifacts \([^ ]*\) .*/\1/p' "$FIX/writer")
check "unzips each leg's ordinary/bep.json and leaves its logs" \
  "$(is "$(cd "$runs" && find . -type f -path '*bazel-bep*' | sort | tr '\n' ' ')" \
    './106/bazel-bep-test-arm64-1/ordinary/bep.json ./107/bazel-bep-test-arm64-1/ordinary/bep.json ')"
check "reads the pair run's jobs and no artifact of it" \
  "$(is "$(cd "$runs" && find 102 -type f | sort | tr '\n' ' ')" '102/jobs.json 102/run.json ')"

echo "case: write with no earlier table starts from main's committed table and reads the newest 5 group runs"
fixture first
echo '{"workflow_runs": []}' > "$FIX/times-runs.json"
times write "$work/first"
check "exits 0" "$(is "$status" 0)"
check "reads main's table at the seed commit" "$(contains "$(cat "$FIX/calls")" "contents/.github/ci/test-times.json?ref=8a83649a")"
check "reads 103-107 and schedule 102 is too old; no named dispatch, fork or branch schedule" \
  "$(contains "$(cat "$FIX/writer")" "--group-runs 103,104,105,106,107 --pair-runs 102 --out")"
check "keeps main's row, as one sample of its last run, beside the writer's" \
  "$(is "$(jq -c '.targets' "$work/first/test-times.json")" \
    '{"//seed:test":{"uncached_seconds":700,"uncached_runs":["90","91"],"samples":[{"run":"91","seconds":700}]},"//new:test":{"uncached_seconds":1}}')"
check "keeps main's pair limit with no run of its own, and none of main's other fields" \
  "$(is "$(jq -c '[.limits, (keys | sort)]' "$work/first/test-times.json")" \
    '[{"test-arm64":{"ordinary_minutes":null,"pair_minutes":180,"setup_minutes":null,"ordinary_runs":[],"pair_runs":[]}},["limits","runs","targets"]]')"
fixture first-unseeded
echo '{"workflow_runs": []}' > "$FIX/times-runs.json"
touch "$FIX/fail-seed"
times write "$work/first-unseeded"
check "fails where main's table cannot be read" "$(is "$([ "$status" -ne 0 ] && echo failed)" failed)"
check "and runs no writer" "$(is "$([ -e "$FIX/writer" ] && echo ran || echo none)" none)"
fixture first-schedule
echo '{"workflow_runs": []}' > "$FIX/times-runs.json"
printf '{"workflow_runs": [{"id": 111, "event": "schedule", "head_branch": "main", "head_repository": {"full_name": "owner/repo"}}]}\n' \
  > "$FIX/ci-schedule.json"
cp "$FIX/run-102.json" "$FIX/run-111.json"
cp "$FIX/artifacts-102.json" "$FIX/artifacts-111.json"
times write "$work/first-schedule"
check "a newer schedule is a group run and the pair run" \
  "$(contains "$(cat "$FIX/writer")" "--group-runs 104,105,106,107,111 --pair-runs 111 --out")"
check "reads the scheduled run's jobs once" "$(is "$(grep -c 'runs/111/jobs' "$FIX/calls")" 1)"

echo "case: a dispatch's pair-runs bound the pair limits beside main's newest schedule"
fixture dispatch-pairs
echo '{"id": 201}' > "$FIX/run-201.json"
status=0
out=$(PATH="$bin:$PATH" FIX="$FIX" GITHUB_REPOSITORY=owner/repo GH_TOKEN=stub TEST_TIMES="$bin/writer" PAIR_RUNS=201 \
  bash "$script_dir/test-times.sh" write "$work/dispatch-pairs" 2>&1) || status=$?
check "exits 0" "$(is "$status" 0)"
check "passes run 201 and schedule 102" "$(contains "$(cat "$FIX/writer")" "--group-runs 106,107 --pair-runs 201,102 --out")"

echo "case: write with no newer group or pair run keeps the table as it was"
fixture none-new
printf '{"workflow_runs": [%s]}\n' '{"id": 105, "event": "workflow_dispatch", "head_branch": "force-march/gM5", "head_repository": {"full_name": "owner/repo"}}' \
  > "$FIX/ci-workflow_dispatch.json"
echo '{"workflow_runs": []}' > "$FIX/ci-merge_group.json"
jq '.limits = {"test-arm64": {"pair_runs": ["102"]}}' "$FIX/artifact/test-times.json" > "$FIX/table" &&
  mv "$FIX/table" "$FIX/artifact/test-times.json"
times write "$work/none-new"
check "exits 0" "$(is "$status" 0)"
check "runs no writer: schedule 102 already bounds the pair limits" "$(is "$([ -e "$FIX/writer" ] && echo ran || echo none)" none)"
check "keeps the earlier table" "$(is "$(cmp -s "$FIX/artifact/test-times.json" "$work/none-new/test-times.json" && echo same)" same)"

echo "case: write fails, rather than starting over, where the earlier table cannot be fetched"
fixture unread
rm -rf "$FIX/artifact"
times write "$work/unread"
check "exits non-zero" "$(is "$([ "$status" -ne 0 ] && echo failed)" failed)"
check "runs no writer" "$(is "$([ -e "$FIX/writer" ] && echo ran || echo none)" none)"
check "names why" "$(contains "$out" "the test-times artifact of run 2001 could not be downloaded")"

echo "case: write fails where a run kept no bep.json"
fixture no-bep
python3 - "$FIX/zips/9107.zip" <<'PY'
import sys, zipfile
with zipfile.ZipFile(sys.argv[1], "w") as z:
    z.writestr("ordinary/test.log", "no build events\n")
PY
times write "$work/no-bep"
check "exits non-zero" "$(is "$([ "$status" -ne 0 ] && echo failed)" failed)"
check "names the run" "$(contains "$out" "run 107 kept no leg's bep.json in its 1 bazel-bep-\* artifacts")"
check "runs no writer" "$(is "$([ -e "$FIX/writer" ] && echo ran || echo none)" none)"

summary "test-times.sh"
