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
# CI runs this harness as a graph-selected Bazel test.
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

echo "case: a shard target that names the directory its run wrote under, with no \$RUNNER_TEMP"
dir=$(fixture own-directory)
mkdir -p "$dir/dispatch-e2e-run-ghi789/worker-2/log"
echo "worker-2 dispatch says" > "$dir/dispatch-e2e-run-ghi789/worker-2/log/dispatch.log"
reset_line 30 7 > "$dir/dispatch-e2e-run-ghi789/worker-2/postgres.log"
set +e
out=$(env -u RUNNER_TEMP "$record_script" "$dir" 2>&1)
status=$?
set -e
check "exits 0" "$(is "$status" 0)"
check "keeps the stack's server log under that directory's record" \
  "$(is "$(cat "$dir/dispatch-e2e-record/workers/worker-2/dispatch.log")" "worker-2 dispatch says")"
check "reads that directory's Postgres log" "$(contains "$out" "worker-2/postgres.log (1 resets)")"
check "says it has no store log where the directory holds none" "$(contains "$out" "no weed log")"

# The cases below drive dispatch-browser-shard-outputs.sh, a nightly leg's restore of its group
# targets' outputs, over BEP fixtures and files alone. The cache markers are BEP fixtures, not
# evidence of a real local or remote cache hit.

# group_outputs <dir> <lane> <n> <real|stub> <executed|local|remote>: one group target's run in a
# leg's Bazel output directory <dir>, as dispatch-browser-shard-by-name.sh leaves it: its label
# appended to targets.txt, and one PASSED result appended to bep.json whose undeclared outputs lie
# under source/<lane>-shard-<n>/. A real group starts a file store, so it also leaves weed.log and
# its two file-store records; a stub group leaves none.
group_outputs() {
  local dir=$1 lane=$2 n=$3 stack=$4 kind=$5 identity label source
  local -a names
  identity="$lane-shard-$n"
  label="//packages/dispatch:e2e_${lane//-/_}_shard_$n"
  source="$dir/source/$identity"
  mkdir -p "$source/leg-report/blob-report" "$source/leg-report/rows" \
    "$source/dispatch-e2e-record/workers/worker-0" "$source/test-results"
  printf '%s blob\n' "$identity" > "$source/leg-report/blob-report/report-$identity.zip"
  echo 4 > "$source/leg-report/rows/$identity.txt"
  echo 37 > "$source/leg-report/rows/$identity.seconds"
  printf '{"group":"%s"}\n' "$identity" > "$source/leg-report/rows/$identity.selection.jsonl"
  cp "$source/leg-report/rows/$identity.selection.jsonl" "$source/leg-report/rows/$identity.ran.jsonl"
  echo "$identity worker log" > "$source/dispatch-e2e-record/workers/worker-0/postgres.log"
  echo "$identity memory samples" > "$source/dispatch-e2e-record/memory-samples.txt"
  echo "$identity trace" > "$source/test-results/trace.zip"
  echo "$identity test log" > "$source/test.log"
  names=(
    "leg-report/blob-report/report-$identity.zip" "leg-report/rows/$identity.txt"
    "leg-report/rows/$identity.seconds"
    "leg-report/rows/$identity.selection.jsonl" "leg-report/rows/$identity.ran.jsonl"
    dispatch-e2e-record/workers/worker-0/postgres.log dispatch-e2e-record/memory-samples.txt
    test-results/trace.zip
  )
  if [ "$stack" = real ]; then
    echo "$identity store log" > "$source/dispatch-e2e-record/weed.log"
    printf 'collection=dispatch-e2e-objects\nbucket=%s\n' "$identity" \
      > "$source/dispatch-e2e-record/file-store-prepared.txt"
    printf 'collection=dispatch-e2e-objects\nstatus=0\n' > "$source/dispatch-e2e-record/file-store-check.txt"
    names+=(dispatch-e2e-record/weed.log dispatch-e2e-record/file-store-prepared.txt
      dispatch-e2e-record/file-store-check.txt)
  fi
  echo "$label" >> "$dir/targets.txt"
  printf '%s\n' "${names[@]}" test.log | jq -cRn --arg source "$source" --arg label "$label" --arg kind "$kind" '
    [inputs] as $names |
    {id: {testResult: {label: $label, run: 1, shard: 1, attempt: 1}},
     testResult: {status: "PASSED", cachedLocally: ($kind == "local"),
       executionInfo: {cachedRemotely: ($kind == "remote")},
       testActionOutput: ($names | map({name: (if . == "test.log" then . else "test.outputs/" + . end),
         uri: ("file://" + $source + "/" + .)}))}}' >> "$dir/bep.json"
}

