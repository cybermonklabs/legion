#!/usr/bin/env bash
# Tests for `dispatch-browser-shard-record.sh`: the record a shard leg uploads is what a reader of
# a failed row, or of a reset that ran slow, has after the runner is gone. Each case lays down a
# $RUNNER_TEMP shaped as the browser step leaves it - a run directory with each stack's server logs
# under worker-<n>/log/ and its Postgres log at worker-<n>/postgres.log, and the file store's log
# beside it - runs the script over it and reads what the record directory holds and what the
# script printed.
#
# Record/restoration cases use files alone. The lifecycle companion at the end uses executable
# stand-ins and owned processes, never a browser, database, SeaweedFS or network call.
#
# Run from anywhere: .github/scripts/dispatch-browser-shard-record.test.sh
# CI runs it in ci-job-test.yaml.
set -euo pipefail
# Every fixture is built inside `dir=$(fixture …)`, and bash does not carry errexit into a
# command substitution on its own: without this, a directory that failed to build is used anyway
# and the case reports on whatever is there.
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
record_script="$script_dir/dispatch-browser-shard-record.sh"
outputs_script="$script_dir/dispatch-browser-shard-outputs.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# fixture <name>: an empty $RUNNER_TEMP for one case. Echoes its path. A repeated name is refused
# here rather than surfacing as one case reading another's files.
fixture() {
  local dir="$work/$1"
  if [ -e "$dir" ]; then
    echo "two cases named $1" >&2
    return 1
  fi
  mkdir -p "$dir"
  echo "$dir"
}

# run_record <dir>: runs the script with that $RUNNER_TEMP, setting `out` to its combined output
# and `status` to its exit code. Not a subshell, so both survive the call.
run_record() {
  set +e
  out=$(RUNNER_TEMP="$1" "$record_script" 2>&1)
  status=$?
  set -e
}

# A reset's last line in a stack's Postgres log, as e2e/reset.ts raises it at LOG.
reset_line() {
  echo "2026-11-28 21:34:$1.400 UTC [1529] LOG:  reset: people and sessions 1 ms; the block $2 ms"
}

# The copy of the reset block the server writes after a LOG line, as its `STATEMENT:`, where the
# login may not stop it (e2e/reset.ts): every line after the first starts with a tab, and one holds
# the source of the RAISE whose line `reset_line` writes.
statement_copy() {
  printf '%s\n' \
    "2026-11-28 21:34:$1.400 UTC [1529] STATEMENT:  DO \$\$" \
    $'\t      DECLARE' \
    $'\t        RAISE LOG \'reset: people and sessions % ms; the block % ms\', round(1000 * extract(epoch FROM clock_timestamp() - phase_start)),' \
    $'\t          round(1000 * extract(epoch FROM clock_timestamp() - reset_start));' \
    $'\t      END' \
    $'\t    $$'
}

echo "case: a leg of two stacks keeps each stack's server logs and its Postgres log"
dir=$(fixture two-stacks)
run="$dir/dispatch-e2e-run-abc123"
mkdir -p "$run/worker-0/log" "$run/worker-1/log"
echo "worker-0 dispatch says" > "$run/worker-0/log/dispatch.log"
echo "worker-1 dispatch says" > "$run/worker-1/log/dispatch.log"
# Seven resets, in neither the order of their times nor the order their times have as text, so a
# sort that is not numeric, a sort keyed on anything but the block's time and a count of other
# than five each print other lines than the five slowest in ascending order.
{
  reset_line 10 800
  statement_copy 10
  reset_line 11 3
  reset_line 12 73000
  reset_line 13 9
  reset_line 14 120
  reset_line 15 61000
  reset_line 16 5
  statement_copy 16
} > "$run/worker-0/postgres.log"
{
  reset_line 20 40
  reset_line 21 12
} > "$run/worker-1/postgres.log"
echo "weed says" > "$dir/weed.log"
run_record "$dir"
check "exits 0" "$(is "$status" 0)"
record="$dir/dispatch-e2e-record"
check "keeps worker-0's server log" "$(is "$(cat "$record/workers/worker-0/dispatch.log")" "worker-0 dispatch says")"
check "keeps worker-1's server log" "$(is "$(cat "$record/workers/worker-1/dispatch.log")" "worker-1 dispatch says")"
check "keeps worker-0's Postgres log whole" \
  "$(is "$(cat "$record/workers/worker-0/postgres.log")" "$(cat "$run/worker-0/postgres.log")")"
