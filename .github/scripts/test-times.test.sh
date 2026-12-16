#!/usr/bin/env bash
# Harness for .github/scripts/test-times.sh, over a stand-in gh on PATH and a stand-in writer.
#
# fetch: the newest successful push or dispatch run of test-times.yaml of this repository whose
# commit is on main and whose artifact has not expired gives its table and its run id (a run at a
# tag named main, or with an expired artifact, is passed over); where there is none, or it cannot
# be listed, downloaded or read, main's last committed table at the seed commit is written in its
# place, as run seed-<commit>, with a notice naming why; where that cannot be read either, nothing is
# written; it always exits 0.
# write: the group runs the table has not read, whatever order they ended in (merge groups, the
# train's force-march/ dispatches by its accounts and main's schedule; no other dispatch, no other
# account's, no other branch's schedule, no fork's run), the newest 5; with no earlier table, main's
# committed table starts the first; leg artifacts in either layout (ordinary/ and fresh/, or
# bep.json at the root before #9174); a run that kept no bep.json is passed as unmeasured, not a
# failure; the newest completed scheduled run of main and a dispatch's pair-runs of main bound the
# pair limits, each once, and a pair run not of main fails the write; with nothing new the table is
# kept and the writer does not run; a table that exists but cannot be fetched fails the write.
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
seed=seed1