# outputs_fixture <name> <lane> <kind> <group>...: a leg's Bazel output directory holding each
# group's run, in order, and an empty restore directory, restored/, to serve as $RUNNER_TEMP. A
# group written <n>+ is a real group, a bare <n> a stub group. Echoes the directory.
outputs_fixture() {
  local dir lane=$2 kind=$3 group
  dir=$(fixture "$1")
  shift 3
  mkdir -p "$dir/restored"
  : > "$dir/targets.txt"
  : > "$dir/bep.json"
  for group in "$@"; do
    if [ "$group" = "${group%+}" ]; then
      group_outputs "$dir" "$lane" "$group" stub "$kind"
    else
      group_outputs "$dir" "$lane" "${group%+}" real "$kind"
    fi
  done
  echo "$dir"
}

# run_outputs <dir> <leg> <lane>: restores leg <leg>'s outputs from <dir>/bep.json into
# <dir>/restored, setting `out` to the combined output and `status` to the exit code.
run_outputs() {
  set +e
  out=$(RUNNER_TEMP="$1/restored" "$outputs_script" "$2" "$3" "$1/bep.json" 2>&1)
  status=$?
  set -e
}

same() { cmp -s "$1" "$2" && echo true || echo false; }

# bep_edit <dir> <jq filter> [<jq option>...]: rewrites each result of <dir>/bep.json through the
# filter, one result a line.
bep_edit() {
  local dir=$1 filter=$2
  shift 2
  jq -c "$@" "$filter" "$dir/bep.json" > "$dir/edited.json"
  mv "$dir/edited.json" "$dir/bep.json"
}

lane=full real=7 stub=301
for kind in executed local remote; do
  echo "case: a $lane leg of a real and a stub group restores the $kind BEP fixture's outputs"
  dir=$(outputs_fixture "$lane-$kind" "$lane" "$kind" "$real+" "$stub")
  mkdir -p "$dir/restored/leg-report" "$dir/restored/dispatch-e2e-record" "$dir/restored/test-results"
  echo "another lane" > "$dir/restored/leg-report/stale"
  echo "another lane" > "$dir/restored/dispatch-e2e-record/stale"
  echo "another lane" > "$dir/restored/test-results/stale"
  echo "unrelated" > "$dir/restored/keep"
  run_outputs "$dir" 3 "$lane"
  check "restores successfully" "$(is "$status" 0)"
  check "writes the leg's manifest, one identity for each label, in order" \
    "$(is "$(cat "$dir/restored/leg-report/rows/shard-3.targets")" "$(printf '%s\n' "$lane-shard-$real" "$lane-shard-$stub")")"
  for identity in "$lane-shard-$real" "$lane-shard-$stub"; do
    for file in "blob-report/report-$identity.zip" "rows/$identity.txt" "rows/$identity.seconds" \
      "rows/$identity.selection.jsonl" "rows/$identity.ran.jsonl"; do
      check "restores $identity's leg-report/$file byte for byte" \
        "$(same "$dir/source/$identity/leg-report/$file" "$dir/restored/leg-report/$file")"
    done
    for file in workers/worker-0/postgres.log memory-samples.txt; do
      check "restores $identity's record $file under its identity" \
        "$(same "$dir/source/$identity/dispatch-e2e-record/$file" "$dir/restored/dispatch-e2e-record/$identity/$file")"
    done
    check "restores $identity's trace under its identity" \
      "$(same "$dir/source/$identity/test-results/trace.zip" "$dir/restored/test-results/$identity/trace.zip")"
  done
  for file in weed.log file-store-prepared.txt file-store-check.txt; do
    check "restores the real group's $file" \
      "$(same "$dir/source/$lane-shard-$real/dispatch-e2e-record/$file" "$dir/restored/dispatch-e2e-record/$lane-shard-$real/$file")"
  done
  check "and requires no file store of the stub group" \
    "$(is "$(test -e "$dir/restored/dispatch-e2e-record/$lane-shard-$stub/weed.log" && echo kept || echo none)" none)"
  check "does not retain the preceding lane's files" \
    "$([ ! -e "$dir/restored/leg-report/stale" ] && [ ! -e "$dir/restored/dispatch-e2e-record/stale" ] &&
      [ ! -e "$dir/restored/test-results/stale" ] && echo true || echo false)"
  check "leaves unrelated runner files alone" "$(is "$(cat "$dir/restored/keep")" unrelated)"