check "keeps worker-1's Postgres log whole" \
  "$(is "$(cat "$record/workers/worker-1/postgres.log")" "$(cat "$run/worker-1/postgres.log")")"
check "keeps the file store's log" "$(is "$(cat "$record/weed.log")" "weed says")"
check "counts the server's reset lines and no copy of the block" \
  "$(contains "$out" "worker-0/postgres.log (7 resets)")"
check "counts a stack of fewer resets" "$(contains "$out" "worker-1/postgres.log (2 resets)")"
slowest=$(printf '%s\n' "$(reset_line 13 9)" "$(reset_line 14 120)" "$(reset_line 10 800)" \
  "$(reset_line 15 61000)" "$(reset_line 12 73000)")
check "prints exactly the five slowest resets, the slowest last" \
  "$(is "$(grep -A5 'worker-0/postgres.log (7 resets)' <<<"$out" | tail -n +2)" "$slowest")"

echo "case: a Postgres log with no reset in it, as a stack that never ran a row leaves"
dir=$(fixture no-reset)
mkdir -p "$dir/dispatch-e2e-run-def456/worker-0/log"
echo "LOG:  database system is ready to accept connections" > "$dir/dispatch-e2e-run-def456/worker-0/postgres.log"
run_record "$dir"
check "exits 0" "$(is "$status" 0)"
check "says the stack ran no reset" "$(contains "$out" "worker-0/postgres.log (0 resets)")"
check "keeps the log anyway" "$(is "$(test -f "$dir/dispatch-e2e-record/workers/worker-0/postgres.log" && echo kept)" kept)"

echo "case: a leg whose run directory is gone, as a run that never started a stack leaves"
dir=$(fixture no-run)
run_record "$dir"
check "exits 0" "$(is "$status" 0)"
check "keeps no worker's log" "$(is "$(find "$dir/dispatch-e2e-record/workers" -type f | wc -l | tr -d ' ')" 0)"

