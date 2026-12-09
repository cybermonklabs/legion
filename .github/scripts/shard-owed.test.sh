#!/usr/bin/env bash
# The row-id and database-skip gate that each shard entry runs, with case-owned plans, BEPs and
# uploaded items. The rows fixture has the reporter's JSON row-id format: P2 replaces shard 2's B
# with shard 1's A without changing the count; the 2026-11-22 reporter plant drops the last file.
# Each case changes those lists or one placement, upload or job state. Jobs and artifacts use the
# REST API's response fields, and filler records put owed items beyond their first pages.
#
# All GitHub calls pass through the real `.github/scripts/gh-read.sh#gh_read` to a stand-in gh
# on PATH. Like gh-read-stand-in.py it reads responses from case-owned state and records calls;
# it applies pagination and the actual --jq query, and downloads are real zips by artifact id.
# The stand-in bazel records arguments and, for the row comparison, runs the real leg-rows CLI
# with Bun, so `packages/dispatch/e2e/leg-rows.ts#legRowFaults` decides every comparison. For the
# skip report it records the results tree and prints the case's report lines and exit status.
# A stand-in bazel-cache records the collect-invocation command and its CACHE_JOB and
# CACHE_INVOCATION. A stand-in sleep records its seconds in sleep.calls and returns at once, so a
# step that waits for the run's artifacts list to show its own upload spends no time; a case's lag
# file makes the stand-in gh leave an upload out of that list's first reads. No case starts Bazel,
# a browser, or a network request.
#
# The family cases run `rows` in a replacement of one shard unit (REPLACES_RUN): this run, 41,
# replays one entry of run 40, a merge group at the plan's head whose plan is the case's whole
# plan, and other runs are named as replacements of run 40, or of another run. Each run object,
# runs list and artifacts list is derived from the fields .github/scripts/ci-replacement-family.sh
# reads (testdata/ci-replacement-family/DERIVED.md says which), and the real
# ci-replacement-family.sh reads them through the same stand-in gh.
#
# Run from the repository root: bash .github/scripts/shard-owed.test.sh
# Run only the declared counted-configuration inventory: bash .github/scripts/shard-owed.test.sh counted-configurations
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(cd "$script_dir/../.." && pwd)
data="$script_dir/testdata/shard-owed"
source "$script_dir/test-lib.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir "$work/bin"
ln -s "$data/gh.py" "$work/bin/gh"
export REAL_BUN
REAL_BUN=$(type -P bun)
export ROWS_TOOL="$repo/packages/dispatch/e2e/tools/leg-rows.ts"
cat > "$work/bin/bazel" <<'BAZEL'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$CASE/bazel.calls"
while [ "$1" != -- ]; do shift; done
shift
if [ "$1" != report-skips ]; then
  mkdir -p "$CASE/compared"
  cp -R "$1/." "$CASE/compared/"
  exec "$REAL_BUN" "$ROWS_TOOL" "$@"
fi
while [ "$1" != --results ]; do shift; done
shift
find "$1" -mindepth 1 -printf '%P\n' | LC_ALL=C sort > "$CASE/results-layout"
mkdir -p "$CASE/reported"
cp -R "$1/." "$CASE/reported/"
cat "$CASE/report-lines"
exit "$(cat "$CASE/report-status")"
BAZEL
cat > "$work/bin/git" <<'GIT'
#!/usr/bin/env bash
set -euo pipefail
[ "$*" = 'rev-parse HEAD' ] || { echo "unexpected git $*" >&2; exit 2; }
printf '%040d\n' 1
GIT
cat > "$work/bin/sleep" <<'SLEEP'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$CASE/sleep.calls"
SLEEP
cat > "$work/bazel-cache" <<'CACHE'
#!/usr/bin/env bash
set -euo pipefail
printf '%s %s %s\n' "$CACHE_JOB" "$CACHE_INVOCATION" "$*" >> "$CASE/collect.calls"
exit "$(cat "$CASE/collect-status")"
CACHE
chmod +x "$work/bin/bazel" "$work/bin/git" "$work/bin/sleep" "$work/bazel-cache"
# The script each run_step runs: shard-owed.sh, or a control's copy of it (shard_owed_copy).
shard_owed=$script_dir/shard-owed.sh

# The plan's head, and the queue branch a merge group and its replacements run on.
head=0000000000000000000000000000000000000001
queue=gh-readonly-queue/main/pr-7520-0000000000000000000000000000000000000002
bot='github-actions[bot]'

# What every case starts from, written once and copied into each: the jobs and artifacts fillers,
# more than one page in each route (the stand-in returns only the first page when --paginate is
# absent, so deleting that flag fails the cases, not just a text assertion), and each shard's
# selection and ran lists from the rows fixture.
mkdir -p "$work/template/rows"
jq -nc 'range(0; 31) | {name: ("unrelated-" + tostring), status: "completed",
  conclusion: "success", started_at: "2026-12-01T10:00:00Z"}' > "$work/template/jobs.jsonl"
jq -nc 'range(0; 101) | {id: ., name: ("unrelated-" + tostring),
  expired: false, created_at: "2026-12-01T10:10:00Z"}' > "$work/template/artifacts.jsonl"
for n in {1..6}; do
  jq -r '.selection[]' "$data/rows.json" > "$work/template/rows/shard-$n.selection.jsonl"
  jq -r --arg n "$n" '.ran[$n][]' "$data/rows.json" > "$work/template/rows/shard-$n.ran.jsonl"
done

serial=0
new_case() {
  serial=$((serial + 1))
  export CASE="$work/case-$serial"
  mkdir -p "$CASE/temp/shard-plan" "$CASE/temp/bazel-ci-bin" "$CASE/uploads" "$CASE/rows"
  ln -s "$work/bazel-cache" "$CASE/temp/bazel-ci-bin/bazel-cache"
  : > "$CASE/groups.jsonl"
  cp "$work/template/jobs.jsonl" "$work/template/artifacts.jsonl" "$CASE/"
  echo 0 > "$CASE/collect-status"
  echo 0 > "$CASE/report-status"
  echo database_skips=0 > "$CASE/report-lines"
  attempt=1
  audit=''
  outcome=success
  replaces_run=''
  dispatch_mode=''
  requested_job=''
  next_id=200
  : > "$CASE/runs.jsonl"
  declare -gA row_numbers=()
  cp "$work/template/rows/"* "$CASE/rows/"
}