done

for file in report-full-shard-5.zip full-shard-5.txt full-shard-5.seconds \
  full-shard-5.selection.jsonl full-shard-5.ran.jsonl; do
  case "$file" in report-*) file="blob-report/$file" ;; *) file="rows/$file" ;; esac
  echo "case: a result missing required leg-report/$file is refused"
  dir=$(outputs_fixture "missing-${file//\//-}" full remote 5+ 201)
  # shellcheck disable=SC2016 # $name is the jq program's own variable
  bep_edit "$dir" '.testResult.testActionOutput |= map(select(.name != $name))' \
    --arg name "test.outputs/leg-report/$file"
  run_outputs "$dir" 2 full
  check "fails" "$(is "$status" 1)"
  check "names the target, its identity and the missing output" \
    "$(contains "$out" "//packages/dispatch:e2e_full_shard_5 (full-shard-5): missing required cached output leg-report/$file")"
  check "while the manifest still names both groups" \
    "$(is "$(cat "$dir/restored/leg-report/rows/shard-2.targets")" "$(printf '%s\n' full-shard-5 full-shard-201)")"
  check "and the other group's report is restored" \
    "$(same "$dir/source/full-shard-201/leg-report/blob-report/report-full-shard-201.zip" \
      "$dir/restored/leg-report/blob-report/report-full-shard-201.zip")"
done

for file in blob-report/report-full-shard-7.zip rows/full-shard-7.txt rows/full-shard-7.seconds \
  rows/full-shard-7.selection.jsonl rows/full-shard-7.ran.jsonl; do
  echo "case: an empty required leg-report/$file is refused where the count is not 0"
  dir=$(outputs_fixture "empty-${file//\//-}" full executed 7+)
  : > "$dir/source/full-shard-7/leg-report/$file"
  run_outputs "$dir" 1 full
  check "fails" "$(is "$status" 1)"
  check "names the target, its identity and the empty output" \
    "$(contains "$out" "//packages/dispatch:e2e_full_shard_7 (full-shard-7): empty required cached output leg-report/$file")"
done

echo "case: a group whose row lists are empty fails by name, since a full-lane group selects rows"
dir=$(outputs_fixture group-empty full executed 5+ 201)
echo 0 > "$dir/source/full-shard-201/leg-report/rows/full-shard-201.txt"
: > "$dir/source/full-shard-201/leg-report/rows/full-shard-201.selection.jsonl"
: > "$dir/source/full-shard-201/leg-report/rows/full-shard-201.ran.jsonl"
run_outputs "$dir" 4 full
check "fails" "$(is "$status" 1)"
check "names the group and its empty selection list" \
  "$(contains "$out" "//packages/dispatch:e2e_full_shard_201 (full-shard-201): empty required cached output leg-report/rows/full-shard-201.selection.jsonl")"

echo "case: a group that left no output is owed by the manifest and fails by name"
dir=$(outputs_fixture left-nothing full executed 7+ 301)
echo //packages/dispatch:e2e_full_shard_12 >> "$dir/targets.txt"
run_outputs "$dir" 5 full
check "fails" "$(is "$status" 1)"
check "names the target and its identity" \
  "$(contains "$out" "//packages/dispatch:e2e_full_shard_12 (full-shard-12): $dir/bep.json holds no test result for it, so it left no output")"
check "the manifest still names it" \
  "$(is "$(cat "$dir/restored/leg-report/rows/shard-5.targets")" "$(printf '%s\n' full-shard-7 full-shard-301 full-shard-12)")"
check "and the other groups' reports are restored" \
  "$([ -s "$dir/restored/leg-report/blob-report/report-full-shard-7.zip" ] &&
    [ -s "$dir/restored/leg-report/blob-report/report-full-shard-301.zip" ] && echo true || echo false)"