# These file-only cases exercise the workflow consumer of Bazel's output names. The cache
# markers are BEP fixtures, not evidence of a real local or remote cache hit.
output_fixture() {
  local dir shard=$2 lane=$3 kind=$4
  dir=$(fixture "$1")
  mkdir -p "$dir/source/leg-report/blob-report" "$dir/source/leg-report/rows" \
    "$dir/source/dispatch-e2e-record/workers/worker-0" "$dir/source/test-results" "$dir/restored"
  printf '%s\n' "$lane shard-$shard blob" > "$dir/source/leg-report/blob-report/report-shard-$shard.zip"
  echo 4 > "$dir/source/leg-report/rows/shard-$shard.txt"
  printf '{"lane":"%s","shard":%s}\n' "$lane" "$shard" > "$dir/source/leg-report/rows/shard-$shard.selection.jsonl"
  cp "$dir/source/leg-report/rows/shard-$shard.selection.jsonl" "$dir/source/leg-report/rows/shard-$shard.ran.jsonl"
  echo "$lane store log" > "$dir/source/dispatch-e2e-record/weed.log"
  printf 'collection=dispatch-e2e-objects\nbucket=%s\n' "$lane" > "$dir/source/dispatch-e2e-record/file-store-prepared.txt"
  printf 'collection=dispatch-e2e-objects\nstatus=0\n' > "$dir/source/dispatch-e2e-record/file-store-check.txt"
  echo "worker log" > "$dir/source/dispatch-e2e-record/workers/worker-0/postgres.log"
  echo "memory samples" > "$dir/source/dispatch-e2e-record/memory-samples.txt"
  echo "cpu samples" > "$dir/source/dispatch-e2e-record/cpu-samples.txt"
  echo "trace" > "$dir/source/test-results/trace.zip"
  echo "test log" > "$dir/source/test.log"
  jq -n --arg source "$dir/source" --arg shard "$shard" --arg lane "${lane//-/_}" --arg kind "$kind" '
    ["leg-report/blob-report/report-shard-" + $shard + ".zip",
     "leg-report/rows/shard-" + $shard + ".txt",
     "leg-report/rows/shard-" + $shard + ".selection.jsonl",
     "leg-report/rows/shard-" + $shard + ".ran.jsonl",
     "dispatch-e2e-record/weed.log",
     "dispatch-e2e-record/file-store-prepared.txt", "dispatch-e2e-record/file-store-check.txt",
     "dispatch-e2e-record/workers/worker-0/postgres.log",
     "dispatch-e2e-record/memory-samples.txt", "dispatch-e2e-record/cpu-samples.txt",
     "test-results/trace.zip", "test.log"] as $names |
    {id: {testResult: {label: ("//packages/dispatch:e2e_" + $lane + "_shard_" + $shard),
                       run: 1, shard: 1, attempt: 1}},
     testResult: {status: "PASSED", cachedLocally: ($kind == "local"),
       executionInfo: {cachedRemotely: ($kind == "remote")},
       testActionOutput: ($names | map({name: (if . == "test.log" then . else "test.outputs/" + . end), uri: ("file://" + $source + "/" + .)}))}}' \
    > "$dir/bep.json"
  echo "$dir"
}

run_outputs() {
  set +e
  out=$(RUNNER_TEMP="$1/restored" "$outputs_script" "$2" "$3" "$1/bep.json" 2>&1)
  status=$?
  set -e
}

for lane in full pull-request; do
  for shard in 1 2 3 4 5 6; do
    for kind in executed local remote; do
      echo "case: $lane shard-$shard restores the $kind BEP fixture's complete output"
      dir=$(output_fixture "$lane-$shard-$kind" "$shard" "$lane" "$kind")
      mkdir -p "$dir/restored/leg-report" "$dir/restored/dispatch-e2e-record" "$dir/restored/test-results"
      echo "another lane" > "$dir/restored/leg-report/stale"
      echo "another lane" > "$dir/restored/dispatch-e2e-record/stale"
      echo "another lane" > "$dir/restored/test-results/stale"
      echo "unrelated" > "$dir/restored/keep"
      run_outputs "$dir" "$shard" "$lane"
      check "restores successfully" "$(is "$status" 0)"
      for file in \
        "leg-report/blob-report/report-shard-$shard.zip" \
        "leg-report/rows/shard-$shard.txt" \
        "leg-report/rows/shard-$shard.selection.jsonl" \
        "leg-report/rows/shard-$shard.ran.jsonl" \
        dispatch-e2e-record/weed.log dispatch-e2e-record/workers/worker-0/postgres.log \
        dispatch-e2e-record/file-store-prepared.txt dispatch-e2e-record/file-store-check.txt \
        dispatch-e2e-record/memory-samples.txt dispatch-e2e-record/cpu-samples.txt test-results/trace.zip; do
        check "restores $file byte for byte" \
          "$(cmp -s "$dir/source/$file" "$dir/restored/$file" && echo true || echo false)"
      done
      check "does not retain the preceding lane's files" \
        "$([ ! -e "$dir/restored/leg-report/stale" ] && [ ! -e "$dir/restored/dispatch-e2e-record/stale" ] &&
          [ ! -e "$dir/restored/test-results/stale" ] && echo true || echo false)"
      check "leaves unrelated runner files alone" "$(is "$(cat "$dir/restored/keep")" unrelated)"
    done
  done