# group <entry> <architecture> <configuration> <label>...: a group in the shape writePlan writes.
group() {
  local entry=$1 architecture=$2 configuration=$3 labels file
  shift 3
  labels="shard-plan-labels/$entry/$configuration.txt"
  file="$CASE/temp/shard-plan/$labels"
  mkdir -p "$(dirname "$file")"
  printf '%s\n' "$@" > "$file"
  jq -nc --arg entry "$entry" --arg architecture "$architecture" --arg c "$configuration" \
    --arg labels "$labels" --argjson count "$#" \
    '{entry: $entry, architecture: $architecture, group: {configuration: $c, command: "test",
      startup_flags: [], flags: [], labels_file: $labels, count: $count}}' >> "$CASE/groups.jsonl"
}
write_plan() {
  jq -s --arg head "$head" '{head: $head, ci_base_sha: "base",
    registry_mode: "head", query_seconds: 1,
    shard: (group_by(.entry) | map({entry: .[0].entry, architecture: .[0].architecture,
      runs_on: "ubuntu-24.04", groups: map(.group)})), browser: [], lint: []}' \
    "$CASE/groups.jsonl" > "$CASE/temp/shard-plan/shard-plan.json"
}
rows_plan() {
  local layout=${1:-split} entry n configuration=x86-64-browser-full
  if [ "$layout" = single ]; then
    row_numbers[x86-64-1]='1 2 3 4 5 6'
  elif [ "$layout" = six ]; then
    for n in {1..6}; do row_numbers[x86-64-$n]=$n; done
  else
    row_numbers[x86-64-1]='1 2'
    row_numbers[x86-64-2]='3 4'
    row_numbers[x86-64-3]='5 6'
  fi
  for entry in "${!row_numbers[@]}"; do
    local -a labels=()
    for n in ${row_numbers[$entry]}; do labels+=("//packages/dispatch:e2e_full_shard_$n"); done
    group "$entry" x86-64 "$configuration" "${labels[@]}"
  done
  group x86-64-4 x86-64 x86-64 '//packages/dispatch:another_test'
  write_plan
  mkdir -p "$CASE/temp/bazel-results/$configuration-0000"
  jq -nc 'range(1; 7) | {id: {testSummary: {label: "//packages/dispatch:e2e_full_shard_\(.)"}},
    testSummary: {overallStatus: "PASSED", totalNumCached: 1}}' > "$CASE/temp/bazel-results/$configuration-0000/bep.json"
  # Local lists stay whole even when a plant changes or removes an uploaded list.
  mkdir -p "$CASE/temp/bazel-results/$configuration-0000/testlogs/d000001/test.outputs/rows"
  cp -R "$CASE/rows/." "$CASE/temp/bazel-results/$configuration-0000/testlogs/d000001/test.outputs/rows/"
}
skips_plan() {
  group arm64-1 arm64 arm64-envoy '//packages/envoy/internal/cipher:cipher_test'
  group arm64-2 arm64 arm64-envoy '//packages/envoy/cmd/cipherd:cipherd_test'
  group arm64-2 arm64 arm64-race-3000 '//packages/envoy/internal/dispatch/api:api_test'
  group arm64-2 arm64 arm64-other '//packages/envoy:other_test'
  group arm64-3 arm64 arm64-other '//packages/envoy:other_test'
  write_plan
}
job() {
  jq -nc --arg entry "$1" --arg status "${2:-in_progress}" --arg conclusion "${3:-}" \
    --arg started "${4:-2026-12-01T10:00:00Z}" \
    '{name: ("shard (" + $entry + ")"), status: $status,
      conclusion: (if $conclusion == "" then null else $conclusion end), started_at: $started}' \
    >> "$CASE/jobs.jsonl"
}
# listed_artifact <list> <name> <created> [url]: an unexpired artifact of the next id in <list>,
# with its archive_download_url where the fourth argument is given; sets upload_id and makes its
# directory under uploads/, from which the stand-in serves its download.
listed_artifact() {
  next_id=$((next_id + 1))
  upload_id=$next_id
  jq -nc --argjson id "$upload_id" --arg name "$2" --arg created "$3" --arg url "${4:-}" \
    '{id: $id, name: $name, expired: false, created_at: $created}
      + (if $url == "" then {} else {archive_download_url: "repos/o/r/actions/artifacts/\($id)/zip"} end)' >> "$1"
  mkdir "$CASE/uploads/$upload_id"
}
# artifact <name> [<created>]: an unexpired artifact of this run; sets upload_id.
artifact() { listed_artifact "$CASE/artifacts.jsonl" "$1" "${2:-2026-12-01T10:10:00Z}"; }
# put_rows <entry> <directory>: the entry's targets' lists in an upload's directory, as
# upload-artifact lays out the shard job's path: under each target's testlogs directory, d00000<n>,
# where the entry holds several targets, and at the root where it holds one.
put_rows() {
  local entry=$1 dir=$2 n
  read -ra put <<<"${row_numbers[$entry]}"
  for n in "${put[@]}"; do
    if [ "${#put[@]}" -eq 1 ]; then
      cp -R "$CASE/rows/shard-$n."* "$dir/"
    else
      mkdir -p "$dir/d00000$n/test.outputs/rows"
      cp -R "$CASE/rows/shard-$n."* "$dir/d00000$n/test.outputs/rows/"
    fi
  done
}
upload_rows() {
  local entry=$1 a=${2:-$attempt}
  artifact "browser-rows-$entry-$a" "${3:-2026-12-01T10:10:00Z}"
  put_rows "$entry" "$CASE/uploads/$upload_id"
}
# lag <name> <read> [<run>]: run <run>'s artifacts list (this run's, 41, where none is given) leaves
# the artifact <name> out until this run's artifacts list has been read <read> times, as a list that
# lags a finished upload does (the stand-in gh's lag file).
lag() { echo "$1 $2 ${3:-41}" >> "$CASE/lag"; }
# sleeps: the seconds of each sleep the step ran, on one line; artifact_reads: how many reads of
# this run's artifacts list it made.
sleeps() { paste -sd ' ' "$CASE/sleep.calls" 2> /dev/null || true; }
artifact_reads() { grep -c '/runs/41/artifacts' "$CASE/gh.calls" || true; }
all_rows() {
  local entry
  for entry in x86-64-{1..3}; do
    job "$entry"
    upload_rows "$entry"
  done
}
invocation() {
  local dir=$1 configuration=$2 a=$3
  mkdir -p "$dir/$configuration-0000/testlogs/d000001/test.outputs"
  jq -nc --argjson a "$a" '{origin: {attempt: $a}}' > "$dir/$configuration-0000/manifest.json"
  echo '{"testResult":{"status":"PASSED","executionInfo":{"cachedRemotely":true}}}' \
    > "$dir/$configuration-0000/bep.json"
  echo stored-output > "$dir/$configuration-0000/testlogs/d000001/test.outputs/stored"
}
skip_local() {
  mkdir -p "$CASE/temp/skip-count"
  invocation "$CASE/temp/skip-count" arm64-envoy "$attempt"
  if [ "$1" = arm64-2 ]; then invocation "$CASE/temp/skip-count" arm64-race-3000 "$attempt"; fi
}
upload_skips() {
  local entry=$1 a=${2:-$attempt}
  artifact "skip-count-$entry-$a" "${3:-2026-12-01T10:10:00Z}"
  invocation "$CASE/uploads/$upload_id" arm64-envoy "$a"
  if [ "$entry" = arm64-2 ]; then invocation "$CASE/uploads/$upload_id" arm64-race-3000 "$a"; fi
}
# run_object <id> <event> <title> [<actor>]: the object GitHub answers for another run, with the
# fields ci-replacement-family.sh reads, at the plan's head on the queue branch; a
# workflow_dispatch run is listed among ci.yaml's runs too.
run_object() {
  jq -nc --argjson id "$1" --arg event "$2" --arg title "$3" --arg actor "${4:-$bot}" \
    --arg head "$head" --arg branch "$queue" \
    '{id: $id, path: ".github/workflows/ci.yaml", event: $event, head_branch: $branch,
      head_sha: $head, display_title: $title, actor: {login: $actor}, triggering_actor: {login: $actor}}' \
    > "$CASE/run-$1.json"
  [ "$2" != workflow_dispatch ] || cat "$CASE/run-$1.json" >> "$CASE/runs.jsonl"
}
# run_artifact <run> <name>: an unexpired artifact of another run, whose download the stand-in
# serves from uploads/<id>; sets upload_id.
run_artifact() { listed_artifact "$CASE/artifacts-$1.jsonl" "$2" 2026-12-01T10:10:00Z url; }
# family_case <entry>: this run, 41, replays shard (<entry>) of run 40, a merge group whose
# shard-plan is rows_plan's whole plan; this run's own plan holds that entry alone, as changes
# writes a replacement's, and its own upload holds that entry's lists. Run 40 uploads none yet.
family_case() {
  new_case
  rows_plan
  replaces_run=40
  run_object 40 merge_group CI
  run_artifact 40 shard-plan
  cp -R "$CASE/temp/shard-plan/." "$CASE/uploads/$upload_id/"
  replaced_plan_upload=$upload_id
  jq --arg entry "$1" '.shard |= map(select(.entry == $entry))' "$CASE/temp/shard-plan/shard-plan.json" \
    > "$CASE/own-plan.json"
  mv "$CASE/own-plan.json" "$CASE/temp/shard-plan/shard-plan.json"
  run_object 41 workflow_dispatch "CI replacement: run 40, work shard:$1, attempt 1, head $head"
  upload_rows "$1"
}
# replacement <id> <entry> [<title>]: another run named as a replacement of run 40's shard
# (<entry>), or with <title> as its name, which uploads the same replayed shard-plan as a run that
# changes accepted; family_rows uploads its lists.
replacement() {
  run_object "$1" workflow_dispatch "${3:-CI replacement: run 40, work shard:$2, attempt 1, head $head}"
  run_artifact "$1" shard-plan
  cp -R "$CASE/uploads/$replaced_plan_upload/." "$CASE/uploads/$upload_id/"
}
# family_rows <run> <entry> [<attempt>]: that run's browser-rows-<entry>-<attempt>, laid out as
# upload_rows lays out this run's.
family_rows() {
  run_artifact "$1" "browser-rows-$2-${3:-1}"
  put_rows "$2" "$CASE/uploads/$upload_id"
}
# provenance <entry> <source>: whether the step named <source> as the run and artifact of the
# entry's lists it compared.
provenance() { contains "$out" "^shard ($1): $2, for "; }
run_step() {
  local event=merge_group
  [ -z "$replaces_run" ] || event=workflow_dispatch
  # This step is running, so its own job exists in the attempt endpoint too.
  if ! jq -es --arg name "shard ($2)" 'any(.[]; .name == $name)' "$CASE/jobs.jsonl" >/dev/null; then
    job "$2"
  fi
  status=0
  out=$(PATH="$work/bin:$PATH" RUNNER_TEMP="$CASE/temp" TMPDIR="$CASE/temp" \
    ENTRY="$2" RUN_OUTCOME="$outcome" AUDIT="$audit" REPLACES_RUN="$replaces_run" GH_TOKEN=fake \
    GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=41 GITHUB_RUN_ATTEMPT="$attempt" \
    GITHUB_EVENT_NAME="$event" DISPATCH_MODE="$dispatch_mode" REQUESTED_JOB="$requested_job" \
    GITHUB_REF="refs/heads/$queue" GITHUB_SHA="$head" \
    GITHUB_STEP_SUMMARY="$CASE/summary" GH_RETRY_SECONDS=0 JOB_TIMEOUT_MINUTES=60 RUNNER_ARCH=X64 \
    bash "$shard_owed" "$1" 2>&1) || status=$?
}
# shard_owed_copy <name> [<text> <replacement>]: a control's copy of shard-owed.sh, optionally with
# the one <text> it holds replaced, at $work/<name>/.github/scripts/shard-owed.sh, beside links to
# its helpers, actions and configuration metadata. It echoes the copy's path, or fails, saying
# why, where a requested <text> does not occur exactly once.
shard_owed_copy() {
  local dir="$work/$1/.github/scripts"
  mkdir -p "$dir"
  ln -sf "$script_dir/gh-read.sh" "$script_dir/ci-replacement-family.sh" "$dir/"
  ln -sfn "$repo/.github/actions" "$work/$1/.github/actions"
  mkdir -p "$work/$1/.github/ci"
  ln -sf "$repo/.github/ci/configurations.json" "$work/$1/.github/ci/configurations.json"
  if [ "$#" -eq 1 ]; then
    cp "$script_dir/shard-owed.sh" "$dir/shard-owed.sh" || return 1
  else
    exact_copy "$script_dir/shard-owed.sh" "$dir/shard-owed.sh" "$2" "$3" || return 1
  fi
  echo "$dir/shard-owed.sh"
}
no_act() {
  check "no Bazel invocation" "$(is "$(test -e "$CASE/bazel.calls" && echo yes || echo no)" no)"
  check "no collect" "$(is "$(test -e "$CASE/collect.calls" && echo yes || echo no)" no)"
}
acted() {
  check "one Bazel invocation" "$(is "$(wc -l < "$CASE/bazel.calls")" 1)"
  check "one collect of $1 for shard-$2" "$(contains "$(cat "$CASE/collect.calls")" "^shard-$2 $1 bundle ")"
}