echo "case: a label with more than one result is refused"
dir=$(outputs_fixture two-results full executed 7+ 301)
bep_edit "$dir" 'if .id.testResult.label == "//packages/dispatch:e2e_full_shard_7" then ., (.id.testResult.shard = 2) else . end'
run_outputs "$dir" 1 full
check "fails" "$(is "$status" 1)"
check "names the target and how many results it has" \
  "$(contains "$out" "//packages/dispatch:e2e_full_shard_7 (full-shard-7): $dir/bep.json holds 2 test results for it, where a group target has one")"
check "and restores the other group" "$([ -s "$dir/restored/leg-report/blob-report/report-full-shard-301.zip" ] && echo true || echo false)"
dir=$(outputs_fixture one-shard-two full executed 7+)
bep_edit "$dir" '.id.testResult.shard = 2'
run_outputs "$dir" 1 full
check "a lone result from Bazel shard 2 fails too" "$(is "$status" 1)"
check "naming the shard" "$(contains "$out" '(full-shard-7): its one test result is Bazel shard 2')"

echo "case: a failed result is reported without discarding its outputs"
dir=$(outputs_fixture failed-result full executed 7+)
bep_edit "$dir" '.testResult.status = "FAILED"'
run_outputs "$dir" 1 full
check "fails" "$(is "$status" 1)"
check "names the target, its identity and the status" \
  "$(contains "$out" '//packages/dispatch:e2e_full_shard_7 (full-shard-7): Bazel test result is FAILED')"
check "and keeps its blob" "$([ -s "$dir/restored/leg-report/blob-report/report-full-shard-7.zip" ] && echo true || echo false)"

echo "case: a leg-report output named for another group is refused"
dir=$(outputs_fixture other-identity full executed 7+ 301)
# shellcheck disable=SC2016 # $source is the jq program's own variable
bep_edit "$dir" 'if .id.testResult.label == "//packages/dispatch:e2e_full_shard_7" then
  .testResult.testActionOutput += [{name: "test.outputs/leg-report/rows/full-shard-12.txt",
    uri: ("file://" + $source + "/leg-report/rows/full-shard-7.txt")}]
  else . end' --arg source "$dir/source/full-shard-7"
run_outputs "$dir" 1 full
check "fails" "$(is "$status" 1)"
check "names the target and the output" \
  "$(contains "$out" '//packages/dispatch:e2e_full_shard_7 (full-shard-7): unexpected report output leg-report/rows/full-shard-12.txt')"
check "and copies it nowhere" "$(is "$(test -e "$dir/restored/leg-report/rows/full-shard-12.txt" && echo copied || echo none)" none)"

echo "case: another group's seconds file is refused like any of its report outputs"
dir=$(outputs_fixture foreign-seconds full executed 7+)
bep_edit "$dir" 'if .id.testResult.label == "//packages/dispatch:e2e_full_shard_7" then
  .testResult.testActionOutput += [{name: "test.outputs/leg-report/rows/full-shard-12.seconds",
    uri: ("file://" + $source + "/leg-report/rows/full-shard-7.seconds")}]
  else . end' --arg source "$dir/source/full-shard-7"
run_outputs "$dir" 1 full
check "fails" "$(is "$status" 1)"
check "names the target and the output" \
  "$(contains "$out" '//packages/dispatch:e2e_full_shard_7 (full-shard-7): unexpected report output leg-report/rows/full-shard-12.seconds')"

echo "case: a second copy of one output is refused"
dir=$(outputs_fixture duplicate-output full executed 7+)
bep_edit "$dir" '.testResult.testActionOutput += [.testResult.testActionOutput[] | select(.name == "test.outputs/test-results/trace.zip")]'
run_outputs "$dir" 1 full
check "fails" "$(is "$status" 1)"
check "names the duplicate" "$(contains "$out" '(full-shard-7): duplicate output test-results/trace.zip')"

echo "case: an output named in the BEP is not materialized"
dir=$(outputs_fixture unmaterialized full remote 7+)
rm "$dir/source/full-shard-7/leg-report/blob-report/report-full-shard-7.zip"
run_outputs "$dir" 1 full
check "fails" "$(is "$status" 1)"
check "names the unmaterialized output and its target" \
  "$(contains "$out" '//packages/dispatch:e2e_full_shard_7 (full-shard-7): Bazel did not materialize test.outputs/leg-report/blob-report/report-full-shard-7.zip')"