# The stand-in gh answers from $FIX: times-runs.json (the runs of test-times.yaml), artifact/ (the
# test-times artifact, or no directory where the download fails), ci-<event>.json (the runs of
# ci.yaml of each event), run-<id>.json, artifacts-<id>.json, zips/<artifact id>.zip, commits.json
# (the last commit on main that touched the committed table) and tables/<commit>.json (that table
# at each commit that holds it). A commit is on main unless a file off-main-<sha> exists. A file
# fail-<what> makes that call fail, and fail-<what>-404 makes it fail as GitHub does for a path it
# does not know. It logs each call to $FIX/calls.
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
  [ ! -e "$FIX/fail-$1-404" ] || { echo "gh: Not Found (HTTP 404)" >&2; exit 1; }
  [ ! -e "$FIX/fail-$1" ] || { echo "stand-in gh: $1 failed" >&2; exit 1; }
  jq -r "$filter" "$2"
}
case "${args[0]}:${args[1]}" in
  api:repos/owner/repo/actions/workflows/test-times.yaml/runs*)
    # Page 1 is times-runs.json, page <n> times-runs-<n>.json, and a page past them is empty.
    page=${args[1]##*page=}
    list="$FIX/times-runs.json"
    [ "$page" = 1 ] || list="$FIX/times-runs-$page.json"
    [ -f "$list" ] || { echo '{"workflow_runs": []}' > "$FIX/empty.json"; list="$FIX/empty.json"; }
    answer list "$list"
    ;;
  run:download)
    [ -d "$FIX/artifact" ] || { echo "stand-in gh: no artifact matches" >&2; exit 1; }
    cp "$FIX/artifact/test-times.json" "${args[8]}/"
    ;;
  api:repos/owner/repo/compare/*)
    sha=${args[1]#repos/owner/repo/compare/}
    sha=${sha%%...*}
    status=ahead
    [ ! -e "$FIX/off-main-$sha" ] || status=diverged
    echo "{\"status\": \"$status\"}" > "$FIX/compare.json"
    answer compare "$FIX/compare.json"
    ;;
  api:repos/owner/repo/actions/workflows/ci.yaml/runs*)
    event=${args[1]#*event=}
    list="$FIX/ci-${event%%&*}.json"
    # GitHub's own status=, branch= and per_page= filters, which the list's jq filter leaves to the
    # API (status=completed holds every run of the fixture, all of which ended).
    if [[ ${args[1]} == *status=success* ]]; then
      jq '.workflow_runs |= map(select(.conclusion == "success"))' "$list" > "$list.success"
      list="$list.success"
    fi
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
  api:repos/owner/repo/actions/runs/*) answer "run-${args[1]##*/}" "$FIX/run-${args[1]##*/}.json" ;;
  api:repos/owner/repo/actions/artifacts/*/zip)
    id=${args[1]#repos/owner/repo/actions/artifacts/}
    cat "$FIX/zips/${id%%/*}.zip"
    ;;
  "api:repos/owner/repo/commits?path=.github/ci/test-times.json&sha=main&per_page=1") answer commits "$FIX/commits.json" ;;
  "api:repos/owner/repo/contents/.github/ci/test-times.json?ref="*)
    ref=${args[1]##*ref=}
    [ -f "$FIX/tables/$ref.json" ] || { [ -e "$FIX/fail-seed" ] || echo "gh: Not Found (HTTP 404)" >&2; exit 1; }
    answer seed "$FIX/tables/$ref.json"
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
jq '.targets["//new:test"] = {"uncached_seconds": 1}' "$out" > "$out.new" && mv "$out.new" "$out"
SH
chmod +x "$bin/gh" "$bin/writer"

own='"head_repository": {"full_name": "owner/repo"}'
fork='"head_repository": {"full_name": "fork/repo"}'
# run <id> <event> <branch> [<actor>] [<repository>]: a run as the runs API lists it, at commit
# sha<id>, concluded success, started on 12-15 at 10:00 plus <id> - 100 minutes (12:00 for a run of
# test-times.yaml).
run() {
  local start=2026-12-15T12:00:00Z
  [ "$1" -ge 1000 ] || start=$(printf '2026-12-15T10:%02d:00Z' $(($1 - 100)))
  printf '{"id": %s, "event": "%s", "head_branch": "%s", "head_sha": "sha%s", %s, "triggering_actor": {"login": "%s"}, "run_started_at": "%s", "conclusion": "success"}' \
    "$1" "$2" "$3" "$1" "${5:-$own}" "${4:-sjawhar-agent[bot]}" "$start"
}

# leg_zip <file> <path>...: a leg artifact holding each path, and a test's log beside them.
leg_zip() {
  python3 - "$@" <<'PY'
import sys, zipfile
with zipfile.ZipFile(sys.argv[1], "w") as z:
    for path in sys.argv[2:]:
        z.writestr(path, "{}\n")
    z.writestr("ordinary/test.log", "a test's log, which the write leaves out\n")
PY
}

# fixture: a fresh $FIX. test-times.yaml has its own push run 2001 at a commit on main, whose
# artifact holds a table that read runs 104, 105 and 107, beside a fork's push run and a fork's pull
# request run. ci.yaml's group-route candidates are the train's dispatches 104-107, a named dispatch
# 108 on another branch, a fork's train dispatch 109, a train dispatch 111 by an account the train
# does not run for, a merge group 103, main's schedule 102 and a branch's schedule 110. Every
# candidate kept one leg artifact with ordinary/bep.json.
fixture() {
  FIX="$work/fix.$1"
  rm -rf "$FIX"
  mkdir -p "$FIX/artifact" "$FIX/zips" "$FIX/tables"
  printf '{"workflow_runs": [%s, %s, %s]}\n' "$(run 2003 pull_request main sjawhar "$fork")" \
    "$(run 2002 push main sjawhar "$fork")" "$(run 2001 push main)" > "$FIX/times-runs.json"
  echo '{"artifacts": [{"id": 7001, "name": "test-times", "expired": false}]}' > "$FIX/artifacts-2001.json"
  echo '{"runs": {"read": ["104", "105", "107"]}, "targets": {"//old:test": {"uncached_seconds": 9}}, "limits": {}}' \
    > "$FIX/artifact/test-times.json"
  # main's committed table in its own form, with the fields the artifact does not hold, at seed1:
  # the last commit on main that touched it, del1, deleted it.
  echo '{"head": "61b3", "runs": {"pack": ["90", "91"]}, "supplemental_heads": {"91": "9442"},
    "targets": {"//seed:test": {"uncached_seconds": 700, "uncached_runs": ["90", "91"]}},
    "limits": {"test-arm64": {"ordinary_minutes": null, "pair_minutes": 180, "setup_minutes": null}}}' > "$FIX/tables/seed1.json"
  echo '[{"sha": "del1", "parents": [{"sha": "seed1"}]}]' > "$FIX/commits.json"
  printf '{"workflow_runs": [%s, %s, %s, %s, %s, %s, %s]}\n' \
    "$(run 111 workflow_dispatch force-march/gM11 someone-else)" \
    "$(run 109 workflow_dispatch force-march/gM9 sjawhar "$fork")" \
    "$(run 108 workflow_dispatch legion/named sjawhar)" "$(run 107 workflow_dispatch force-march/gM7)" \
    "$(run 106 workflow_dispatch force-march/gM6 sjawhar)" "$(run 105 workflow_dispatch force-march/gM5)" \
    "$(run 104 workflow_dispatch force-march/gM4)" > "$FIX/ci-workflow_dispatch.json"
  printf '{"workflow_runs": [%s]}\n' "$(run 103 merge_group gh-readonly-queue/main/pr-1)" > "$FIX/ci-merge_group.json"
  printf '{"workflow_runs": [%s, %s]}\n' "$(run 110 schedule other)" "$(run 102 schedule main)" > "$FIX/ci-schedule.json"
  local id
  for id in 102 103 104 105 106 107 108 109 110 111; do
    jq -c --argjson id "$id" '.workflow_runs[] | select(.id == $id)' "$FIX"/ci-*.json > "$FIX/run-$id.json"
    echo "{\"artifacts\": [{\"id\": 9$id, \"name\": \"bazel-bep-test-arm64-1\", \"expired\": false}," \
      "{\"id\": 8$id, \"name\": \"ci-targets\", \"expired\": false}]}" > "$FIX/artifacts-$id.json"
    leg_zip "$FIX/zips/9$id.zip" ordinary/bep.json
  done
  : > "$FIX/calls"
}

times() {
  status=0
  out=$(PATH="$bin:$PATH" FIX="$FIX" GITHUB_REPOSITORY=owner/repo GH_TOKEN=stub TEST_TIMES="$bin/writer" \
    bash "$script_dir/test-times.sh" "$@" 2>&1) || status=$?
}
ran_writer() { [ -e "$FIX/writer" ] && echo ran || echo none; }
writer_runs() { sed -n 's/.*--artifacts [^ ]* \(.*\) --out .*/\1/p' "$FIX/writer"; }

echo "case: fetch writes the newest table of this repository's push run on main, and its run"
fixture fetch
times fetch "$work/got"
check "exits 0" "$(is "$status" 0)"
check "writes the table" "$(is "$(jq -c '.targets' "$work/got/test-times.json")" '{"//old:test":{"uncached_seconds":9}}')"
check "writes run 2001, not the fork's or the pull request's" "$(is "$(cat "$work/got/run")" 2001)"
check "prints no notice" "$(is "$out" "")"

echo "case: fetch passes over a run at a tag named main, whose commit is not on main"
fixture tag
jq --argjson tag "$(run 2004 push main)" '.workflow_runs |= [$tag] + .' "$FIX/times-runs.json" > "$FIX/list" &&
  mv "$FIX/list" "$FIX/times-runs.json"
cp "$FIX/artifacts-2001.json" "$FIX/artifacts-2004.json"
times fetch "$work/tag-control"
check "control: run 2004, on main, is the newest" "$(is "$(cat "$work/tag-control/run")" 2004)"
touch "$FIX/off-main-sha2004"
times fetch "$work/tag"
check "exits 0" "$(is "$status" 0)"
check "takes run 2001" "$(is "$(cat "$work/tag/run")" 2001)"
check "names the run it passed over" "$(contains "$out" "run 2004 of test-times.yaml is at sha2004, which is not on main; it is passed over")"

echo "case: fetch walks back past a run whose artifact expired"
fixture expired
jq --argjson newer "$(run 2005 push main)" '.workflow_runs |= [$newer] + .' "$FIX/times-runs.json" > "$FIX/list" &&
  mv "$FIX/list" "$FIX/times-runs.json"
echo '{"artifacts": [{"id": 7005, "name": "test-times", "expired": true}]}' > "$FIX/artifacts-2005.json"
times fetch "$work/expired"
check "exits 0" "$(is "$status" 0)"
check "takes run 2001" "$(is "$(cat "$work/expired/run")" 2001)"
check "names the expired one" "$(contains "$out" "the test-times artifact of run 2005 has expired; an older run is tried")"

for why in "no-run:test-times.yaml has no successful run on main with a test-times artifact" \
  "not-yet:test-times.yaml is not on main yet" \
  "list:the runs of test-times.yaml could not be listed" \
  "all-expired:test-times.yaml has no successful run on main with a test-times artifact" \
  "compare:run 2001 of test-times.yaml could not be compared with main" \
  "download:the test-times artifact of run 2001 could not be downloaded" \
  "no-table:the test-times artifact of run 2001 holds no table" \
  "not-json:the test-times artifact of run 2001 holds no table"; do
  name=${why%%:*}
  echo "case: fetch with $name writes main's last committed table and fails nothing"
  fixture "$name"
  case $name in
    no-run) echo '{"workflow_runs": []}' > "$FIX/times-runs.json" ;;
    not-yet) touch "$FIX/fail-list-404" ;;
    list) touch "$FIX/fail-list" ;;
    all-expired) echo '{"artifacts": [{"id": 7001, "name": "test-times", "expired": true}]}' > "$FIX/artifacts-2001.json" ;;
    compare) touch "$FIX/fail-compare" ;;
    download) rm -rf "$FIX/artifact" ;;
    no-table) echo '{"limits": {}}' > "$FIX/artifact/test-times.json" ;;
    not-json) echo '{"targets": ' > "$FIX/artifact/test-times.json" ;;
  esac
  rm -rf "$work/got"
  times fetch "$work/got"
  check "exits 0" "$(is "$status" 0)"
  check "writes main's table as the artifact's form" \
    "$(is "$(jq -c '[.targets, .limits, .runs.read]' "$work/got/test-times.json")" \
      '[{"//seed:test":{"uncached_seconds":700,"uncached_runs":["90","91"],"samples":[{"run":"91","seconds":700}]}},{"test-arm64":{"ordinary_minutes":null,"pair_minutes":180,"setup_minutes":null,"ordinary_runs":[],"pair_runs":[]}},[]]')"
  check "writes its run as the seed commit" "$(is "$(cat "$work/got/run")" "seed-$seed")"
  check "names why in a notice" \
    "$(contains "$out" "::notice::test times: ${why#*:}; main's last committed table, at $seed, packs the legs")"
done

echo "case: fetch packs by the table at the last commit on main that touched it, where that commit kept it"
fixture seed-kept
echo '[{"sha": "mod1", "parents": [{"sha": "seed1"}]}]' > "$FIX/commits.json"
jq '.targets["//mod:test"] = {"uncached_seconds": 5, "uncached_runs": ["92"]}' "$FIX/tables/seed1.json" > "$FIX/tables/mod1.json"
rm -rf "$FIX/artifact" "$work/got"
times fetch "$work/got"
check "writes mod1's table" "$(is "$(jq -c '.targets | keys' "$work/got/test-times.json")" '["//mod:test","//seed:test"]')"
check "writes its run as mod1" "$(is "$(cat "$work/got/run")" "seed-mod1")"
check "reads no parent" "$(is "$(grep -c 'ref=seed1' "$FIX/calls" || true)" 0)"

echo "case: fetch with neither the artifact nor main's table writes nothing and fails nothing"
fixture neither
rm -rf "$FIX/artifact"
touch "$FIX/fail-seed"
rm -rf "$work/got"
times fetch "$work/got"
check "exits 0" "$(is "$status" 0)"
check "writes no table and no run" "$(is "$(find "$work/got" -type f | wc -l)" 0)"
check "names both in a notice" \
  "$(contains "$out" "could not be downloaded, and main's last committed table could not be read; each selected test runs at its estimate")"

echo "case: write reads the group runs the table has not read, whatever order they ended in"
fixture unread-runs
times write "$work/write"
check "exits 0" "$(is "$status" 0)"
check "reads schedule 102, merge group 103 and train run 106, which ended after 107 was read; schedule 102 bounds the pair limits" \
  "$(is "$(writer_runs)" "--group-runs 102,103,106 --pair-runs 102")"
check "reads no dispatch of another account, branch or fork, nor another branch's schedule" \
  "$(is "$(grep -cE 'runs/(108|109|110|111)/' "$FIX/calls" || true)" 0)"
check "keeps the earlier rows and adds the writer's" \
  "$(is "$(jq -c '.targets | keys' "$work/write/test-times.json")" '["//new:test","//old:test"]')"
check "downloads no artifact but the legs' bazel-bep-*" "$(is "$(grep -c 'artifacts/8' "$FIX/calls" || true)" 0)"
runs=$(sed -n 's/.*--artifacts \([^ ]*\) .*/\1/p' "$FIX/writer")
check "unzips each leg's ordinary/bep.json and leaves its logs" \
  "$(is "$(cd "$runs" && find . -type f -path '*bazel-bep*' | sort | tr '\n' ' ')" \
    './102/bazel-bep-test-arm64-1/ordinary/bep.json ./103/bazel-bep-test-arm64-1/ordinary/bep.json ./106/bazel-bep-test-arm64-1/ordinary/bep.json ')"
check "reads the pair run's jobs once" "$(is "$(grep -c 'runs/102/jobs' "$FIX/calls")" 1)"

echo "case: write reads no unread run that started more than 12 hours before the newest run the table read"
# start_103 <time>: merge group 103 started at <time>, in its list and in its own record.
start_103() {
  jq --arg t "$1" '.workflow_runs |= map(.run_started_at = $t)' "$FIX/ci-merge_group.json" > "$FIX/list" &&
    mv "$FIX/list" "$FIX/ci-merge_group.json"
  jq --arg t "$1" '.run_started_at = $t' "$FIX/run-103.json" > "$FIX/run" && mv "$FIX/run" "$FIX/run-103.json"
}
fixture age
start_103 2026-12-14T22:06:00Z
times write "$work/age"
check "leaves out run 103, which started 12 hours and a minute before run 107" \
  "$(is "$(writer_runs)" "--group-runs 102,106 --pair-runs 102")"
fixture age-within
start_103 2026-12-14T22:08:00Z
times write "$work/age-within"
check "control: reads run 103 a minute later" "$(is "$(writer_runs)" "--group-runs 102,103,106 --pair-runs 102")"
fixture age-unknown
start_103 2026-12-14T22:06:00Z
touch "$FIX/fail-run-107"
times write "$work/age-unknown"
check "where run 107's start cannot be read, leaves out no run for its age" \
  "$(is "$(writer_runs)" "--group-runs 102,103,106 --pair-runs 102")"
check "and says so" "$(contains "$out" "the start of run 107, the newest the table read, could not be read; no run is left out for its age")"

echo "case: the train's runs count only for the accounts ci.yaml runs it for"
fixture actor
jq '.workflow_runs |= map(if .id == 111 then .triggering_actor.login = "sjawhar" else . end)' "$FIX/ci-workflow_dispatch.json" > "$FIX/list" &&
  mv "$FIX/list" "$FIX/ci-workflow_dispatch.json"
times write "$work/actor"
check "control: run 111, dispatched by sjawhar, is read" "$(is "$(writer_runs)" "--group-runs 102,103,106,111 --pair-runs 102")"

echo "case: write reads a scheduled run of main that failed, and no other run that failed"
fixture failed-schedule
jq '.workflow_runs |= map(.conclusion = "failure")' "$FIX/ci-schedule.json" > "$FIX/list" && mv "$FIX/list" "$FIX/ci-schedule.json"
jq '.workflow_runs |= map(.conclusion = "failure")' "$FIX/ci-merge_group.json" > "$FIX/list" && mv "$FIX/list" "$FIX/ci-merge_group.json"
jq '.workflow_runs |= map(if .id == 106 then .conclusion = "cancelled" else . end)' "$FIX/ci-workflow_dispatch.json" > "$FIX/list" &&
  mv "$FIX/list" "$FIX/ci-workflow_dispatch.json"
times write "$work/failed-schedule"
check "exits 0" "$(is "$status" 0)"
check "reads failed schedule 102, and not failed merge group 103 nor cancelled train run 106" \
  "$(is "$(writer_runs)" "--group-runs 102 --pair-runs 102")"
check "lists scheduled runs by completion" "$(contains "$(cat "$FIX/calls")" "ci.yaml/runs?event=schedule&status=completed&per_page=100")"

echo "case: write with no earlier table starts from main's committed table and reads the newest 5 group runs"
fixture first
echo '{"workflow_runs": []}' > "$FIX/times-runs.json"
times write "$work/first"
check "exits 0" "$(is "$status" 0)"
check "reads main's table at the seed commit" "$(contains "$(cat "$FIX/calls")" "contents/.github/ci/test-times.json?ref=$seed")"
check "reads 103-107; schedule 102 is the sixth newest, and bounds the pair limits" \
  "$(is "$(writer_runs)" "--group-runs 103,104,105,106,107 --pair-runs 102")"
check "keeps main's row, as one sample of its last run, beside the writer's" \
  "$(is "$(jq -c '.targets' "$work/first/test-times.json")" \
    '{"//seed:test":{"uncached_seconds":700,"uncached_runs":["90","91"],"samples":[{"run":"91","seconds":700}]},"//new:test":{"uncached_seconds":1}}')"
check "keeps main's pair limit with no run of its own, and none of main's other fields" \
  "$(is "$(jq -c '[.limits, (keys | sort)]' "$work/first/test-times.json")" \
    '[{"test-arm64":{"ordinary_minutes":null,"pair_minutes":180,"setup_minutes":null,"ordinary_runs":[],"pair_runs":[]}},["limits","runs","targets"]]')"
fixture first-expired
echo '{"artifacts": [{"id": 7001, "name": "test-times", "expired": true}]}' > "$FIX/artifacts-2001.json"
times write "$work/first-expired"
check "every artifact expired: main's table starts it again" \
  "$(is "$(jq -c '.targets | keys' "$work/first-expired/test-times.json")" '["//new:test","//seed:test"]')"
fixture first-unseeded
echo '{"workflow_runs": []}' > "$FIX/times-runs.json"
touch "$FIX/fail-seed"
times write "$work/first-unseeded"
check "fails where main's table cannot be read" "$(is "$([ "$status" -ne 0 ] && echo failed)" failed)"
check "and runs no writer" "$(is "$(ran_writer)" none)"

echo "case: write reads a leg artifact from before #9174, which kept bep.json at its root"
fixture layout
echo '{"artifacts": [{"id": 9106, "name": "bazel-bep-ci-images-ci-images-1", "expired": false}]}' > "$FIX/artifacts-106.json"
leg_zip "$FIX/zips/9106.zip" bep.json
times write "$work/layout"
check "exits 0" "$(is "$status" 0)"
check "reads run 106" "$(is "$(writer_runs)" "--group-runs 102,103,106 --pair-runs 102")"
runs=$(sed -n 's/.*--artifacts \([^ ]*\) .*/\1/p' "$FIX/writer")
check "unzips its root bep.json" "$(is "$([ -f "$runs/106/bazel-bep-ci-images-ci-images-1/bep.json" ] && echo yes)" yes)"

echo "case: write passes a run that kept no bep.json as unmeasured"
fixture no-bep
leg_zip "$FIX/zips/9106.zip"
times write "$work/no-bep"
check "exits 0" "$(is "$status" 0)"
check "passes run 106 as unmeasured, so the table records it read" \
  "$(is "$(writer_runs)" "--group-runs 102,103 --unmeasured-runs 106 --pair-runs 102")"
check "names the run" "$(contains "$out" "run 106 (workflow_dispatch) kept no leg's bep.json in its 1 bazel-bep-\* artifacts; it is recorded as read")"

echo "case: a dispatch's pair-runs of main bound the pair limits beside main's newest schedule, each once"
for pairs in "201:--pair-runs 201,102" "102:--pair-runs 102" "201,102:--pair-runs 201,102"; do
  fixture "pairs-${pairs%%:*}"
  run 201 workflow_dispatch main sjawhar > "$FIX/run-201.json"
  status=0
  out=$(PATH="$bin:$PATH" FIX="$FIX" GITHUB_REPOSITORY=owner/repo GH_TOKEN=stub TEST_TIMES="$bin/writer" PAIR_RUNS=${pairs%%:*} \
    bash "$script_dir/test-times.sh" write "$work/pairs" 2>&1) || status=$?
  check "pair-runs ${pairs%%:*}: exits 0" "$(is "$status" 0)"
  check "pair-runs ${pairs%%:*}: passes $(cut -d' ' -f2 <<< "${pairs#*:}")" \
    "$(is "$(writer_runs)" "--group-runs 102,103,106 ${pairs#*:}")"
done

echo "case: a dispatch's pair-run not of main fails the write"
for case in "branch:other" "tag:main"; do
  fixture "pairs-${case%%:*}"
  run 201 workflow_dispatch "${case#*:}" sjawhar > "$FIX/run-201.json"
  touch "$FIX/off-main-sha201"
  status=0
  out=$(PATH="$bin:$PATH" FIX="$FIX" GITHUB_REPOSITORY=owner/repo GH_TOKEN=stub TEST_TIMES="$bin/writer" PAIR_RUNS=201 \
    bash "$script_dir/test-times.sh" write "$work/pairs" 2>&1) || status=$?
  check "${case%%:*}: exits non-zero" "$(is "$([ "$status" -ne 0 ] && echo failed)" failed)"
  check "${case%%:*}: names the run" "$(contains "$out" "run 201 is no run of main; only a run of main bounds the pair limits")"
  check "${case%%:*}: runs no writer" "$(is "$(ran_writer)" none)"
done

echo "case: write with no unread group run and no newer pair run keeps the table as it was"
fixture none-new
jq '.runs.read = ["102", "103", "104", "105", "106", "107"] | .limits = {"test-arm64": {"pair_runs": ["102"]}}' \
  "$FIX/artifact/test-times.json" > "$FIX/table" && mv "$FIX/table" "$FIX/artifact/test-times.json"
times write "$work/none-new"
check "exits 0" "$(is "$status" 0)"
check "runs no writer" "$(is "$(ran_writer)" none)"
check "keeps the earlier table" "$(is "$(cmp -s "$FIX/artifact/test-times.json" "$work/none-new/test-times.json" && echo same)" same)"

echo "case: runs at a tag named main make a write fail rather than start over from main's committed table"
fixture tag-only
touch "$FIX/off-main-sha2001"
times write "$work/tag-only"
check "exits non-zero" "$(is "$([ "$status" -ne 0 ] && echo failed)" failed)"
check "runs no writer and reads no seed" "$(is "$(ran_writer):$(grep -c 'contents/' "$FIX/calls" || true)" none:0)"
check "names the runs it passed over" \
  "$(contains "$out" "no run of test-times.yaml on main has a test-times artifact, and runs not on main were passed over: 2001")"
rm -rf "$work/got"
times fetch "$work/got"
check "fetch still packs by main's committed table" "$(is "$(cat "$work/got/run")" "seed-$seed")"

echo "case: the lookup reads further pages past a full page of runs not on main"
fixture pages
jq -n '{workflow_runs: [range(3100; 3000; -1) | {id: ., event: "push", head_branch: "main", head_sha: "sha\(.)",
  head_repository: {full_name: "owner/repo"}}]}' > "$FIX/times-runs.json"
for id in $(seq 3001 3100); do touch "$FIX/off-main-sha$id"; done
run 2001 push main > "$FIX/run-2001-list.json"
jq -n --slurpfile r "$FIX/run-2001-list.json" '{workflow_runs: $r}' > "$FIX/times-runs-2.json"
rm -rf "$work/got"
times fetch "$work/got"
check "takes run 2001 from page 2" "$(is "$(cat "$work/got/run")" 2001)"
check "read page 2" "$(contains "$(cat "$FIX/calls")" "test-times.yaml/runs?branch=main&status=success&per_page=100&page=2")"


echo "case: write fails, rather than starting over, where the earlier table cannot be fetched"
fixture unread
rm -rf "$FIX/artifact"
times write "$work/unread"
check "exits non-zero" "$(is "$([ "$status" -ne 0 ] && echo failed)" failed)"
check "runs no writer" "$(is "$(ran_writer)" none)"
check "names why" "$(contains "$out" "the test-times artifact of run 2001 could not be downloaded")"

summary "test-times.sh"