# The checkout's metadata declares the counted configurations. These plans and invocations are
# derived: group() writes the native plan shape and invocation() writes the captured results
# layout above, with a fixture label and stored output for each declared member.
# The shell stand-in inspects transport and placement only; report_test.go runs the real counter.
counted_configurations_inventory() {
  local declared configuration entry source expected broker current whose acting_entry
  local fault mode copy metadata original_shard_owed=$shard_owed
  declared=$(jq -cer '[.configurations[] | select((.database_skips // "") != "") | .name]
    | if length == 0 then error("no counted configurations declared") else .[] end' \
    "$repo/.github/ci/configurations.json")
  while IFS= read -r configuration; do
    echo "case: declared counted configuration $configuration is copied and read from both entries"
    new_case
    for entry in arm64-1 arm64-2; do
      group "$entry" arm64 "$configuration" '//packages/envoy:inventory_test'
    done
    write_plan
    invocation "$CASE/temp/bazel-results" "$configuration" 1
    source="$CASE/temp/bazel-results/$configuration-0000"
    run_step skip-item arm64-1
    check "$configuration skip-item passes" "$(is "$status" 0)"
    check "$configuration copies its whole invocation" \
      "$(diff -qr "$source" "$CASE/temp/skip-count/$configuration-0000" >/dev/null 2>&1 && echo true || echo false)"
    artifact skip-count-arm64-1-1
    cp -R "$CASE/temp/skip-count/." "$CASE/uploads/$upload_id/"
    job arm64-2
    artifact skip-count-arm64-2-1
    invocation "$CASE/uploads/$upload_id" "$configuration" 1
    run_step skips arm64-1
    check "$configuration skips passes" "$(is "$status" 0)"
    for entry in arm64-1 arm64-2; do
      expected="$CASE/reported/bazel-results-shard-$entry-1/$configuration-0000"
      check "$configuration reads $entry's required invocation" \
        "$(diff -qr "$source" "$expected" >/dev/null 2>&1 && echo true || echo false)"
    done
  done <<<"$declared"

  broker=$(jq -er '.configurations[] | select(.database_skips == "broker") | .name' "$repo/.github/ci/configurations.json")
  current=$(jq -er '.configurations[] | select(.database_skips == "dispatch-api") | .name' "$repo/.github/ci/configurations.json")
  for whose in own other; do
    echo "case: $whose required $current group has only its obsolete arm64-race-4200 invocation"
    new_case
    group arm64-1 arm64 "$broker" '//packages/envoy/internal/holdrecord:holdrecord_test'
    group arm64-2 arm64 "$current" '//packages/envoy/internal/dispatch/api:api_test'
    write_plan
    job arm64-1; job arm64-2
    artifact skip-count-arm64-1-1
    invocation "$CASE/uploads/$upload_id" "$broker" 1
    artifact skip-count-arm64-2-1
    invocation "$CASE/uploads/$upload_id" arm64-race-4200 1
    acting_entry=arm64-1
    configuration=$broker
    if [ "$whose" = own ]; then
      acting_entry=arm64-2
      configuration=arm64-race-4200
    fi
    invocation "$CASE/temp/skip-count" "$configuration" 1
    run_step skips "$acting_entry"
    check "obsolete invocation fails the required current group" "$(is "$status" 1)"
    check "names the current invocation, entry and item" \
      "$(contains "$out" "::error::shard (arm64-2).s item skip-count-arm64-2-1.*lacks the invocation $current-0000")"
    no_act
  done

  for fault in missing malformed empty; do
    echo "case: $fault counted-configuration metadata fails both skip modes, not rows"
    copy=$(shard_owed_copy "metadata-$fault")
    metadata="$work/metadata-$fault/.github/ci/configurations.json"
    rm "$metadata"
    case $fault in
      missing) ;;
      malformed) printf '{\n' > "$metadata" ;;
      empty) jq 'del(.configurations[].database_skips)' "$repo/.github/ci/configurations.json" > "$metadata" ;;
    esac
    shard_owed=$copy
    for mode in skip-item skips; do
      new_case; skips_plan
      run_step "$mode" arm64-1
      check "$mode refuses $fault metadata" "$(is "$status" 1)"
      check "$mode names the failed counted-configuration read" \
        "$(contains "$out" '^::error::shard-owed.sh cannot read a nonempty counted-configuration set from .github/ci/configurations.json$')"
      no_act
    done
    new_case; rows_plan single; upload_rows x86-64-1
    run_step rows x86-64-1
    check "rows passes with $fault skip metadata" "$(is "$status" 0)"
    check "rows still compares all six legs" "$(contains "$out" 'the 6 shard legs read one selection of 6 rows')"
    acted rows-0000 x86-64-1
    shard_owed=$original_shard_owed
  done
}

counted_configurations_inventory
if [ "${1:-}" = counted-configurations ]; then
  summary "the declared counted configurations and obsolete-invocation controls"
  exit 0
fi

echo "case: an entry uploads first and another last; only the last acts"
new_case; rows_plan
job x86-64-1; job x86-64-2; job x86-64-3 queued
upload_rows x86-64-1
run_step rows x86-64-1
check "first exits 0" "$(is "$status" 0)"
check "names shard 3 and its running job" "$(contains "$out" 'e2e_full_shard_3.*shard (x86-64-2), in_progress')"
check "names shard 5 and its queued job" "$(contains "$out" 'e2e_full_shard_5.*shard (x86-64-3), queued')"
check "does not wait" "$(contains "$out" 'does not wait')"; no_act
upload_rows x86-64-2; upload_rows x86-64-3
run_step rows x86-64-3
check "last exits 0" "$(is "$status" 0)"
check "all six compare" "$(contains "$out" 'the 6 shard legs read one selection of 6 rows')"
acted rows-0000 x86-64-3
check "jobs and artifact reads plus downloads" "$(is "$(wc -l < "$CASE/gh.calls")" 8)"
mapfile -t calls < "$CASE/gh.calls"
check "jobs read first" "$(contains "${calls[0]}" 'attempts/1/jobs?per_page=30 --jq')"
check "artifacts read second" "$(contains "${calls[1]}" '/runs/41/artifacts?per_page=100 --jq')"

echo "case: every list is uploaded while sibling jobs still run; compare without waiting"
new_case; rows_plan; all_rows; audit=true
run_step rows x86-64-1
check "passes while jobs run" "$(is "$status" 0)"; acted rows-0000 x86-64-1
check "audit config is forwarded" "$(contains "$(<"$CASE/bazel.calls")" '^run --config=ci --config=audit //packages/dispatch:e2e_leg_rows -- .* shard-1 shard-2 shard-3 shard-4 shard-5 shard-6$')"
check "own lists came from upload, not local results" "$(contains "$out" 'its two row lists are in this job.s upload')"