check "keeps available diagnostic logs" \
  "$(is "$(cat "$dir/restored/dispatch-e2e-record/full-shard-7/weed.log")" "full-shard-7 store log")"

echo "case: a missing BEP cannot reuse a preceding lane's report"
dir=$(outputs_fixture missing-bep full remote 5+ 201)
mkdir -p "$dir/restored/leg-report"
echo "old lane" > "$dir/restored/leg-report/old"
rm "$dir/bep.json"
run_outputs "$dir" 1 full
check "fails" "$(is "$status" 1)"
check "names each target and the missing result file" \
  "$(contains "$out" '//packages/dispatch:e2e_full_shard_5 (full-shard-5): no Bazel result file')"
check "  the second target too" \
  "$(contains "$out" '//packages/dispatch:e2e_full_shard_201 (full-shard-201): no Bazel result file')"
check "removes the old lane's report" "$([ ! -e "$dir/restored/leg-report/old" ] && echo true || echo false)"
check "and still writes the manifest of what the leg owed" \
  "$(is "$(cat "$dir/restored/leg-report/rows/shard-1.targets")" "$(printf '%s\n' full-shard-5 full-shard-201)")"

echo "case: a missing label list leaves the leg's targets unknown"
dir=$(outputs_fixture no-label-list full executed 7+)
mkdir -p "$dir/restored/leg-report"
echo "old lane" > "$dir/restored/leg-report/old"
rm "$dir/targets.txt"
run_outputs "$dir" 6 full
check "fails" "$(is "$status" 1)"
check "names the missing list" "$(contains "$out" "leg 6: no label list at $dir/targets.txt")"
check "writes no manifest, and removes the old lane's report" \
  "$([ ! -e "$dir/restored/leg-report" ] && echo true || echo false)"

echo "case: an empty label list is no pass"
dir=$(outputs_fixture empty-label-list full executed 7+)
: > "$dir/targets.txt"
run_outputs "$dir" 6 full
check "fails" "$(is "$status" 1)"
check "says the list names no group target" "$(contains "$out" "leg 6: $dir/targets.txt names no full group target")"
check "and writes no manifest" "$([ ! -e "$dir/restored/leg-report/rows/shard-6.targets" ] && echo true || echo false)"

echo "case: a label that is no group target of the lane is refused by name"
dir=$(outputs_fixture other-lane-label full executed 7+)
printf '%s\n' //packages/dispatch:e2e_pull_request_shard_5 //packages/dispatch:e2e_full_shard_7 \
  >> "$dir/targets.txt"
run_outputs "$dir" 2 full
check "fails" "$(is "$status" 1)"
check "names the other lane's label" \
  "$(contains "$out" "leg 2: $dir/targets.txt names '//packages/dispatch:e2e_pull_request_shard_5', which is no full group target")"
check "and the label listed twice" \
  "$(contains "$out" "leg 2: $dir/targets.txt names //packages/dispatch:e2e_full_shard_7 twice")"
check "while the manifest names the lane's group once" \
  "$(is "$(cat "$dir/restored/leg-report/rows/shard-2.targets")" full-shard-7)"
check "and restores it" "$([ -s "$dir/restored/leg-report/blob-report/report-full-shard-7.zip" ] && echo true || echo false)"

echo "case: the arguments are checked"
dir=$(outputs_fixture arguments full executed 7+)
run_outputs "$dir" 1 pull-request
check "the pull-request lane, which no nightly leg runs, fails" "$(is "$status" 1)"
check "naming the invalid lane" "$(contains "$out" 'invalid browser lane: pull-request')"
run_outputs "$dir" 0 full
check "a leg that is no positive number fails" "$(is "$status" 1)"
check "naming the invalid leg" "$(contains "$out" 'invalid browser leg: 0')"
set +e
out=$(RUNNER_TEMP="$dir/restored" "$outputs_script" 1 full "$dir/bep.json" extra 2>&1)
status=$?
set -e
check "any other shape of call fails" "$(is "$status" 1)"
check "saying what it takes" "$(contains "$out" 'takes <leg> full <bep.json>')"