done

required_outputs=(
  leg-report/blob-report/report-shard-1.zip leg-report/rows/shard-1.txt
  leg-report/rows/shard-1.selection.jsonl leg-report/rows/shard-1.ran.jsonl
  dispatch-e2e-record/weed.log dispatch-e2e-record/file-store-prepared.txt
  dispatch-e2e-record/file-store-check.txt
)
for file in "${required_outputs[@]}"; do
  echo "case: a cached result missing required $file is refused"
  dir=$(output_fixture "missing-${file//\//-}" 1 pull-request remote)
  jq --arg name "test.outputs/$file" \
    '.testResult.testActionOutput |= map(select(.name != $name))' "$dir/bep.json" > "$dir/missing.json"
  mv "$dir/missing.json" "$dir/bep.json"
  run_outputs "$dir" 1 pull-request
  check "fails" "$(is "$status" 1)"
  check "names the target, leg and missing output" \
    "$(contains "$out" "//packages/dispatch:e2e_pull_request_shard_1 (shard-1): missing required cached output $file")"
done

for file in "${required_outputs[@]}"; do
  echo "case: an empty required $file is refused"
  dir=$(output_fixture "empty-${file//\//-}" 1 full executed)
  : > "$dir/source/$file"
  run_outputs "$dir" 1 full
  check "fails" "$(is "$status" 1)"
  check "names the target, leg and empty output" \
    "$(contains "$out" "//packages/dispatch:e2e_full_shard_1 (shard-1): missing required cached output $file")"
done

echo "case: an output named in the BEP is not materialized"
dir=$(output_fixture unmaterialized 1 full remote)
rm "$dir/source/leg-report/blob-report/report-shard-1.zip"
run_outputs "$dir" 1 full
check "fails" "$(is "$status" 1)"
check "names the unmaterialized output and its target" \
  "$(contains "$out" '//packages/dispatch:e2e_full_shard_1 (shard-1): Bazel did not materialize test.outputs/leg-report/blob-report/report-shard-1.zip')"
check "keeps available diagnostic logs" \
  "$(is "$(cat "$dir/restored/dispatch-e2e-record/weed.log")" "full store log")"

echo "case: a missing BEP cannot reuse a preceding lane's report"
dir=$(output_fixture missing-bep 1 pull-request remote)
mkdir -p "$dir/restored/leg-report"
echo "old lane" > "$dir/restored/leg-report/old"
rm "$dir/bep.json"
run_outputs "$dir" 1 pull-request
check "fails" "$(is "$status" 1)"
check "names the target and missing result file" \
  "$(contains "$out" '//packages/dispatch:e2e_pull_request_shard_1 (shard-1): no Bazel result file')"
check "removes the old lane's report" "$([ ! -e "$dir/restored/leg-report" ] && echo true || echo false)"

echo "case: another target's BEP result cannot supply this lane"
dir=$(output_fixture wrong-target 1 full remote)
run_outputs "$dir" 1 pull-request
check "fails" "$(is "$status" 1)"
check "names the target whose result is absent" \
  "$(contains "$out" '//packages/dispatch:e2e_pull_request_shard_1')"

echo "case: the removed lane is refused"
run_outputs "$dir" 1 references
check "fails" "$(is "$status" 1)"
check "names the invalid lane" "$(contains "$out" 'invalid browser lane: references')"