echo "case: P2's plant keeps the total but runs A twice and B on none"
new_case; rows_plan
jq -r '.ran["1"][]' "$data/rows.json" > "$CASE/rows/shard-2.ran.jsonl"
all_rows; run_step rows x86-64-1
check "plant fails" "$(is "$status" 1)"
check "A names both targets" "$(contains "$out" 'more than one leg: .*first.spec.ts.*row A (on shard-1, shard-2)')"
check "B is named as run on none" "$(contains "$out" 'ran on no leg: .*second.spec.ts.*row B')"
acted rows-0000 x86-64-1

echo "case: the 2026-11-22 reporter leaves the selection's last file on no leg"
new_case; rows_plan; : > "$CASE/rows/shard-6.ran.jsonl"
all_rows; run_step rows x86-64-1
check "plant fails naming last file" "$(is "$status" 1)"
check "last file is not run" "$(contains "$out" 'ran on no leg: .*last.spec.ts.*row F')"

echo "case: a row one target ran twice is not collapsed into a set"
new_case; rows_plan
cat "$CASE/rows/shard-2.ran.jsonl" >> "$CASE/rows/shard-1.ran.jsonl"
: > "$CASE/rows/shard-2.ran.jsonl"
cat "$CASE/rows/shard-1.ran.jsonl" > "$CASE/twice"
cat "$CASE/twice" >> "$CASE/rows/shard-1.ran.jsonl"
all_rows; run_step rows x86-64-1
check "one-target repeats fail" "$(is "$status" 1)"
check "repeat names its target and rows" "$(contains "$out" 'more than once on one leg: .*first.spec.ts.*on shard-1')"

echo "case: an absent own list fails a cached passing target even though local lists are whole, after the whole wait schedule"
new_case; rows_plan; job x86-64-2; job x86-64-3
run_step rows x86-64-1
check "fails own absent upload" "$(is "$status" 1)"
check "the waits are the schedule" "$(is "$(sleeps)" '2 4 8 16 30')"
check "reads the run's artifacts six times" "$(is "$(artifact_reads)" 6)"
check "one line for each wait" \
  "$(is "$(grep -c "^the run does not list browser-rows-x86-64-1-1 yet; reading the run's artifacts again in [0-9]* s (read [2-6] of 6)$" <<<"$out" || true)" 5)"
check "the last names 30 s and read 6 of 6" "$(contains "$out" 'again in 30 s (read 6 of 6)$')"
check "names passed target, the attempt's upload, the reads and the wait" \
  "$(contains "$out" '::error:://packages/dispatch:e2e_full_shard_1 passed (PASSED.*: the run lists no browser-rows-x86-64-1-1 after 6 reads over 60 s\. A target')"
no_act

echo "case: an absent own list whose target failed leaves the result to that target, with no wait"
new_case; rows_plan
jq -c '.testSummary.overallStatus = "FAILED"' \
  "$CASE/temp/bazel-results/x86-64-browser-full-0000/bep.json" > "$CASE/bep.failed"
mv "$CASE/bep.failed" "$CASE/temp/bazel-results/x86-64-browser-full-0000/bep.json"
job x86-64-2; job x86-64-3
run_step rows x86-64-1
check "exits 0" "$(is "$status" 0)"
check "no wait" "$(is "$(test -e "$CASE/sleep.calls" && echo yes || echo no)" no)"
check "one read of the run's artifacts" "$(is "$(artifact_reads)" 1)"
check "names missing target and the unlisted upload" \
  "$(contains "$out" "^::notice::the row lists of //packages/dispatch:e2e_full_shard_1 cannot be read from this job's upload (the run lists no browser-rows-x86-64-1-1), and the target did not pass (FAILED)")"
check "target decides" "$(contains "$out" 'its own result decides the run')"; no_act

echo "case: a carried job completed success without its lists (S16)"
new_case; rows_plan
job x86-64-2 completed success; job x86-64-3 queued; upload_rows x86-64-1
run_step rows x86-64-1
check "fails success without lists" "$(is "$status" 1)"
check "names successful job and missing target" "$(contains "$out" '::error::shard (x86-64-2) completed.*success without.*e2e_full_shard_3')"
check "also names still queued target" "$(contains "$out" 'e2e_full_shard_5.*queued')"; no_act

echo "case: a sibling ended otherwise without lists; its own result decides"
new_case; rows_plan
job x86-64-2 completed failure; job x86-64-3 completed cancelled; upload_rows x86-64-1
run_step rows x86-64-1
check "exits 0" "$(is "$status" 0)"
check "names failure" "$(contains "$out" '::notice::shard (x86-64-2).*failure.*own result decides')"; no_act

echo "case: two entries see the final upload together and compare identical uploaded lists"
new_case; rows_plan
jq -r '.ran["1"][]' "$data/rows.json" > "$CASE/rows/shard-2.ran.jsonl"
all_rows; run_step rows x86-64-1
first_status=$status
cp -R "$CASE/compared" "$CASE/first-compared"
rm "$CASE/bazel.calls" "$CASE/collect.calls"
run_step rows x86-64-3
check "both fail the same plant" "$(is "$first_status:$status" 1:1)"
check "both compare the same bytes" "$(diff -qr "$CASE/first-compared" "$CASE/compared" > /dev/null && echo true || echo false)"
acted rows-0000 x86-64-3

echo "case: one entry holds all six; downloads only its own upload and compares"
new_case; rows_plan single; upload_rows x86-64-1
artifact browser-rows-x86-64-99-1
run_step rows x86-64-1
check "passes" "$(is "$status" 0)"; acted rows-0000 x86-64-1
check "only its own artifact downloaded" "$(is "$(grep -c '/actions/artifacts/.*/zip' "$CASE/gh.calls")" 1)"
check "own artifact by id" "$(contains "$(<"$CASE/gh.calls")" '/actions/artifacts/201/zip')"

echo "case: the single entry's upload omits shard 5 despite whole local results"
new_case; rows_plan single; upload_rows x86-64-1
rm "$CASE/uploads/$upload_id/d000005/test.outputs/rows/shard-5."*
run_step rows x86-64-1
check "fails upload omission" "$(is "$status" 1)"
check "names shard 5's own missing lists" "$(contains "$out" '::error:://packages/dispatch:e2e_full_shard_5 passed.*shard-5.selection.jsonl.*shard-5.ran.jsonl.*browser-rows-x86-64-1-1')"; no_act

echo "case: a listed entry artifact lacks a passing target's lists; not seen by others"
new_case; rows_plan; all_rows
rm "$CASE/uploads/$upload_id/d000005/test.outputs/rows/shard-5."*
run_step rows x86-64-1
check "other entry leaves target unseen" "$(is "$status" 0)"
check "names omitted target and its running job" "$(contains "$out" 'e2e_full_shard_5.*no shard-5.selection.jsonl.*shard (x86-64-3), in_progress')"; no_act
run_step rows x86-64-3
check "own entry fails omission" "$(is "$status" 1)"
check "own entry names target" "$(contains "$out" '::error:://packages/dispatch:e2e_full_shard_5 passed')"

echo "case: a re-run job's old artifact is not seen; a carried job's old artifact is seen"
new_case; rows_plan; attempt=2
job x86-64-2 in_progress '' 2026-12-02T10:00:00Z
job x86-64-3 completed success 2026-12-01T10:00:00Z
upload_rows x86-64-1 2 2026-12-02T10:10:00Z
upload_rows x86-64-2 1
upload_rows x86-64-3 1
run_step rows x86-64-1
check "rerun waits on no job" "$(is "$status" 0)"
check "new run's old lists unseen" "$(contains "$out" 'Not seen: .*e2e_full_shard_3')"
check "carried targets not reported missing" "$(is "$(contains "$out" 'Not seen: .*e2e_full_shard_5')" false)"
# The positive and negative checks below distinguish carried from re-run, not just no invocation.
check "carried artifact downloaded" "$(contains "$(<"$CASE/gh.calls")" '/actions/artifacts/203/zip')"
check "rerun artifact not downloaded" "$(is "$(grep -c '/actions/artifacts/202/zip' "$CASE/gh.calls" || true)" 0)"; no_act
upload_rows x86-64-2 2 2026-12-02T10:10:00Z
run_step rows x86-64-1
check "new upload permits action with carried lists" "$(is "$status" 0)"
check "uses carried attempt" "$(contains "$out" 'browser-rows-x86-64-3-1 (id 203, attempt 1)')"; acted rows-0000 x86-64-1