# Bazel places undeclared outputs beneath the test's own test.outputs directory. Only the
# file URI is escaped; the declared output name and restored destination stay literal.
native_output_fixture() {
  local dir live
  dir=$(outputs_fixture "$1" full "${2:-remote}" 7+)
  live="$dir/live/testlogs/packages/dispatch/e2e_full_shard_7"
  printf '\211PNG\r\n\032\n\000attachment bytes\n' > "$dir/source/full-shard-7/test-results/reading pane-rewriting.png"
  printf '\000percent, plus, hash and UTF-8\n' > "$dir/source/full-shard-7/test-results/100%20+hash#café.png"
  mkdir -p "$live/test.outputs"
  cp -R "$dir/source/full-shard-7/." "$live/test.outputs/"
  cp "$dir/source/full-shard-7/test.log" "$live/test.log"
  # shellcheck disable=SC2016 # $live is the jq program's own variable
  bep_edit "$dir" '
    def fileuri: "file://" + (split("/") | map(@uri) | join("/"));
    .testResult.testActionOutput += [
      {name: "test.outputs/test-results/reading pane-rewriting.png"},
      {name: "test.outputs/test-results/100%20+hash#café.png"}
    ] |
    .testResult.testActionOutput |= map(.uri = (($live + "/" + .name) | fileuri))' --arg live "$live"
  echo "$dir"
}

echo "case: native full-lane outputs restore escaped attachment URIs to literal names"
dir=$(native_output_fixture escaped-native executed)
run_outputs "$dir" 1 full
check "restores successfully" "$(is "$status" 0)"
for file in "reading pane-rewriting.png" "100%20+hash#café.png"; do
  check "restores test-results/$file byte for byte under its identity" \
    "$(same "$dir/source/full-shard-7/test-results/$file" "$dir/restored/test-results/full-shard-7/$file")"
done

# The shared action keeps the first invocation here before a daily fresh run overwrites
# live Bazel testlogs. Its retained output, not that newer live file, belongs to this BEP.
snapshot_fixture() {
  local dir live snapshot
  dir=$(native_output_fixture "$1")
  live="$dir/live/testlogs/packages/dispatch/e2e_full_shard_7"
  snapshot="$dir/testlogs/packages/dispatch/e2e_full_shard_7"
  mkdir -p "$snapshot" "$dir/daily"
  cp -R "$live/." "$snapshot/"
  echo "fresh execution" > "$live/test.outputs/leg-report/blob-report/report-full-shard-7.zip"
  echo "fresh attachment" > "$live/test.outputs/test-results/reading pane-rewriting.png"
  echo "fresh escaped attachment" > "$live/test.outputs/test-results/100%20+hash#café.png"
  echo "$dir"
}

echo "case: a daily comparison restores the first invocation's retained output"
dir=$(snapshot_fixture retained-first)
run_outputs "$dir" 1 full
check "restores successfully" "$(is "$status" 0)"
check "does not borrow the fresh invocation's live output" \
  "$(is "$(cat "$dir/restored/leg-report/blob-report/report-full-shard-7.zip")" "full-shard-7 blob")"
for file in "reading pane-rewriting.png" "100%20+hash#café.png"; do
  check "restores the retained test-results/$file byte for byte" \
    "$(same "$dir/source/full-shard-7/test-results/$file" "$dir/restored/test-results/full-shard-7/$file")"
done

echo "case: missing retained output cannot borrow an existing fresh output"
dir=$(snapshot_fixture retained-missing)
rm "$dir/testlogs/packages/dispatch/e2e_full_shard_7/test.outputs/leg-report/blob-report/report-full-shard-7.zip"
run_outputs "$dir" 1 full
check "fails" "$(is "$status" 1)"
check "names the missing first-invocation output" \
  "$(contains "$out" 'Bazel did not materialize test.outputs/leg-report/blob-report/report-full-shard-7.zip')"
check "keeps the first invocation's available diagnostics" \
  "$(is "$(cat "$dir/restored/dispatch-e2e-record/full-shard-7/weed.log")" "full-shard-7 store log")"

echo "case: a daily run with no first-invocation snapshot is refused"
dir=$(outputs_fixture no-retained-first full remote 7+)
mkdir "$dir/daily"
run_outputs "$dir" 1 full
check "fails" "$(is "$status" 1)"
check "names the missing first-invocation snapshot" \
  "$(contains "$out" 'daily comparison has no retained first-invocation test outputs')"

# The existing native CI invocation of this harness also covers the target lifecycle.
bash "$script_dir/dispatch-browser-shard-suite.test.sh"

summary "dispatch-browser-shard-record.sh and cached output restoration"