# Bazel places undeclared outputs beneath the test's own test.outputs directory. Only the
# file URI is escaped; the declared output name and restored destination stay literal.
native_output_fixture() {
  local dir live
  dir=$(output_fixture "$1" 1 full "${2:-remote}")
  live="$dir/live/testlogs/packages/dispatch/e2e_full_shard_1"
  printf '\211PNG\r\n\032\n\000attachment bytes\n' > "$dir/source/test-results/reading pane-rewriting.png"
  printf '\000percent, plus, hash and UTF-8\n' > "$dir/source/test-results/100%20+hash#café.png"
  mkdir -p "$live/test.outputs"
  cp -R "$dir/source/." "$live/test.outputs/"
  cp "$dir/source/test.log" "$live/test.log"
  jq --arg live "$live" \
    'def fileuri: "file://" + (split("/") | map(@uri) | join("/"));
     .testResult.testActionOutput += [
       {name: "test.outputs/test-results/reading pane-rewriting.png"},
       {name: "test.outputs/test-results/100%20+hash#café.png"}
     ] |
     .testResult.testActionOutput |= map(.uri = (($live + "/" + .name) | fileuri))' \
    "$dir/bep.json" > "$dir/mapped.json"
  mv "$dir/mapped.json" "$dir/bep.json"
  echo "$dir"
}

echo "case: native full-lane outputs restore escaped attachment URIs to literal names"
dir=$(native_output_fixture escaped-native executed)
run_outputs "$dir" 1 full
check "restores successfully" "$(is "$status" 0)"
for file in "test-results/reading pane-rewriting.png" "test-results/100%20+hash#café.png"; do
  check "restores $file byte for byte" \
    "$(cmp -s "$dir/source/$file" "$dir/restored/$file" && echo true || echo false)"
done

# The shared action keeps the first invocation here before a daily fresh run overwrites
# live Bazel testlogs. Its retained output, not that newer live file, belongs to this BEP.
snapshot_fixture() {
  local dir live snapshot
  dir=$(native_output_fixture "$1")
  live="$dir/live/testlogs/packages/dispatch/e2e_full_shard_1"
  snapshot="$dir/testlogs/packages/dispatch/e2e_full_shard_1"
  mkdir -p "$snapshot" "$dir/daily"
  cp -R "$live/." "$snapshot/"
  echo "fresh execution" > "$live/test.outputs/leg-report/blob-report/report-shard-1.zip"
  echo "fresh attachment" > "$live/test.outputs/test-results/reading pane-rewriting.png"
  echo "fresh escaped attachment" > "$live/test.outputs/test-results/100%20+hash#café.png"
  echo "$dir"
}

echo "case: a daily comparison restores the first invocation's retained output"
dir=$(snapshot_fixture retained-first)
run_outputs "$dir" 1 full
check "restores successfully" "$(is "$status" 0)"
check "does not borrow the fresh invocation's live output" \
  "$(is "$(cat "$dir/restored/leg-report/blob-report/report-shard-1.zip")" "full shard-1 blob")"
check "restores the retained spaced attachment byte for byte" \
  "$(cmp -s "$dir/source/test-results/reading pane-rewriting.png" \
    "$dir/restored/test-results/reading pane-rewriting.png" && echo true || echo false)"
check "restores the retained escaped attachment byte for byte" \
  "$(cmp -s "$dir/source/test-results/100%20+hash#café.png" \
    "$dir/restored/test-results/100%20+hash#café.png" && echo true || echo false)"

echo "case: missing retained output cannot borrow an existing fresh output"
dir=$(snapshot_fixture retained-missing)
rm "$dir/testlogs/packages/dispatch/e2e_full_shard_1/test.outputs/leg-report/blob-report/report-shard-1.zip"
run_outputs "$dir" 1 full
check "fails" "$(is "$status" 1)"
check "names the missing first-invocation output" \
  "$(contains "$out" 'Bazel did not materialize test.outputs/leg-report/blob-report/report-shard-1.zip')"
check "keeps the first invocation's available diagnostics" \
  "$(is "$(cat "$dir/restored/dispatch-e2e-record/weed.log")" "full store log")"