echo "case: highest attempt wins before highest id; highest id breaks same-attempt ties"
new_case; rows_plan; attempt=2
job x86-64-2 completed success; job x86-64-3 completed success
upload_rows x86-64-1 2; upload_rows x86-64-2 2; upload_rows x86-64-3 2
upload_rows x86-64-2 1
jq -r '.ran["1"][]' "$data/rows.json" > "$CASE/uploads/$upload_id/d000003/test.outputs/rows/shard-3.ran.jsonl"
upload_rows x86-64-2 2
run_step rows x86-64-1
check "takes newest correct copy" "$(is "$status" 0)"
check "same-attempt highest id chosen" "$(contains "$out" 'browser-rows-x86-64-2-2 (id 205, attempt 2)')"

echo "case: an owed job absent from the jobs list is a failed read"
new_case; rows_plan; upload_rows x86-64-1; job x86-64-2
run_step rows x86-64-1
check "missing job fails" "$(is "$status" 1)"
check "names absent job" "$(contains "$out" '::error::shard (x86-64-3).*holds no job of that name')"; no_act

echo "case: a directory in a list's place reaches the real CLI and is named"
new_case; rows_plan; all_rows
path="$CASE/uploads/$upload_id/d000005/test.outputs/rows/shard-5.ran.jsonl"
rm "$path"; mkdir "$path"
run_step rows x86-64-1
check "unreadable list fails" "$(is "$status" 1)"
check "CLI names directory list" "$(contains "$out" 'shard-5 could not read row list .*shard-5.ran.jsonl')"

echo "case: an entry with no full-lane target and an empty owed set make no read"
new_case; rows_plan; run_step rows x86-64-4
check "entry owes none" "$(is "$status" 0)"
check "entry is named" "$(contains "$out" 'shard (x86-64-4) holds no full-lane shard target')"; no_act
check "no GitHub call" "$(is "$(test -e "$CASE/gh.calls" && echo yes || echo no)" no)"
new_case; group x86-64-1 x86-64 x86-64 '//packages/dispatch:another_test'; write_plan
run_step rows x86-64-1
check "empty owed set exits 0" "$(is "$status" 0)"
check "empty owed set says why" "$(contains "$out" 'no row lists are owed')"; no_act

echo "case: skip-item copies only each counted invocation this entry holds"
new_case; skips_plan
for c in arm64-envoy arm64-race-3000 arm64-other rows driver; do
  invocation "$CASE/temp/bazel-results" "$c" 1
done
run_step skip-item arm64-2
check "skip-item passes" "$(is "$status" 0)"
check "only counted directories copied" "$(is "$(find "$CASE/temp/skip-count" -mindepth 1 -maxdepth 1 -printf '%f\n' | sort | paste -sd ' ')" 'arm64-envoy-0000 arm64-race-3000-0000')"
check "copies whole stored outputs" "$(is "$(cat "$CASE/temp/skip-count/arm64-envoy-0000/testlogs/d000001/test.outputs/stored")" stored-output)"; no_act

echo "case: arm64 entry with no counted group owes, copies, and counts nothing"
new_case; skips_plan; invocation "$CASE/temp/bazel-results" arm64-envoy 1
run_step skip-item arm64-3
check "skip-item exits 0" "$(is "$status" 0)"
check "no copied item" "$(is "$(find "$CASE/temp/skip-count" -mindepth 1 | wc -l)" 0)"
run_step skips arm64-3
check "skips exits 0" "$(is "$status" 0)"
check "names no counted group" "$(contains "$out" 'shard (arm64-3) holds no group of a counted configuration')"
check "makes no GitHub call" "$(is "$(test -e "$CASE/gh.calls" && echo yes || echo no)" no)"; no_act

echo "case: skip count sees fewer than every arm64 item and never invokes Bazel"
new_case; skips_plan; skip_local arm64-1; upload_skips arm64-1; job arm64-2 queued
run_step skips arm64-1
check "exits 0" "$(is "$status" 0)"
check "names missing item and state" "$(contains "$out" 'skip-count-arm64-2-<attempt>.*shard (arm64-2), queued')"; no_act

for stored in counted stored; do
  echo "case: $stored skip propagates report-skips' lines and failure with every newest item"
  new_case; skips_plan; attempt=2; audit=true
  skip_local arm64-1; upload_skips arm64-1 2
  job arm64-2 completed success; upload_skips arm64-2 1
  printf 'SKIP packages/envoy/internal/cipher Test_%s_skip\ndatabase_skips=1\n::error::bazel-shards report-skips: envoy-go (arm64-envoy): database-skips.sh refused the count (exit 1)\n' "$stored" > "$CASE/report-lines"
  echo 1 > "$CASE/report-status"
  run_step skips arm64-1
  check "propagates failure" "$(is "$status" 1)"
  check "prints named skip" "$(contains "$out" "SKIP packages/envoy/internal/cipher Test_${stored}_skip")"
  check "prints count" "$(contains "$out" 'database_skips=1')"; acted skips-0000 arm64-1
  check "new own and carried item layouts" "$(contains "$(<"$CASE/results-layout")" '^bazel-results-shard-arm64-1-2/arm64-envoy-0000$')"
  check "carried item's own origin attempt" "$(contains "$(<"$CASE/results-layout")" '^bazel-results-shard-arm64-2-1/arm64-race-3000-0000$')"
  check "stored outputs handed to report" "$(is "$(cat "$CASE/reported/bazel-results-shard-arm64-2-1/arm64-envoy-0000/testlogs/d000001/test.outputs/stored")" stored-output)"
  check "$stored skip report forwards --config=audit before the target" \
    "$(contains "$(<"$CASE/bazel.calls")" '^run .* --config=audit .*//tools/bazelci/cmd/bazel-shards -- report-skips ')"
  check "$stored skip report forwards --plan" \
    "$(has_text "$(<"$CASE/bazel.calls")" " --plan $CASE/temp/shard-plan/shard-plan.json ")"
  check "$stored skip report forwards checkout --configurations" \
    "$(has_text "$(<"$CASE/bazel.calls")" ' --configurations .github/ci/configurations.json ')"
  check "$stored skip report forwards --workflow" \
    "$(has_text "$(<"$CASE/bazel.calls")" ' --workflow .github/workflows/ci.yaml ')"
  check "$stored skip report forwards the --results directory" \
    "$(contains "$(<"$CASE/bazel.calls")" " --results $CASE/temp/[^ ]*/results ")"
  check "$stored skip report forwards --event-name merge_group" \
    "$(contains "$(<"$CASE/bazel.calls")" ' --event-name merge_group\( \|$\)')"
  check "$stored skip report omits --replaces-plan without staged family sources" \
    "$(is "$(contains "$(<"$CASE/bazel.calls")" ' --replaces-plan\( \|$\)')" false)"
  check "$stored skip report omits --replaces-run without staged family sources" \
    "$(is "$(contains "$(<"$CASE/bazel.calls")" ' --replaces-run\( \|$\)')" false)"
  check "$stored skip report omits --source without staged family sources" \
    "$(is "$(contains "$(<"$CASE/bazel.calls")" ' --source\( \|$\)')" false)"
  check "$stored skip report omits empty --dispatch-mode" \
    "$(is "$(contains "$(<"$CASE/bazel.calls")" ' --dispatch-mode\( \|$\)')" false)"
  check "$stored skip report omits empty --requested-job" \
    "$(is "$(contains "$(<"$CASE/bazel.calls")" ' --requested-job\( \|$\)')" false)"
done

echo "case: a replacement run's skip count forwards its family and dispatch context"
new_case; skips_plan; skip_local arm64-1; upload_skips arm64-1
job arm64-2; upload_skips arm64-2
mkdir -p "$CASE/temp/family" "$CASE/temp/replaced"
printf '%s\n' 40 43 42 > "$CASE/temp/family/sources"
cp "$CASE/temp/shard-plan/shard-plan.json" "$CASE/temp/replaced/shard-plan.json"
replaces_run=40
dispatch_mode=replacement
requested_job=shard:arm64-1
run_step skips arm64-1
check "replacement skip count passes" "$(is "$status" 0)"
acted skips-0000 arm64-1
check "replacement skip report forwards --replaces-plan" \
  "$(has_text "$(<"$CASE/bazel.calls")" " --replaces-plan $CASE/temp/replaced/shard-plan.json ")"
check "replacement skip report forwards --replaces-run 40" \
  "$(contains "$(<"$CASE/bazel.calls")" ' --replaces-run 40\( \|$\)')"
check "replacement skip report forwards --source 40" \
  "$(contains "$(<"$CASE/bazel.calls")" ' --source 40\( \|$\)')"
check "replacement skip report forwards --source 43" \
  "$(contains "$(<"$CASE/bazel.calls")" ' --source 43\( \|$\)')"
check "replacement skip report forwards --source 42" \
  "$(contains "$(<"$CASE/bazel.calls")" ' --source 42\( \|$\)')"
check "replacement skip report keeps --source file order" \
  "$(contains "$(<"$CASE/bazel.calls")" ' --source 40 --source 43 --source 42\( \|$\)')"
check "replacement skip report forwards --dispatch-mode replacement" \
  "$(contains "$(<"$CASE/bazel.calls")" ' --dispatch-mode replacement\( \|$\)')"
check "replacement skip report forwards --requested-job shard:arm64-1" \
  "$(contains "$(<"$CASE/bazel.calls")" ' --requested-job shard:arm64-1\( \|$\)')"
check "replacement skip report forwards --event-name workflow_dispatch" \
  "$(contains "$(<"$CASE/bazel.calls")" ' --event-name workflow_dispatch\( \|$\)')"

echo "case: successful own entry without its skip-count upload fails by name after the whole wait schedule"
new_case; skips_plan; job arm64-2
run_step skips arm64-1
check "absent own item fails" "$(is "$status" 1)"
check "the waits are the schedule, over six reads" "$(is "$(sleeps):$(artifact_reads)" '2 4 8 16 30:6')"
check "names own item, the reads and the wait" \
  "$(contains "$out" '^::error::shard (arm64-1) ran its configuration groups with the outcome success, and the run lists no skip-count-arm64-1-1 after 6 reads over 60 s: skip-count-arm64-1-1 is the item')"; no_act
outcome=failure
run_step skips arm64-1
check "failed entry only notices own absence" "$(is "$status" 0)"
check "names own result" "$(contains "$out" '::notice::.*skip-count-arm64-1-1.*own result decides')"; no_act

for whose in own other; do
  echo "case: $whose uploaded skip item lacks an owed invocation; fails before report-skips"
  new_case; skips_plan
  job arm64-1; upload_skips arm64-1
  job arm64-2; upload_skips arm64-2
  missing_entry=arm64-2; missing_invocation=arm64-race-3000-0000
  if [ "$whose" = own ]; then
    acting_entry=arm64-2
    skip_local "$acting_entry"
    rm -rf "$CASE/temp/skip-count/$missing_invocation"
  else
    acting_entry=arm64-1
    skip_local "$acting_entry"
    rm -rf "$CASE/uploads/$upload_id/$missing_invocation"
  fi
  run_step skips "$acting_entry"
  check "fails incomplete item" "$(is "$status" 1)"
  check "names entry, item and invocation" "$(contains "$out" "::error::shard ($missing_entry).s item skip-count-$missing_entry-1.*lacks the invocation $missing_invocation")"; no_act
done

echo "case: skip count re-run does not accept old results of a job that ran again"
new_case; skips_plan; attempt=2
skip_local arm64-1; upload_skips arm64-1 2
job arm64-2 in_progress '' 2026-12-02T10:00:00Z
upload_skips arm64-2 1
run_step skips arm64-1
check "does not act on stale skip item" "$(is "$status" 0)"
check "names unseen re-run item" "$(contains "$out" 'skip-count-arm64-2-<attempt>.*in_progress')"; no_act
upload_skips arm64-2 2 2026-12-02T10:10:00Z
run_step skips arm64-1
check "new attempt lets it act" "$(is "$status" 0)"; acted skips-0000 arm64-1
check "new attempt placed" "$(contains "$(<"$CASE/results-layout")" '^bazel-results-shard-arm64-2-2/arm64-envoy-0000$')"

echo "case: a successful carried skip job without its item fails S16"
new_case; skips_plan; skip_local arm64-1; upload_skips arm64-1
job arm64-2 completed success
run_step skips arm64-1
check "S16 applies to skips too" "$(is "$status" 1)"
check "names successful job and item" "$(contains "$out" '::error::shard (arm64-2).*success without.*skip-count-arm64-2-<attempt>')"; no_act

for fault in outside selection; do
  echo "case: the gate names a row fault from $fault instead of counting rows"
  new_case; rows_plan
  if [ "$fault" = outside ]; then
    echo '["chromium","outside.spec.ts","outside"]' >> "$CASE/rows/shard-2.ran.jsonl"
    expected_fault='selection does not hold: .*outside.spec.ts'
  else
    echo '["chromium","other.spec.ts","other"]' >> "$CASE/rows/shard-2.selection.jsonl"
    expected_fault='shard-2 read a selection of 7 rows.*different selections.*other.spec.ts'
  fi
  all_rows; run_step rows x86-64-1
  check "row fault fails by name" "$(is "$status" 1)"
  check "real CLI names fault" "$(contains "$out" "$expected_fault")"
  acted rows-0000 x86-64-1
done

echo "case: a FLAKY target still owes its own lists"
new_case; rows_plan
jq -c '.testSummary.overallStatus = "FLAKY"' \
  "$CASE/temp/bazel-results/x86-64-browser-full-0000/bep.json" > "$CASE/bep.flaky"
mv "$CASE/bep.flaky" "$CASE/temp/bazel-results/x86-64-browser-full-0000/bep.json"
run_step rows x86-64-1
check "flaky pass fails absent upload" "$(is "$status" 1)"
check "names FLAKY target" "$(contains "$out" '::error:://packages/dispatch:e2e_full_shard_1 passed (FLAKY')"
no_act

echo "case: empty skip owed set exits without reading or counting"
new_case; group arm64-1 arm64 arm64-other '//packages/envoy:other_test'; write_plan
run_step skips arm64-1
check "empty skips exit 0" "$(is "$status" 0)"
check "no skip count owed" "$(contains "$out" 'no skip count is owed')"
check "no GitHub call" "$(is "$(test -e "$CASE/gh.calls" && echo yes || echo no)" no)"
no_act

echo "case: two arm64 entries that see the full set both report the same results"
new_case; skips_plan; skip_local arm64-1
job arm64-1; job arm64-2
upload_skips arm64-1; upload_skips arm64-2
run_step skips arm64-1
check "first count passes" "$(is "$status" 0)"
cp -R "$CASE/reported" "$CASE/first-reported"
rm "$CASE/bazel.calls" "$CASE/collect.calls"
skip_local arm64-2
run_step skips arm64-2
check "second count passes" "$(is "$status" 0)"
check "both read the same results" "$(diff -qr "$CASE/first-reported" "$CASE/reported" >/dev/null && echo true || echo false)"
acted skips-0000 arm64-2

echo "case: skip result directory names come from item origins, not upload attempts"
new_case; skips_plan; skip_local arm64-1; upload_skips arm64-1
job arm64-2; upload_skips arm64-2
invocation "$CASE/uploads/$upload_id" arm64-envoy 3
invocation "$CASE/uploads/$upload_id" arm64-race-3000 3
run_step skips arm64-1
check "item placed using origin" "$(is "$status" 0)"
check "origin attempt determines directory" "$(contains "$(<"$CASE/results-layout")" '^bazel-results-shard-arm64-2-3/arm64-envoy-0000$')"

echo "case: failed collect fails a passing comparison and bazel failure keeps its own status"
new_case; rows_plan single; upload_rows x86-64-1; echo 9 > "$CASE/collect-status"
run_step rows x86-64-1
check "collect fails step" "$(is "$status" 9)"
check "names failed collect" "$(contains "$out" '::error::the collect.*rows-0000.*exit 9')"
new_case; skips_plan; skip_local arm64-1; upload_skips arm64-1
job arm64-2; upload_skips arm64-2
echo 9 > "$CASE/collect-status"; echo 7 > "$CASE/report-status"
run_step skips arm64-1
check "Bazel status wins when collect also fails" "$(is "$status" 7)"
acted skips-0000 arm64-1

echo "case: a refused jobs read fails and never reads artifacts or invokes Bazel"
new_case; rows_plan; touch "$CASE/refuse-jobs"
run_step rows x86-64-1
check "refused read fails" "$(is "$status" 1)"
check "names refused jobs read" "$(contains "$out" '::error::GitHub refused this attempt.s jobs')"
check "no artifacts read" "$(is "$(grep -c '/runs/41/artifacts' "$CASE/gh.calls" || true)" 0)"; no_act

echo "case: six one-target entries, each uploading its lists flat: only the last complete upload compares all six"
new_case; rows_plan six
for n in {1..6}; do job "x86-64-$n"; done
early=0
for n in {1..5}; do
  upload_rows "x86-64-$n"
  run_step rows "x86-64-$n"
  [ "$status" -ne 0 ] || early=$((early + 1))
done
check "the first five steps pass, each seeing an owed upload not yet made" "$(is "$early" 5)"
no_act
upload_rows x86-64-6
check "a one-target upload holds its lists at its root" "$(is "$(ls "$CASE/uploads/$upload_id" | paste -sd ' ')" 'shard-6.ran.jsonl shard-6.selection.jsonl')"
run_step rows x86-64-6
check "the last passes" "$(is "$status" 0)"
check "and compares the six legs' lists" "$(contains "$out" 'the 6 shard legs read one selection of 6 rows')"
check "over shard-1 to shard-6" "$(contains "$(<"$CASE/bazel.calls")" ' shard-1 shard-2 shard-3 shard-4 shard-5 shard-6$')"
acted rows-0000 x86-64-6