echo "case: a daily run with no first-invocation snapshot is refused"
dir=$(output_fixture no-retained-first 1 full remote)
mkdir "$dir/daily"
run_outputs "$dir" 1 full
check "fails" "$(is "$status" 1)"
check "names the missing first-invocation snapshot" \
  "$(contains "$out" 'daily comparison has no retained first-invocation test outputs')"

# Per-target reports share the merge directory, while their logs and traces must not collide.
target_output_fixture() {
  local dir=$1 id=$2 shard=${3:-1} identity="target-$2-shard-${3:-1}"
  mv "$dir/source/leg-report/blob-report/report-shard-1.zip" "$dir/source/leg-report/blob-report/report-$identity.zip"
  for suffix in txt selection.jsonl ran.jsonl; do
    mv "$dir/source/leg-report/rows/shard-1.$suffix" "$dir/source/leg-report/rows/$identity.$suffix"
  done
  jq --arg id "$id" --arg identity "$identity" --argjson shard "$shard" '
    .id.testResult.label = ("//packages/dispatch:e2e_" + $id) |
    .id.testResult.shard = $shard |
    .testResult.testActionOutput |= map(
      .name |= gsub("report-shard-1"; "report-" + $identity) | .name |= gsub("rows/shard-1"; "rows/" + $identity) |
      .uri |= gsub("report-shard-1"; "report-" + $identity) | .uri |= gsub("rows/shard-1"; "rows/" + $identity))' \
    "$dir/bep.json" > "$dir/target.json"
}

echo "case: two target results keep both blobs, row lists, logs and traces"
first=$(output_fixture target-first 1 pull-request executed)
second=$(output_fixture target-second 1 full remote)
target_output_fixture "$first" first
target_output_fixture "$second" second
cat "$first/target.json" "$second/target.json" > "$first/multi.json"
set +e
out=$(RUNNER_TEMP="$first/restored" "$outputs_script" --targets 3 "$first/multi.json" \
  first=//packages/dispatch:e2e_first=1 second=//packages/dispatch:e2e_second=1 2>&1)
status=$?
set -e
check "collects both targets" "$(is "$status" 0)"
check "records every assigned target" \
  "$(is "$(cat "$first/restored/leg-report/rows/shard-3.targets")" "$(printf 'target-first-shard-1\ntarget-second-shard-1')")"
for id in first second; do
  check "retains $id blob and rows" \
    "$([ -s "$first/restored/leg-report/blob-report/report-target-$id-shard-1.zip" ] &&
      [ -s "$first/restored/leg-report/rows/target-$id-shard-1.selection.jsonl" ] &&
      [ -s "$first/restored/leg-report/rows/target-$id-shard-1.ran.jsonl" ] &&
      [ -s "$first/restored/leg-report/rows/target-$id-shard-1.txt" ] && echo true || echo false)"
  check "retains $id diagnostics and traces" \
    "$([ -s "$first/restored/dispatch-e2e-record/target-$id-shard-1/weed.log" ] &&
      [ -s "$first/restored/test-results/target-$id-shard-1/trace.zip" ] && echo true || echo false)"
done