echo "case: a replacement of one lost entry compares all six lists: its own upload and the replaced run's"
family_case x86-64-2
family_rows 40 x86-64-1; family_rows 40 x86-64-3
# The lost entry's partial upload in run 40, whose shard 3 ran the wrong rows: this run's own
# upload holds its entry's lists, never the replaced run's.
family_rows 40 x86-64-2
jq -r '.ran["1"][]' "$data/rows.json" > "$CASE/uploads/$upload_id/d000003/test.outputs/rows/shard-3.ran.jsonl"
run_step rows x86-64-2
check "passes" "$(is "$status" 0)"
check "names run 40's plan as the owed set" "$(contains "$out" "^the owed set is run 40's: its plan's 3 entries")"
check "and compares all six legs" "$(contains "$out" 'the 6 shard legs read one selection of 6 rows')"
check "shard 1 and 2 from run 40" "$(provenance x86-64-1 "run 40's browser-rows-x86-64-1-1 (attempt 1)")"
check "shard 3 and 4 from this run's own upload" "$(provenance x86-64-2 "this run's browser-rows-x86-64-2-1 (id [0-9]*, attempt 1)")"
check "shard 5 and 6 from run 40" "$(provenance x86-64-3 "run 40's browser-rows-x86-64-3-1 (attempt 1)")"
acted rows-0000 x86-64-2

echo "case: a replacement whose own upload lacks its passing targets' lists fails, though run 40 holds them"
family_case x86-64-2
family_rows 40 x86-64-1; family_rows 40 x86-64-2; family_rows 40 x86-64-3
jq -c 'select(.name | startswith("browser-rows-") | not)' "$CASE/artifacts.jsonl" > "$CASE/own-artifacts"
mv "$CASE/own-artifacts" "$CASE/artifacts.jsonl"
run_step rows x86-64-2
check "fails" "$(is "$status" 1)"
check "names its own passed target and upload" "$(contains "$out" '::error:://packages/dispatch:e2e_full_shard_3 passed .*browser-rows-x86-64-2-1')"
no_act

echo "case: two lost entries, each replaced: the first replacement does not act, the last compares all six"
family_case x86-64-2
family_rows 40 x86-64-1
replacement 43 x86-64-3
run_step rows x86-64-2
check "the first exits 0" "$(is "$status" 0)"
check "names shard 5, held complete by no run of the family" \
  "$(contains "$out" 'e2e_full_shard_5 (no run of the family holds them complete: run 43 lists no browser-rows-x86-64-3-<attempt>; run 40 lists no browser-rows-x86-64-3-<attempt>)')"
no_act
family_rows 43 x86-64-3
run_step rows x86-64-2
check "after run 43's upload it passes" "$(is "$status" 0)"
check "and compares all six legs" "$(contains "$out" 'the 6 shard legs read one selection of 6 rows')"
check "shard 5 and 6 from run 43" "$(provenance x86-64-3 "run 43's browser-rows-x86-64-3-1 (attempt 1)")"
acted rows-0000 x86-64-2

echo "case: all six lists lost together, the three entries each replaced: no list comes from the replaced run"
family_case x86-64-2
replacement 42 x86-64-1; family_rows 42 x86-64-1
replacement 43 x86-64-3; family_rows 43 x86-64-3
run_step rows x86-64-2
check "passes" "$(is "$status" 0)"
check "compares all six legs" "$(contains "$out" 'the 6 shard legs read one selection of 6 rows')"
check "shard 1 and 2 from run 42" "$(provenance x86-64-1 "run 42's browser-rows-x86-64-1-1 (attempt 1)")"
check "shard 5 and 6 from run 43" "$(provenance x86-64-3 "run 43's browser-rows-x86-64-3-1 (attempt 1)")"
check "and nothing from run 40" "$(is "$(contains "$out" "^shard (.*): run 40's")" false)"
acted rows-0000 x86-64-2

echo "case: an entry's newest complete source: a newer complete one wins, an incomplete newer one is none"
family_case x86-64-2
family_rows 40 x86-64-1; family_rows 40 x86-64-3
replacement 43 x86-64-3; family_rows 43 x86-64-3
run_step rows x86-64-2
check "the newer complete run 43 is shard 5 and 6's source" "$(provenance x86-64-3 "run 43's browser-rows-x86-64-3-1 (attempt 1)")"
acted rows-0000 x86-64-2
family_case x86-64-2
family_rows 40 x86-64-1; family_rows 40 x86-64-3
replacement 43 x86-64-3; family_rows 43 x86-64-3 1; family_rows 43 x86-64-3 2
rm "$CASE/uploads/$upload_id/d000005/test.outputs/rows/shard-5."*
run_step rows x86-64-2
check "run 43's newest attempt lacks shard 5: run 40 is the source" "$(provenance x86-64-3 "run 40's browser-rows-x86-64-3-1 (attempt 1)")"
acted rows-0000 x86-64-2
family_case x86-64-2
family_rows 40 x86-64-1
replacement 43 x86-64-3; family_rows 43 x86-64-3
rm "$CASE/uploads/$upload_id/d000005/test.outputs/rows/shard-5."*
run_step rows x86-64-2
check "with run 40's lost too, it exits 0" "$(is "$status" 0)"
check "naming what the incomplete replacement holds" \
  "$(contains "$out" "e2e_full_shard_5 (no run of the family holds them complete: run 43's browser-rows-x86-64-3-1 holds no shard-5.selection.jsonl, no shard-5.ran.jsonl; run 40 lists")"
no_act

echo "case: a wrong head: a run named for another head is no source, and a replaced plan of another head fails"
family_case x86-64-2
family_rows 40 x86-64-1
replacement 44 x86-64-3 "CI replacement: run 40, work shard:x86-64-3, attempt 1, head 0000000000000000000000000000000000000003"
family_rows 44 x86-64-3
run_step rows x86-64-2
check "exits 0 with shard 5 not seen" "$(is "$status:$(contains "$out" 'Not seen: .*e2e_full_shard_5')" 0:true)"
check "run 44's artifacts never read" "$(is "$(grep -c 'actions/runs/44/artifacts' "$CASE/gh.calls" || true)" 0)"
no_act
family_case x86-64-2
family_rows 40 x86-64-1; family_rows 40 x86-64-3
jq '.head = "0000000000000000000000000000000000000003"' "$CASE/uploads/$replaced_plan_upload/shard-plan.json" > "$CASE/other-head.json"
mv "$CASE/other-head.json" "$CASE/uploads/$replaced_plan_upload/shard-plan.json"
run_step rows x86-64-2
check "a replaced plan of another head fails" "$(is "$status" 1)"
check "naming run 40's plan" "$(contains "$out" "::error::run 40, which this run replaces, holds no shard plan of this run's head")"
no_act

echo "case: an unrelated run is no source: a replacement of another run, and one an App dispatched"
family_case x86-64-2
family_rows 40 x86-64-1
replacement 45 x86-64-3 "CI replacement: run 39, work shard:x86-64-3, attempt 1, head $head"
family_rows 45 x86-64-3
run_object 46 workflow_dispatch "CI replacement: run 40, work shard:x86-64-3, attempt 1, head $head" 'legion-implementer[bot]'
family_rows 46 x86-64-3
run_step rows x86-64-2
check "exits 0 with shard 5 not seen" "$(is "$status:$(contains "$out" 'Not seen: .*e2e_full_shard_5')" 0:true)"
check "neither run's artifacts read" "$(is "$(grep -c 'actions/runs/4[56]/artifacts' "$CASE/gh.calls" || true)" 0)"
no_act

echo "case: a replacement whose entry is no entry of the replaced plan's fails"
family_case x86-64-2
family_rows 40 x86-64-1; family_rows 40 x86-64-3
echo '//packages/dispatch:e2e_full_shard_3' > "$CASE/uploads/$replaced_plan_upload/shard-plan-labels/x86-64-2/x86-64-browser-full.txt"
run_step rows x86-64-2
check "fails" "$(is "$status" 1)"
check "names both plans' targets" "$(contains "$out" "::error::this run's plan gives shard (x86-64-2) the full-lane targets 3 4, and run 40's plan gives it 3")"
no_act

echo "case: the run lists this job's upload only from its second read: the step waits once, then acts as with no lag"
# The run's artifacts list can lag a finished upload (run 48046054569's job 147414116684, the
# header's "Its own items first"). Negative control: a copy with no waits, which reads the list
# once, as the step did before the wait, and fails the target that passed.
# lag_once <script>: every entry uploads its lists, and x86-64-1's step runs <script> while the
# run's artifacts list shows x86-64-1's upload only from its second read; its targets passed.
lag_once() {
  new_case; rows_plan; all_rows
  lag browser-rows-x86-64-1-1 2
  shard_owed=$1 run_step rows x86-64-1
}
# lag_once_held: whether a run of lag_once holds: it exits 0 after one wait of 2 s and two reads of
# the run's artifacts, with its own lists from its upload, and compares all six legs.
lag_once_held() {
  all_true "$(is "$status" 0)" "$(is "$(sleeps)" 2)" "$(is "$(artifact_reads)" 2)" \
    "$(contains "$out" 'e2e_full_shard_1: its two row lists are in this job.s upload, browser-rows-x86-64-1-1$')" \
    "$(contains "$out" 'the 6 shard legs read one selection of 6 rows')"
}
lag_once "$shard_owed"
lag_held=$(lag_once_held)
check "exits 0" "$(is "$status" 0)"
check "waits once, 2 s" "$(is "$(sleeps)" 2)"
check "names the item, the wait and the read" \
  "$(contains "$out" "^the run does not list browser-rows-x86-64-1-1 yet; reading the run's artifacts again in 2 s (read 2 of 6)$")"
check "reads the run's artifacts twice" "$(is "$(artifact_reads)" 2)"
check "finds its lists in its upload" "$(contains "$out" 'e2e_full_shard_1: its two row lists are in this job.s upload')"
check "and compares all six" "$(contains "$out" 'the 6 shard legs read one selection of 6 rows')"
acted rows-0000 x86-64-1
lagged_case=$CASE
lagged_status=$status
lagged_sources=$(grep '^shard (' <<<"$out" || true)
new_case; rows_plan; all_rows
run_step rows x86-64-1
check "with no lag: no wait and one read" "$(is "$(sleeps):$(artifact_reads)" :1)"
check "with no lag: the same exit status" "$(is "$status" "$lagged_status")"
check "with no lag: the same items" "$(is "$(grep '^shard (' <<<"$out" || true)" "$lagged_sources")"
check "with no lag: the same bytes compared" "$(diff -qr "$lagged_case/compared" "$CASE/compared" > /dev/null && echo true || echo false)"
acted rows-0000 x86-64-1
if copy=$(shard_owed_copy read-once 'own_waits=(2 4 8 16 30)' 'own_waits=()'); then
  lag_once "$copy"
  check "negative control: a copy that reads the run's artifacts once fails this case" \
    "$(held "$lag_held" "$(lag_once_held)")"
  check "negative control: on its one read it fails the target that passed, naming the unlisted upload" \
    "$(all_true "$(is "$status:$(sleeps):$(artifact_reads)" 1::1)" \
      "$(contains "$out" '::error:://packages/dispatch:e2e_full_shard_1 passed (PASSED.*: the run lists no browser-rows-x86-64-1-1\. A target')")"
  no_act
else
  check "shard_owed_copy found the wait's schedule in shard-owed.sh" false
fi

echo "case: two entries' uploads land within the lag: the last entry's second read lists both, and it compares both"
new_case; rows_plan; all_rows
lag browser-rows-x86-64-2-1 2; lag browser-rows-x86-64-3-1 2
run_step rows x86-64-3
check "exits 0" "$(is "$status" 0)"
check "waits once, naming its own upload" "$(all_true "$(is "$(sleeps)" 2)" \
  "$(contains "$out" "^the run does not list browser-rows-x86-64-3-1 yet; reading the run's artifacts again in 2 s (read 2 of 6)$")")"
check "reads the run's artifacts twice" "$(is "$(artifact_reads)" 2)"
check "its own lists from its upload" "$(provenance x86-64-3 'browser-rows-x86-64-3-1 (id 203, attempt 1)')"
check "the other entry's from the same second read" "$(provenance x86-64-2 'browser-rows-x86-64-2-1 (id 202, attempt 1)')"
check "and compares all six" "$(contains "$out" 'the 6 shard legs read one selection of 6 rows')"
acted rows-0000 x86-64-3

echo "case: skips: the run lists this job's item only from its second read, with RUN_OUTCOME success: the step waits once, then goes on"
new_case; skips_plan; skip_local arm64-1
job arm64-2; upload_skips arm64-1; upload_skips arm64-2
lag skip-count-arm64-1-1 2
run_step skips arm64-1
check "passes" "$(is "$status" 0)"
check "waits once, naming its item" "$(all_true "$(is "$(sleeps)" 2)" \
  "$(contains "$out" "^the run does not list skip-count-arm64-1-1 yet; reading the run's artifacts again in 2 s (read 2 of 6)$")")"
check "reads the run's artifacts twice" "$(is "$(artifact_reads)" 2)"
check "then finds its item" "$(contains "$out" '^shard (arm64-1): the run lists its skip count item, skip-count-arm64-1-1$')"
acted skips-0000 arm64-1
new_case; skips_plan; skip_local arm64-1
job arm64-2; upload_skips arm64-1; upload_skips arm64-2
lag skip-count-arm64-1-1 2
outcome=failure
run_step skips arm64-1
check "with RUN_OUTCOME failure: exits 0" "$(is "$status" 0)"
check "with RUN_OUTCOME failure: no wait and one read" "$(is "$(sleeps):$(artifact_reads)" :1)"
check "with RUN_OUTCOME failure: the notice" \
  "$(contains "$out" '^::notice::the run lists no skip-count-arm64-1-1, and shard (arm64-1) ran its configuration groups with the outcome failure')"
no_act

echo "case: two replacements' uploads land within the lag: the last reads its family once its own upload is listed, and compares all six"
# Negative control: a copy that reads the family before the wait for its own upload, whose family
# read then lacks the other replacement's lists, and which acts on none.
# lagged_replacements <script>: this run, 41, replays shard (x86-64-2) of run 40, which holds
# x86-64-1's lists, and run 43 replays x86-64-3. Run 41's own upload is listed from its second read
# of its artifacts, and run 43's lists from that read on; x86-64-2's step runs <script>.
lagged_replacements() {
  family_case x86-64-2
  family_rows 40 x86-64-1
  replacement 43 x86-64-3; family_rows 43 x86-64-3
  lag browser-rows-x86-64-2-1 2; lag browser-rows-x86-64-3-1 2 43
  shard_owed=$1 run_step rows x86-64-2
}
# lagged_replacements_held: whether a run of lagged_replacements holds: it exits 0 after one wait
# and two reads of this run's artifacts, takes shard 5 and 6 from run 43, and compares all six.
lagged_replacements_held() {
  all_true "$(is "$status" 0)" "$(is "$(sleeps)" 2)" "$(is "$(artifact_reads)" 2)" \
    "$(provenance x86-64-3 "run 43's browser-rows-x86-64-3-1 (attempt 1)")" \
    "$(contains "$out" 'the 6 shard legs read one selection of 6 rows')"
}
lagged_replacements "$shard_owed"
family_held=$(lagged_replacements_held)
check "exits 0" "$(is "$status" 0)"
check "waits once for its own upload" "$(all_true "$(is "$(sleeps)" 2)" \
  "$(contains "$out" "^the run does not list browser-rows-x86-64-2-1 yet; reading the run's artifacts again in 2 s (read 2 of 6)$")")"
check "reads this run's artifacts twice" "$(is "$(artifact_reads)" 2)"
own_second=$(grep -n '/runs/41/artifacts' "$CASE/gh.calls" | sed -n '2s/:.*//p' || true)
family_first=$(grep -n 'actions/runs/40' "$CASE/gh.calls" | sed -n '1s/:.*//p' || true)
check "reads the family only after its own second read" \
  "$([ -n "$own_second" ] && [ -n "$family_first" ] && [ "$family_first" -gt "$own_second" ] && echo true || echo false)"
check "shard 1 and 2 from run 40" "$(provenance x86-64-1 "run 40's browser-rows-x86-64-1-1 (attempt 1)")"
check "shard 3 and 4 from this run's own upload" "$(provenance x86-64-2 "this run's browser-rows-x86-64-2-1 (id [0-9]*, attempt 1)")"
check "shard 5 and 6 from run 43" "$(provenance x86-64-3 "run 43's browser-rows-x86-64-3-1 (attempt 1)")"
check "and compares all six legs" "$(contains "$out" 'the 6 shard legs read one selection of 6 rows')"
acted rows-0000 x86-64-2
if copy=$(shard_owed_copy family-first $'wait_for_own_item\n[ -z "$family" ] || read_family\n' \
    $'[ -z "$family" ] || read_family\nwait_for_own_item\n'); then
  lagged_replacements "$copy"
  check "negative control: a copy that reads the family before its own wait fails this case" \
    "$(held "$family_held" "$(lagged_replacements_held)")"
  check "negative control: its family read lacks run 43's lists, so it exits 0 and acts on none" \
    "$(all_true "$(is "$status" 0)" \
      "$(contains "$out" 'Not seen: .*e2e_full_shard_5 (no run of the family holds them complete: run 43 lists no browser-rows-x86-64-3-<attempt>')")"
  no_act
else
  check "shard_owed_copy found the own wait and the family read in shard-owed.sh" false
fi

summary "the shard entries' owed row lists and database skip items"