echo "case: a missing target fails without dropping another target's report"
set +e
out=$(RUNNER_TEMP="$first/restored" "$outputs_script" --targets 3 "$first/multi.json" \
  missing=//packages/dispatch:e2e_missing=1 second=//packages/dispatch:e2e_second=1 2>&1)
status=$?
set -e
check "names the missing target" "$([ "$status" -ne 0 ] && [[ "$out" == *'//packages/dispatch:e2e_missing'* ]] && echo true || echo false)"
check "manifest still names the absent target" \
  "$(contains "$(cat "$first/restored/leg-report/rows/shard-3.targets")" 'target-missing-shard-1')"
check "keeps the other target's blob" \
  "$([ -s "$first/restored/leg-report/blob-report/report-target-second-shard-1.zip" ] && echo true || echo false)"
echo "case: one target's two Bazel shards are both collected"
third=$(output_fixture target-third 1 full remote)
target_output_fixture "$third" first 2
cat "$first/target.json" "$third/target.json" > "$first/sharded.json"
set +e
out=$(RUNNER_TEMP="$first/restored" "$outputs_script" --targets 3 "$first/sharded.json" \
  first=//packages/dispatch:e2e_first=2 2>&1)
status=$?
set -e
check "collects both shards" "$(is "$status" 0)"
check "retains both shard blobs" \
  "$([ -s "$first/restored/leg-report/blob-report/report-target-first-shard-1.zip" ] &&
    [ -s "$first/restored/leg-report/blob-report/report-target-first-shard-2.zip" ] && echo true || echo false)"
set +e
out=$(RUNNER_TEMP="$first/restored" "$outputs_script" --targets 3 "$first/target.json" \
  first=//packages/dispatch:e2e_first=2 2>&1)
status=$?
set -e
check "missing second shard fails by target" "$([ "$status" -ne 0 ] && [[ "$out" == *'target-first-shard-2'* ]] && echo true || echo false)"

echo "case: failed target status is reported without discarding its diagnostics"
jq '.testResult.status = "FAILED"' "$first/target.json" > "$first/failed.json"
set +e
out=$(RUNNER_TEMP="$first/restored" "$outputs_script" --targets 3 "$first/failed.json" \
  first=//packages/dispatch:e2e_first=1 2>&1)
status=$?
set -e
check "reports the failed target" "$([ "$status" -ne 0 ] && [[ "$out" == *'Bazel test result is FAILED'* ]] && echo true || echo false)"
check "retains its blob" "$([ -s "$first/restored/leg-report/blob-report/report-target-first-shard-1.zip" ] && echo true || echo false)"

echo "case: an explicitly empty target retains its empty lists"
empty=$(output_fixture target-empty 1 pull-request executed)
target_output_fixture "$empty" empty
echo 0 > "$empty/source/leg-report/rows/target-empty-shard-1.txt"
: > "$empty/source/leg-report/rows/target-empty-shard-1.selection.jsonl"
: > "$empty/source/leg-report/rows/target-empty-shard-1.ran.jsonl"
set +e
out=$(RUNNER_TEMP="$empty/restored" "$outputs_script" --targets 3 "$empty/target.json" \
  empty=//packages/dispatch:e2e_empty=1 2>&1)
status=$?
set -e
check "accepts an explicit zero count with present empty lists" "$(is "$status" 0)"
check "retains both lists" \
  "$([ -f "$empty/restored/leg-report/rows/target-empty-shard-1.selection.jsonl" ] &&
    [ -f "$empty/restored/leg-report/rows/target-empty-shard-1.ran.jsonl" ] && echo true || echo false)"

echo "case: a configured group target is collected from the selected label list"
configured=$(output_fixture target-configured 1 pull-request executed)
target_output_fixture "$configured" real_0_s1
jq '.id.testResult.label = "//packages/dispatch:e2e_group_real_0_s1"' \
  "$configured/target.json" > "$configured/bep.json"
echo '//packages/dispatch:e2e_group_real_0_s1' > "$configured/targets.txt"
run_outputs "$configured" 1 pull-request
check "collects the configured target" "$(is "$status" 0)"
check "records the target identity" \
  "$(is "$(cat "$configured/restored/leg-report/rows/shard-1.targets")" 'target-real_0_s1-shard-1')"
echo '//packages/dispatch:e2e_unrelated' > "$configured/targets.txt"
run_outputs "$configured" 1 pull-request
check "refuses an unexpected selected label" "$([ "$status" -ne 0 ] && [[ "$out" == *'unexpected browser target'* ]] && echo true || echo false)"

# The existing native CI invocation of this harness also covers the target lifecycle.
bash "$script_dir/dispatch-browser-shard-suite.test.sh"

summary "dispatch-browser-shard-record.sh and cached output restoration"
