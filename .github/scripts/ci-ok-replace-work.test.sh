#!/usr/bin/env bash
# Tests for the `verdict` and `wait` modes of ci-ok-replace.sh (ci-ok-replace-work.sh): what happens
# to the work of a merge-group job cancelled from outside its run or ended by a lost runner (the rows
# WK1 to WK22 of .github/ci-notes/ci-job-ci-ok.md#the-work-and-its-states), the record
# merge-group-work.json, the replacement runs read at GitHub's run attempt 1, the files the wait
# writes, and the inventories of works and causes.
#
# Every `work:` case runs the real script, `ci-ok-replace.sh verdict <jobs file>`, as separate
# processes 60 stand-in seconds apart on one CI_OK_REPLACE_STATE, as the merge-group verdict calls
# it on each read, and counts the dispatches the stand-in GitHub records. The classes are the
# script's own: each job is classed by its rule from the records, annotations and logs GitHub
# recorded (tests/ci/ci-ok-replace, whose README.md gives each file's command), never by an answer
# the case gives. The run before is F-i, run 47251097814 (`test / test` cancelled from outside after
# its tests passed, F-a), with two stated mutations unless a case says otherwise: `cancel-started`
# taken out, as this tree's ci.yaml runs that cancel in a step of changes
# (.github/ci-notes/ci.md#the-merge-queues-cancel-act-mains-queue-builds-each-group-on-top), and the
# force-cancel of 03:11:53Z taken out, the jobs it cut ended `success`. A replacement run is a
# `workflow_dispatch` run of ci.yaml (F-j's run object, its `actor` made github-actions[bot], the
# account of the dispatch, as a stated mutation) whose jobs list is the run before's list as the
# selector of the work leaves it: its `changes` and the work's jobs run, every other job skipped.
# Each change a case makes to a fixture is named there as a stated mutation; no fixture file is
# edited.
#
# GitHub is a stand-in `gh` first on PATH that logs every call and answers the routes the script
# reads (ci-ok-replace-work-test-lib.sh lists them), a stand-in `git` for `git ls-remote` of the
# group's branch, and a stand-in clock: a `date` that answers `date -u +%s` from a file and a
# `sleep` that moves that file on. The answers of a dispatch are F-k's captures
# (dispatch-answer-200.http, -204.http and -422.http), and a 5xx and a dropped answer come from the
# real gh against .github/scripts/gh-read-stand-in.py, as gh-read.test.sh makes them.
#
# The tree a case reads is a copy of the checkout's workflow files whose ci.yaml also declares the
# inputs `replaces-run` and `job` beside `attempt`, as the selector of the replacement run declares
# them; the first WK1 case reads the checkout's own files, which declare `attempt` alone, and the
# second a copy that declares none of the three. The stand-ins, the tree and the helpers are
# ci-ok-replace-work-test-lib.sh's.
#
# Run from anywhere: .github/scripts/ci-ok-replace-work.test.sh
# CI runs it in the test job of .github/workflows/ci-job-test.yaml.
set -euo pipefail
shopt -s inherit_errexit

wk_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$wk_dir/test-lib.sh"
wk_root=$(mktemp -d)
trap 'rm -rf "$wk_root"' EXIT
# shellcheck source=.github/scripts/ci-ok-replace-work-test-lib.sh
source "$wk_dir/ci-ok-replace-work-test-lib.sh"

wk_case "work: WK5"
wk_before small
wk_serve $wk_fa
wk_before_artifact
wk_verdict
check "the read exits 0" "$(wk_ok)"
check "upload for each owed job of the work test" "$(is "$(wk_lines upload)" "$wk_test_jobs")"
check "the upload names the record's directory" "$(is "$(wk_line 'test / test')" "upload	$wk_root/state/merge-group-work")"
check "no dispatch" "$(is "$(wk_posts)" 0)"
check "the class line of test / test names CL7" "$(wk_is_class 'test / test' CL7)"
# base_sha, the commit changes measured its change against, its output base where changes
# succeeded (wk_changes_base, the stand-in's, which is not the event's base), read from
# changes-outputs (base_source), and event_base_sha, the merge_group event's own base_sha.
expected=$(jq -c -n --arg base "$wk_changes_base" --arg event "$wk_base_sha" --arg head "$wk_head_sha" \
  --slurpfile outputs "$wk_root/gh/outputs/900001.json" \
  '{base_sha: $base, base_source: "changes-outputs", event_base_sha: $event, head_sha: $head,
    changes: {result: "success", outputs: $outputs[0]}}')
check "the record holds the selection's base and its source, the event's base, the head, changes' result and its outputs whole" \
  "$(is "$(jq -c . "$wk_root/state/merge-group-work/merge-group-work.json")" "$expected")"
check "and its base_sha is the base output of changes-outputs, not the event's base" \
  "$(is "$(jq -r '.base_sha == $outputs[0].base and .base_sha != .event_base_sha' --slurpfile outputs "$wk_root/gh/outputs/900001.json" \
    "$wk_root/state/merge-group-work/merge-group-work.json")" true)"
check "and the outputs are the writer's own, every one a string" \
  "$(is "$(jq -r '[.changes.outputs[] | type] | unique | join(" ")' "$wk_root/state/merge-group-work/merge-group-work.json")" string)"

wk_case "work: WK7"
# Stated mutation: every job of the run before but changes and the work's own is still running, as
# it is for 15 stand-in minutes after the cancel.
wk_before 'small | map(if .name == "changes" or (.name | startswith("test / ")) or .name == "ci-ok" then . else to("in_progress") end)'
wk_serve $wk_fa
wk_before_artifact
wk_answer 1 200 $wk_r1
wk_verdict
check "the first read asks for the record and dispatches nothing" "$(is "$(wk_states) $(wk_posts)" 'upload 0')"
wk_verdict success
wk_also "dispatch on the first read after the cancel while the other jobs run"
check "the read after the upload succeeded makes one dispatch" "$(is "$(wk_posts)" 1)"
post=$(wk_post 1)
check "to ci.yaml's dispatches route" "$(contains "$post" 'repos/o/r/actions/workflows/ci.yaml/dispatches')"
check "on the group's branch" "$(contains "$post" "-f ref=$wk_head_ref")"
check "naming the replaced run" "$(contains "$post" "-f inputs\[replaces-run\]=$wk_run_id")"
check "the work" "$(contains "$post" '-f inputs\[job\]=test ')"
check "attempt 1" "$(contains "$post" '-f inputs\[attempt\]=1')"
check "and asking for the run's details" "$(contains "$post" '-F return_run_details=true')"
check "replacing the run GitHub names, for each owed job" \
  "$(is "$(wk_lines replacing) $(wk_line 'test / test')" "$wk_test_jobs replacing	$wk_r1")"
wk_also "work: WK11"
wk_run $wk_r1 test 1 in_progress '' 'job("test / test"; "in_progress")'
for minute in $(seq 1 15); do
  wk_tick
  wk_verdict success
  [ "$(wk_states) $(wk_posts)" = 'replacing 1' ] || break
done
check "for 15 minutes of reads while replacement 1 runs: replacing, and no second dispatch" \
  "$(is "$minute $(wk_states) $(wk_posts) $(wk_line 'test / test')" "15 replacing 1 replacing	$wk_r1")"
wk_also "work: WK12"
wk_before 'small'
wk_run $wk_r1 test 1 completed success 'job("test / test"; "success")'
wk_tick
wk_verdict success
check "once it completed and every owed job has ended: replaced with its conclusions" \
  "$(is "$(wk_line 'test / test')|$(wk_line 'test / tooling-checks')" "replaced	success	$wk_r1|replaced	skipped	$wk_r1")"
check "still one dispatch" "$(is "$(wk_posts)" 1)"
check "the replacement was read at GitHub's attempt 1 alone" "$(wk_never_latest $wk_r1)"

wk_case "work: WK1"
# The checkout's ci.yaml declares `attempt` and neither `replaces-run` nor `job`.
wk_workflow=$wk_checkout
wk_before small
wk_serve $wk_fa
wk_before_artifact
wk_answer 1 200 $wk_r1
cause="the group's ci.yaml declares no workflow_dispatch input replaces-run, job, which a replacement run needs"
for read in 1 2 3; do
  wk_verdict "$([ "$read" = 1 ] || echo success)"
  check "read $read: no-replacement naming each missing input, for each job of the work" \
    "$(is "$(wk_lines no-replacement)|$(wk_line 'test / test')" "$wk_test_jobs|no-replacement	$cause")"
  check "read $read: no dispatch attempted ($(wk_posts) so far)" "$(is "$(wk_posts)" 0)"
  wk_tick
done
check "no record was written to upload" "$(is "$(ls "$wk_root/state")" replace)"
# A tree whose ci.yaml declares none of the three (a stated mutation).
wk_case "work: WK1 a tree that declares none of the three inputs"
wk_tree
yq -i 'del(.on.workflow_dispatch.inputs["replaces-run"], .on.workflow_dispatch.inputs.job, .on.workflow_dispatch.inputs.attempt)' "$wk_workflow"
wk_before small
wk_serve $wk_fa
wk_before_artifact
wk_verdict
check "the cause names replaces-run, job and attempt" \
  "$(is "$(wk_line 'test / test')" "no-replacement	the group's ci.yaml declares no workflow_dispatch input replaces-run, job, attempt, which a replacement run needs")"

# wk_failed_original <job name>: F-h's failed record under that name in the run before's small
# list, its annotations and log served beside F-a's, and an artifact and dispatch answer ready.
wk_failed_original() {
  wk_before 'small | map(if .name == $name then ($fh | .name = $name) else . end)' \
    --arg name "$1" --argjson fh "$(wk_record $wk_fh)"
  wk_serve $wk_fa
  wk_serve $wk_fh
  wk_before_artifact
  wk_answer 1 200 $wk_r1
}

wk_case "work: WK2"
# F-h's failed record as `typecheck / typecheck`, a stated mutation: a test failure of the group.
wk_failed_original 'typecheck / typecheck'
for read in 1 2 3; do
  wk_verdict "$([ "$read" = 1 ] || echo success)"
  check "read $read: no-replacement naming the failed job for each job of the work, and no dispatch" \
    "$(is "$(wk_lines no-replacement)|$(wk_line 'test / test')|$(wk_posts)" "$wk_test_jobs|no-replacement	the group fails already: typecheck / typecheck failed|0")"
  wk_tick
done
check "the failed job keeps its own conclusion: no line" "$(is "$(wk_line 'typecheck / typecheck')" '')"
check "its class line names CL10" "$(contains "$wk_err" '^ci-ok-replace: typecheck / typecheck: CL10 (failure)$')"

wk_case "work: WK2 a failed pr-title stops the dispatch"
# F-h's failed record as pr-title, a stated mutation: a check the ruleset of main requires failed,
# so the group fails whatever a replacement would give, and none is dispatched.
wk_failed_original pr-title
for read in 1 2; do
  wk_verdict "$([ "$read" = 1 ] || echo success)"
  check "read $read: no-replacement naming pr-title for each job of the work, and no dispatch" \
    "$(is "$(wk_lines no-replacement)|$(wk_line 'test / test')|$(wk_posts)" "$wk_test_jobs|no-replacement	the group fails already: pr-title failed|0")"
  wk_tick
done
check "pr-title is CL10 and keeps its own conclusion: no line" \
  "$(is "$(contains "$wk_err" '^ci-ok-replace: pr-title: CL10 (failure)$')|$(wk_line pr-title)" 'true|')"

wk_case "work: WK2 a pr-title still running stops no dispatch"
# Stated mutation: pr-title of the run before still runs.
wk_before 'small | job("pr-title"; "in_progress")'
wk_serve $wk_fa
wk_dispatched
check "the work test is dispatched: replacing replacement 1, one dispatch" \
  "$(is "$(wk_posts)|$(wk_line 'test / test')" "1|replacing	$wk_r1")"

wk_case "work: WK2 a pr-title cancelled from outside beside a lost test / test stops every dispatch"
# Stated mutation: pr-title was cancelled from outside before it started, with F-a's annotations,
# as "work: WK18" builds it, beside F-i's test / test cancelled from outside: a check the ruleset of
# main requires ended cancelled and no work owes it, so the group fails whatever a replacement
# would give, and none is dispatched.
wk_before 'small | set("pr-title"; never_ran)'
wk_annotate 144766717498 $wk_fa
wk_serve $wk_fa
wk_before_artifact
wk_answer 1 200 $wk_r1
for read in 1 2; do
  wk_verdict "$([ "$read" = 1 ] || echo success)"
  check "read $read: no-replacement naming pr-title's conclusion for each job of the work, and no dispatch" \
    "$(is "$(wk_lines no-replacement)|$(wk_line 'test / test')|$(wk_posts)" "$wk_test_jobs|no-replacement	the group fails already: pr-title ended cancelled|0")"
  wk_tick
done
check "pr-title keeps its diagnostic class, CL7, and its own conclusion: no line" \
  "$(is "$(wk_is_class pr-title CL7)|$(wk_line pr-title)" 'true|')"

wk_case "work: WK2 a skipped pr-title beside a lost test / test stops no dispatch"
# Stated mutation: pr-title of the run before was skipped.
wk_before 'small | job("pr-title"; "skipped")'
wk_serve $wk_fa
wk_dispatched
check "the work test is dispatched: replacing replacement 1, one dispatch" \
  "$(is "$(wk_posts)|$(wk_line 'test / test')" "1|replacing	$wk_r1")"

wk_case "work: WK3 a branch gone before attempt 1"
wk_before small
wk_serve $wk_fa
wk_before_artifact
wk_answer 1 200 $wk_r1
wk_verdict
: > "$wk_root/gh/refs"
wk_verdict success
check "no-replacement, the queue no longer holds this group, and no dispatch" \
  "$(is "$(wk_line 'test / test')|$(wk_posts)" "no-replacement	the queue no longer holds this group|0")"
check "it read the branch just before the dispatch it would make" "$(contains "$(cat "$wk_root/gh/calls")" "^git ls-remote https://github.com/o/r.git $wk_head_ref$")"
printf '%s\t%s\n' "$wk_head_sha" "$wk_head_ref" > "$wk_root/gh/refs"
wk_tick
wk_verdict success
check "a later read stays there and makes no dispatch" "$(is "$(wk_line 'test / test')|$(wk_posts)" "no-replacement	the queue no longer holds this group|0")"
wk_case "work: WK3 a branch deleted before attempt 2 makes no second POST"
wk_test_dispatched
wk_spent_r1
: > "$wk_root/gh/refs"
wk_verdict success
check "no-replacement, the queue no longer holds this group, and still one dispatch" \
  "$(is "$(wk_line 'test / test')|$(wk_posts)" "no-replacement	the queue no longer holds this group|1")"

wk_case "work: WK3 a branch built again at another head before attempt 2 makes no second POST"
wk_test_dispatched
wk_spent_r1
printf '%s\t%s\n' 0123456789abcdef0123456789abcdef01234567 "$wk_head_ref" > "$wk_root/gh/refs"
wk_verdict success
check "no-replacement, the queue no longer holds this group, and still one dispatch" \
  "$(is "$(wk_line 'test / test')|$(wk_posts)" "no-replacement	the queue no longer holds this group|1")"

wk_case "work: WK14 attempt 2 goes on the first read when the head still matches"
wk_test_dispatched
# The record as uploaded, its time set to the epoch, so a write after the upload shows.
touch -d @0 "$wk_root/state/merge-group-work/merge-group-work.json"
wk_answer 2 200 $wk_r2
wk_spent_r1
wk_verdict success
check "the first read after the cancel in replacement 1 makes the second dispatch" "$(is "$(wk_posts)" 2)"
post=$(wk_post 2)
check "with attempt 2, the same replaced run and the same work" \
  "$(is "$(contains "$post" '-f inputs\[attempt\]=2') $(contains "$post" "-f inputs\[replaces-run\]=$wk_run_id") $(contains "$post" '-f inputs\[job\]=test ')" 'true true true')"
check "uploading nothing again: replacing replacement 2" "$(is "$(wk_states) $(wk_line 'test / test')" "replacing replacing	$wk_r2")"
check "the record was not written again" "$(is "$(stat -c %Y "$wk_root/state/merge-group-work/merge-group-work.json")" 0)"

wk_case "work: WK4"
wk_before small
wk_serve $wk_fa
wk_answer 1 200 $wk_r1
cause="changes succeeded on run $wk_run_id with no changes-outputs artifact, so no replacement run was dispatched"
for read in 1 2 3; do
  wk_verdict "$([ "$read" = 1 ] || echo success)"
  check "read $read: no-replacement naming the missing artifact, no upload and no dispatch" \
    "$(is "$(wk_lines no-replacement)|$(wk_line 'test / test')|$(wk_posts)" "$wk_test_jobs|no-replacement	$cause|0")"
  wk_tick
done
check "no record was written" "$(is "$(ls "$wk_root/state")" replace)"

for form in empty missing; do
  wk_case "record: changes succeeded with no base output ($form)"
  # The run before's changes succeeded and its changes-outputs selects test, but its base output
  # is empty or missing (stated mutations). Neither proves which base changes measured against.
  wk_before small
  wk_serve $wk_fa
  mkdir -p "$wk_root/gh/outputs"
  wk_writer "$wk_root/gh/outputs/900001.json" test=true base=
  if [ "$form" = missing ]; then
    jq -c 'del(.base)' "$wk_root/gh/outputs/900001.json" > "$wk_root/gh/outputs/next.json"
    mv "$wk_root/gh/outputs/next.json" "$wk_root/gh/outputs/900001.json"
  fi
  wk_listed "$wk_run_id" 900001 changes-outputs 2026-12-04T02:38:01Z "$wk_root/gh/outputs/900001.json" changes-outputs.json
  wk_answer 1 200 $wk_r1
  cause="changes succeeded on run $wk_run_id with no base output, so the base it measured against is unknown"
  for read in 1 2; do
    wk_verdict "$([ "$read" = 1 ] || echo success)"
    check "$form base, read $read: exits 0, no-replacement naming the unknown base, and no dispatch" \
      "$(is "$wk_status|$(wk_lines no-replacement)|$(wk_line 'test / test')|$(wk_posts)" "0|$wk_test_jobs|no-replacement	$cause|0")"
    wk_tick
  done
  check "$form base: no record was written" \
    "$([ ! -e "$wk_root/state/merge-group-work/merge-group-work.json" ] && echo true || echo false)"
done

wk_case "work: WK4 an artifact of a later attempt of the run before is not read"
wk_before small
wk_serve $wk_fa
wk_artifact $wk_run_id 900002 2026-12-04T13:40:00Z test=true
wk_verdict
check "the artifact made after changes of attempt 1 ended is not read: no-replacement" \
  "$(is "$(wk_line 'test / test')" "no-replacement	changes succeeded on run $wk_run_id with no changes-outputs artifact, so no replacement run was dispatched")"
check "and its zip was never fetched" "$(is "$(grep -c 'artifacts/900002/zip' "$wk_root/gh/calls" || true)" 0)"

wk_case "record: the artifact of attempt 1 is read beside a later attempt's"
# Two artifacts of the name: a later attempt's first in the list, its outputs selecting docs too,
# then the one made inside changes of attempt 1.
wk_before small
wk_serve $wk_fa
wk_artifact $wk_run_id 900002 2026-12-04T13:40:00Z test=true docs=true
wk_before_artifact
wk_verdict
check "the record holds the outputs of the artifact of attempt 1" \
  "$(is "$(jq -c .changes.outputs "$wk_root/state/merge-group-work/merge-group-work.json")" "$(jq -c . "$wk_root/gh/outputs/900001.json")")"

wk_case "work: WK6"
wk_before small
wk_serve $wk_fa
wk_before_artifact
wk_answer 1 200 $wk_r1
wk_verdict
cause="the upload of merge-group-work failed, so no replacement run was dispatched"
wk_verdict failure
check "a failed upload: no-replacement naming it, for each job of the work, and no dispatch" \
  "$(is "$(wk_lines no-replacement)|$(wk_line 'test / test')|$(wk_posts)" "$wk_test_jobs|no-replacement	$cause|0")"
wk_tick
wk_verdict success
check "a later read, even with a success, stays there and makes no dispatch" \
  "$(is "$(wk_line 'test / test')|$(wk_posts)" "no-replacement	$cause|0")"

wk_case "work: WK8 a run first listed after six minutes is used"
wk_test_dispatched 204
check "GitHub accepted the dispatch with no run id: replacing pending" "$(is "$(wk_states)|$(wk_line 'test / test')" "replacing|replacing	pending")"
wk_run $wk_r1 test 1 in_progress '' 'job("test / test"; "in_progress")'
echo '[]' > "$wk_root/gh/runlist.json"
for minute in 1 2 3 4 5; do
  wk_tick
  wk_verdict success
  [ "$(wk_line 'test / test') $(wk_posts)" = "replacing	pending 1" ] || break
done
check "for five minutes the run list shows no run: replacing pending, and no second dispatch" \
  "$(is "$minute $(wk_line 'test / test') $(wk_posts)" "5 replacing	pending 1")"
check "it looks for the run among ci.yaml's dispatch runs of the branch at the head" \
  "$(contains "$(cat "$wk_root/gh/calls")" "repos/o/r/actions/workflows/ci.yaml/runs?event=workflow_dispatch&branch=${wk_branch//\//%2F}&head_sha=$wk_head_sha&per_page=100")"
wk_list $wk_r1
wk_tick
wk_verdict success
check "the sixth minute's list shows it: replacing that run, and still one dispatch" \
  "$(is "$(wk_line 'test / test') $(wk_posts)" "replacing	$wk_r1 1")"

wk_case "work: WK8 a matching run from another actor is not taken"
wk_test_dispatched 204
wk_run $wk_r1 test 1 in_progress '' 'job("test / test"; "in_progress")'
wk_list $wk_r1
# Stated mutation: the run's actor is F-j's own account, legion-implementer[bot], with the title,
# the head and the branch of the replacement.
jq -c 'map(.actor.login = "legion-implementer[bot]" | .triggering_actor.login = "legion-implementer[bot]")' \
  "$wk_root/gh/runlist.json" > "$wk_root/gh/runlist.next"
mv "$wk_root/gh/runlist.next" "$wk_root/gh/runlist.json"
for read in 1 2 3; do
  wk_tick
  wk_verdict success
done
check "three reads later it is not taken: replacing pending, and one dispatch" \
  "$(is "$(wk_line 'test / test') $(wk_posts)" "replacing	pending 1")"

wk_case "work: WK8 a replacement that a person re-ran before it was found is taken"
wk_test_dispatched 204
wk_answer 2 200 $wk_r2
# Stated mutations: replacement 1's attempt 1 completed with its test / test cancelled from outside,
# and a person re-ran it before the list showed it: its latest attempt, 2, succeeded, and its
# `triggering_actor` is that person, its `actor` still github-actions[bot].
wk_run $wk_r1 test 1 completed failure 'job("test / test"; "cancelled")'
jq -c '.run_attempt = 2 | .conclusion = "success" | .triggering_actor.login = "a-person"' "$wk_root/gh/attempt1/$wk_r1.json" \
  > "$wk_root/gh/run/$wk_r1.json"
jq -c -s . "$wk_root/gh/run/$wk_r1.json" > "$wk_root/gh/runlist.json"
wk_tick
wk_verdict success
check "it is taken and judged at its attempt 1: its lost job sends attempt 2 on that read" \
  "$(is "$(wk_posts) $(contains "$(wk_post 2)" '-f inputs\[attempt\]=2') $(wk_line 'test / test')" "2 true replacing	$wk_r2")"
check "and its re-run attempt was never read" "$(wk_never_latest $wk_r1)"

wk_case "work: WK9"
wk_test_dispatched 422
check "a 422: no-replacement naming GitHub's status and message, for each job of the work" \
  "$(is "$(wk_lines no-replacement)|$(wk_line 'test / test')|$(wk_posts)" "$wk_test_jobs|no-replacement	$wk_refused|1")"
for read in 2 3; do
  wk_tick
  wk_verdict success
done
check "two later reads stay there and make no further dispatch" "$(is "$(wk_line 'test / test')|$(wk_posts)" "no-replacement	$wk_refused|1")"

# wk_real_start: the stand-in GitHub of gh-read.test.sh, .github/scripts/gh-read-stand-in.py, on a
# port of its own, and the first gh on PATH that reaches it (the real gh: a Legion pane's own gh
# refuses a GH_HOST of another host). A dispatch that wk_answer answers `real` is made by it.
wk_real_pid=
wk_real_start() {
  local port candidate
  rm -rf "$wk_root/real"
  mkdir -p "$wk_root/real/state" "$wk_root/real/config"
  timeout 900 python3 "$wk_dir/gh-read-stand-in.py" "$wk_root/real/state" "$wk_root/real/port" &
  wk_real_pid=$!
  for _ in $(seq 50); do
    [ -s "$wk_root/real/port" ] && break
    sleep 0.1
  done
  port=$(cat "$wk_root/real/port")
  while IFS= read -r candidate; do
    if [ "$(env -u GITHUB_TOKEN GH_HOST=github.localhost GH_TOKEN=t GH_CONFIG_DIR="$wk_root/real/config" GH_NO_UPDATE_NOTIFIER=1 \
      HTTP_PROXY="http://127.0.0.1:$port" http_proxy="http://127.0.0.1:$port" NO_PROXY= no_proxy= \
      "$candidate" api rate_limit --jq .resources.core.limit 2> /dev/null)" = 15000 ]; then
      echo "$candidate" > "$wk_root/real/gh"
      break
    fi
  done < <(type -a -P gh)
  check "a real gh reaches the stand-in GitHub of gh-read.test.sh" "$([ -s "$wk_root/real/gh" ] && echo true || echo false)"
}

# wk_real_posts: how many dispatches reached gh-read-stand-in.py.
wk_real_posts() { grep -c 'POST /repos/o/r/actions/workflows/ci.yaml/dispatches' "$wk_root/real/state/log" || true; }

wk_real_start
wk_case "work: WK10"
# A 502 from the real gh against gh-read-stand-in.py, which answers the dispatch's route so.
echo '502 Bad Gateway' > "$wk_root/real/state/reply"
: > "$wk_root/real/state/log"
wk_test_dispatched real
check "the request reached GitHub once, which answered 502" "$(is "$(wk_real_posts) $(contains "$wk_err" 'gh: Bad Gateway (HTTP 502)')" '1 true')"
check "a 5xx: replacing pending, the request may have made a run" "$(is "$(wk_states)|$(wk_line 'test / test')" "replacing|replacing	pending")"
wk_run $wk_r1 test 1 in_progress '' 'job("test / test"; "in_progress")'
for read in 2 3; do
  wk_tick
  wk_verdict success
done
check "while the list shows no run: no second dispatch" "$(is "$(wk_posts) $(wk_real_posts) $(wk_line 'test / test')" "1 1 replacing	pending")"
wk_list $wk_r1
wk_tick
wk_verdict success
check "the run the list shows is used" "$(is "$(wk_line 'test / test') $(wk_posts)" "replacing	$wk_r1 1")"

wk_case "work: WK10 a dropped answer"
# gh-read-stand-in.py holds the dispatch's answer 10 seconds, and the script's request gives up
# after 3 (CI_OK_REPLACE_POST_SECONDS), as a connection that answers nothing ends.
rm -f "$wk_root/real/state/reply"
echo 10 > "$wk_root/real/state/route-delay"
: > "$wk_root/real/state/log"
wk_test_dispatched real
check "the request reached GitHub, and no answer came: replacing pending" \
  "$(is "$(wk_real_posts) $(wk_line 'test / test')" "1 replacing	pending")"
check "the state holds the dispatch as unanswered" \
  "$(is "$(jq -r '.works.test.dispatches[0].answer' "$wk_root/state/replace/state.json")" unanswered)"
for read in 2 3; do
  wk_tick
  wk_verdict success
done
check "later reads make no second dispatch" "$(is "$(wk_posts) $(wk_real_posts) $(wk_line 'test / test')" "1 1 replacing	pending")"
kill "$wk_real_pid" 2> /dev/null || true
wait "$wk_real_pid" 2> /dev/null || true

wk_case "work: two verdicts at one moment on one state make one dispatch"
# The record asked for, then two calls started together once its upload succeeded, as two callers
# of one state would make them. The stand-in git answers the WK3 read of the branch 5 seconds late
# (WK_GIT_SECONDS), and that read comes after a call's decision and before its dispatch is written
# to the state: two calls that both read the state before either wrote its dispatch would both
# dispatch. A slower dispatch would widen nothing, since
# the dispatch is written to the state before its request goes. GitHub answers a second dispatch
# too, so one shows as a second POST, and replacement 1 is listed running, so the call that waited
# reads the dispatch the first made.
wk_before small
wk_serve $wk_fa
wk_before_artifact
wk_answer 1 200 $wk_r1
wk_answer 2 200 $wk_r2
wk_run $wk_r1 test 1 in_progress '' 'job("test / test"; "in_progress")'
wk_verdict
set +e
wk_env MERGE_GROUP_WORK_UPLOAD=success CI_OK_REPLACE_POST_SECONDS=3 WK_GIT_SECONDS=5 \
  "$wk_dir/ci-ok-replace.sh" verdict "$wk_jobs" > "$wk_root/runner-temp/out-1" 2> "$wk_root/runner-temp/err-1" &
wk_pid1=$!
wk_env MERGE_GROUP_WORK_UPLOAD=success CI_OK_REPLACE_POST_SECONDS=3 WK_GIT_SECONDS=5 \
  "$wk_dir/ci-ok-replace.sh" verdict "$wk_jobs" > "$wk_root/runner-temp/out-2" 2> "$wk_root/runner-temp/err-2" &
wk_pid2=$!
wait "$wk_pid1"
wk_status1=$?
wait "$wk_pid2"
wk_status2=$?
set -e
check "both calls exit 0" "$(is "$wk_status1 $wk_status2" '0 0')"
check "one dispatch of attempt 1" "$(is "$(wk_posts)" 1)"
check "the state keeps every dispatch made" \
  "$(is "$(jq '.works.test.dispatches | length' "$wk_root/state/replace/state.json")" "$(wk_posts)")"
check "each call says test / test is replacing replacement 1" \
  "$(is "$(cat "$wk_root/runner-temp/out-1" "$wk_root/runner-temp/out-2" | awk -F '\t' '$1 == "test / test" { print $2, $3 }' | tr '\n' '|')" \
    "replacing $wk_r1|replacing $wk_r1|")"

wk_case "work: another verdict holds the lock and the step has less than a minute left"
# The harness holds the lock of the state (flock on replace/lock), as a call still at work would.
# The verdict runs under a stand-in Runner.Worker, bash under that name, as gh-read.test.sh starts
# one, with a step limit of 1 minute: gh-read.sh reads the step's end off that process. The lock
# is held and the wait would end a minute before the step's limit, so this call must not wait.
wk_before small
wk_serve $wk_fa
wk_before_artifact
wk_answer 1 200 $wk_r1
wk_verdict
cp "$wk_root/state/replace/state.json" "$wk_root/runner-temp/state-before.json"
ln -s "$(command -v bash)" "$wk_root/runner-temp/Runner.Worker"
exec {wk_lock}>> "$wk_root/state/replace/lock"
flock "$wk_lock"
set +e
wk_out=$(wk_env MERGE_GROUP_WORK_UPLOAD=success "$wk_root/runner-temp/Runner.Worker" -c '"$@"; exit $?' worker \
  env STEP_TIMEOUT_MINUTES=1 "$wk_dir/ci-ok-replace.sh" verdict "$wk_jobs" 2> "$wk_root/err" {wk_lock}>&-)
wk_status=$?
set -e
wk_err=$(<"$wk_root/err")
exec {wk_lock}>&-
check "it exits 1 with nothing on stdout" "$(is "$wk_status|$wk_out" '1|')"
check "naming the held lock and the step's limit too near to wait for it" \
  "$(contains "$wk_err" "::warning::another verdict holds the lock of $wk_root/state, and this step's limit is a minute away or less, too near to wait for it")"
check "and leaves the state as it was, with no dispatch" \
  "$(is "$(cmp -s "$wk_root/runner-temp/state-before.json" "$wk_root/state/replace/state.json" && echo same)|$(wk_posts)" 'same|0')"
wk_verdict success
check "once the lock is free, the next call dispatches" "$(is "$(wk_posts)|$(wk_line 'test / test')" "1|replacing	$wk_r1")"

wk_case "work: WK12d a replacement whose owed jobs succeeded and whose run was cancelled fails the group"
wk_test_dispatched
# Stated mutations: the whole replacement run was cancelled once its test / test had passed: its own
# pr-title (dispatch), which had not started, ended as F-o's record shows such a job, with F-o's
# annotations ("The run was canceled forcefully by @github-actions[bot]."), and its own ci-ok was
# cancelled.
wk_run $wk_r1 test 1 completed cancelled 'job("test / test"; "success") | job("ci-ok"; "cancelled")
  | set("pr-title"; never_ran | .name = "pr-title (dispatch)")'
wk_serve 144781054449 "$(wk_id $wk_r1 'pr-title (dispatch)')"
wk_tick
wk_verdict success
check "its pr-title (dispatch) is CL4: the run was cancelled whole" \
  "$(contains "$wk_err" "^ci-ok-replace verdict: replacement run $wk_r1: pr-title (dispatch) is CL4 (failure)\$")"
check "no-replacement, replacement run <id> was cancelled, for each job of the work; no line is replaced" \
  "$(is "$(wk_lines no-replacement)|$(wk_line 'test / test')|$(wk_lines replaced)" "$wk_test_jobs|no-replacement	replacement run $wk_r1 was cancelled|")"

# wk_cancelled_not_whole <jq program>: replacement 1 of the work test completed with its
# conclusion `cancelled`, its test / test passed and one job of it that the work does not owe,
# which the program names, cancelled before it started (F-o's record shape, a stated mutation).
# A classed job gets F-a's annotations in the case that names it: a cancel from outside.
# GitHub concludes such a run `cancelled`, as it concluded run 41869007039, whose two jobs their
# own limits cut and which nothing cancelled whole. A second dispatch is answered, so a read that
# took that cancel for a lost owed job would make it.
wk_cancelled_not_whole() {
  wk_test_dispatched
  wk_answer 2 200 $wk_r2
  wk_run $wk_r1 test 1 completed cancelled 'job("test / test"; "success") | '"$1"
}

wk_case "work: WK12d an outside cancel of the replacement's own pr-title (dispatch) is no cancel of the run, and the owed jobs decide"
wk_cancelled_not_whole 'set("pr-title"; never_ran | .name = "pr-title (dispatch)")'
wk_annotate "$(wk_id $wk_r1 'pr-title (dispatch)')" $wk_fa
wk_tick
wk_verdict success
check "the replacement's pr-title (dispatch) is cancelled from outside: CL7" \
  "$(contains "$wk_err" "^ci-ok-replace verdict: replacement run $wk_r1: pr-title (dispatch) is CL7 (outside)\$")"
check "the owed jobs decide: replaced with their conclusions, and no second dispatch" \
  "$(is "$(wk_states)|$(wk_line 'test / test')|$(wk_line 'test / tooling-checks')|$(wk_posts)" \
    "replaced|replaced	success	$wk_r1|replaced	skipped	$wk_r1|1")"

wk_case "work: WK12d a cancelled ci-ok of the replacement, which no CL4 marks, is no cancel of the run"
wk_cancelled_not_whole 'set("ci-ok"; never_ran)'
wk_tick
wk_verdict success
check "the owed jobs decide: replaced with their conclusions, and no second dispatch" \
  "$(is "$(wk_states)|$(wk_line 'test / test')|$(wk_line 'test / tooling-checks')|$(wk_posts)" \
    "replaced|replaced	success	$wk_r1|replaced	skipped	$wk_r1|1")"

wk_case "work: WK12d a whole-cancelled replacement whose CL4 lands only on its own ci-ok fails the group"
# Stated mutations: replacement 1's owed test / test and pr-title (dispatch) succeeded, then the
# whole replacement run was force-cancelled while its own ci-ok ran, so ci-ok alone carries F-o's
# CL4 annotation ("The run was canceled forcefully by @github-actions[bot].").
wk_test_dispatched
wk_answer 2 200 $wk_r2
wk_run $wk_r1 test 1 completed cancelled 'job("test / test"; "success")
  | set("pr-title"; to("success") | .name = "pr-title (dispatch)") | set("ci-ok"; never_ran)'
wk_serve 144781054449 "$(wk_id $wk_r1 ci-ok)"
wk_tick
wk_verdict success
check "no-replacement naming the cancelled replacement run, and no second dispatch" \
  "$(is "$(wk_posts)|$(wk_line 'test / test')" "1|no-replacement	replacement run $wk_r1 was cancelled")"

wk_case "work: WK12d a whole-cancelled replacement with both a CL8 owed job and a CL4 job fails with WK12d and makes no second dispatch"
# Stated mutations: replacement 1's test / test lost its runner (F-b, CL8) and the whole run was
# force-cancelled (F-o's CL4 annotation on pr-title (dispatch)). WK12d must take precedence over
# dispatching attempt 2 for a whole-cancelled replacement run.
wk_test_dispatched
wk_answer 2 200 $wk_r2
wk_run $wk_r1 test 1 completed cancelled 'set("pr-title"; never_ran | .name = "pr-title (dispatch)")'
jq -c --argjson fb "$(wk_record $wk_fb)" \
  'map(if .name == "test / test" then . as $j | $fb | .id = $j.id | .run_id = $j.run_id | .name = $j.name else . end)' \
  "$wk_root/gh/attempt1-jobs/$wk_r1.json" > "$wk_root/changed"
mv "$wk_root/changed" "$wk_root/gh/attempt1-jobs/$wk_r1.json"
wk_serve $wk_fb "$(wk_id $wk_r1 'test / test')"
wk_serve 144781054449 "$(wk_id $wk_r1 'pr-title (dispatch)')"
wk_tick
wk_verdict success
check "WK12d fails the group on the whole-cancelled replacement without dispatching attempt 2" \
  "$(is "$(wk_posts)|$(wk_line 'test / test')" "1|no-replacement	replacement run $wk_r1 was cancelled")"

wk_case "work: WK12c a passing test beside a skipped changes of its replacement fails the group and names changes"
wk_test_dispatched
wk_run $wk_r1 test 1 completed success 'job("changes"; "skipped") | job("test / test"; "success")'
wk_tick
wk_verdict success
check "no-replacement naming changes: replacement run <id>: changes ended skipped" \
  "$(is "$(wk_lines no-replacement)|$(wk_line 'test / test')" "$wk_test_jobs|no-replacement	replacement run $wk_r1: changes ended skipped")"

wk_case "work: WK12c a passing test in a replacement with no changes job fails the group and names changes"
wk_test_dispatched
wk_run $wk_r1 test 1 completed success 'map(select(.name != "changes")) | job("test / test"; "success")'
wk_tick
wk_verdict success
check "no-replacement naming changes: replacement run <id> has no changes job" \
  "$(is "$(wk_lines no-replacement)|$(wk_line 'test / test')" "$wk_test_jobs|no-replacement	replacement run $wk_r1 has no changes job")"

wk_case "work: WK13"
wk_test_dispatched
wk_run $wk_r1 test 1 completed success 'job("test / test"; "skipped")'
wk_tick
wk_verdict success
check "the lost job skipped in the replacement: no-replacement, replacement run <id> did not run it" \
  "$(is "$(wk_lines no-replacement)|$(wk_line 'test / test')" "$wk_test_jobs|no-replacement	replacement run $wk_r1 did not run test / test")"

wk_case "work: WK14b a single-job replacement whose changes fails and whose test passes fails the group and names changes"
wk_test_dispatched
wk_run $wk_r1 test 1 completed failure 'job("changes"; "failure") | job("test / test"; "success")'
wk_tick
wk_verdict success
check "no-replacement naming changes of the replacement" \
  "$(is "$(wk_lines no-replacement)|$(wk_line 'test / test')" "$wk_test_jobs|no-replacement	the group fails already: changes of replacement $wk_r1 ended failure")"
check "no further dispatch" "$(is "$(wk_posts)" 1)"

wk_case "work: WK15"
wk_test_dispatched
wk_answer 2 200 $wk_r2
wk_spent_r1
wk_verdict success
check "replacement 1 lost a job: attempt 2" "$(is "$(wk_posts) $(wk_line 'test / test')" "2 replacing	$wk_r2")"
wk_run $wk_r2 test 2 in_progress '' 'job("test / test"; "cancelled") | job("test / tooling-checks"; "in_progress")'
wk_tick
wk_verdict success
check "replacement 2 lost it too: no-replacement, the third cancel from outside of test in this group" \
  "$(is "$(wk_lines no-replacement)|$(wk_line 'test / test')|$(wk_posts)" "$wk_test_jobs|no-replacement	the third cancel from outside of test in this group|2")"
wk_tick
wk_verdict success
check "and no further dispatch on a later read" "$(is "$(wk_posts) $(wk_states)" '2 no-replacement')"

wk_case "work: WK14c a failed replacement job re-run before the next read still fails the group"
# F-r, run 47327695112, as replacement 1 of the work worker-image (stated mutations: its title,
# branch, head and actor made those of this group's replacement). Its attempt 1 failed with
# worker-image / build failed; a person re-ran it, and its latest attempt, 2, succeeded. In the run
# before, test / test passed (a stated mutation), so worker-image's is the one work.
wk_before 'small | job("test / test"; "success") | map(if .name == "worker-image" then .name = "worker-image / build" | never_ran else . end)'
wk_annotate "$(jq -r '.[] | select(.name == "worker-image / build") | .id' "$wk_jobs")" $wk_fa
wk_before_artifact
wk_answer 1 200 47327695112
wk_verdict
wk_verdict success
check "the work worker-image is dispatched" "$(is "$(wk_posts) $(contains "$(wk_post 1)" '-f inputs\[job\]=worker-image ')" '1 true')"
jq -c --arg title "$(wk_title worker-image 1)" --arg branch "$wk_branch" --arg sha "$wk_head_sha" \
  '.display_title = $title | .head_branch = $branch | .head_sha = $sha | .event = "workflow_dispatch" | .actor.login = "github-actions[bot]"' \
  "$wk_fixtures/run-47327695112-attempt-1.json" > "$wk_root/gh/attempt1/47327695112.json"
cp "$wk_fixtures/jobs-47327695112-attempt-1.json" "$wk_root/gh/attempt1-jobs/47327695112.json"
cp "$wk_fixtures/run-47327695112.json" "$wk_root/gh/run/47327695112.json"
cp "$wk_fixtures/jobs-47327695112.json" "$wk_root/gh/latest-jobs/47327695112.json"
wk_tick
wk_verdict success
check "the failure of GitHub's attempt 1 stands: no-replacement, the group fails already" \
  "$(is "$(wk_line 'worker-image / build')" "no-replacement	the group fails already: worker-image / build of replacement run 47327695112 ended failure")"
check "the re-run attempt was never read" "$(wk_never_latest 47327695112)"
check "and no further dispatch" "$(is "$(wk_posts)" 1)"

wk_case "work: WK16"
# Stated mutation: daemon-go / daemon-go (leg 3) was cancelled from outside before it started, as
# F-o's record shows such a job, with F-a's annotations.
wk_before 'small | set("daemon-go / daemon-go (leg 3)"; never_ran)'
wk_serve $wk_fa
wk_annotate 144773560333 $wk_fa
wk_before_artifact
wk_answer 1 200 $wk_r1
wk_answer 2 200 $wk_r2
wk_verdict
check "one read: upload for each owed job of both works" \
  "$(is "$(wk_lines upload | tr '\n' ',')" "$(jq -r '[.[] | select(.name | test("^(test|daemon-go) / ")) | .name] | sort | join(",")' "$wk_jobs"),")"
check "one record" "$(is "$(ls "$wk_root/state/merge-group-work")" merge-group-work.json)"
wk_verdict success
check "after the one upload: one dispatch of attempt 1 for each work" \
  "$(is "$(wk_posts) $(contains "$(wk_post 1)$(wk_post 2)" '-f inputs\[job\]=test -f inputs\[attempt\]=1') $(contains "$(wk_post 1)$(wk_post 2)" '-f inputs\[job\]=daemon-go -f inputs\[attempt\]=1')" '2 true true')"
check "each work's lines name its own replacement" \
  "$(is "$(wk_line 'test / test')|$(wk_line 'daemon-go / daemon-go (leg 3)')" "replacing	$wk_r1|replacing	$wk_r2")"

wk_case "work: WK17"
# Stated mutations: daemon-go's legs 1 and 3 were cancelled from outside before they started, and
# test / test passed.
wk_before 'small | job("test / test"; "success") | set("daemon-go / daemon-go (leg 1)"; never_ran) | set("daemon-go / daemon-go (leg 3)"; never_ran)'
wk_annotate 144773560343 $wk_fa
wk_annotate 144773560333 $wk_fa
wk_dispatched
check "two lost leaves of one caller: one work, one dispatch" \
  "$(is "$(wk_posts) $(contains "$(wk_post 1)" '-f inputs\[job\]=daemon-go ')" '1 true')"
check "both legs replacing it" "$(is "$(wk_line 'daemon-go / daemon-go (leg 1)')|$(wk_line 'daemon-go / daemon-go (leg 3)')" "replacing	$wk_r1|replacing	$wk_r1")"

wk_case "work: WK18"
# Stated mutations: pr-title was cancelled from outside before it started, with F-a's annotations,
# and test / test passed, so no other job of the run has a line.
wk_before 'small | job("test / test"; "success") | set("pr-title"; never_ran)'
wk_annotate 144766717498 $wk_fa
wk_before_artifact
wk_verdict
wk_verdict success
check "pr-title is classed: CL7" "$(wk_is_class pr-title CL7)"
check "and gets no state line and no dispatch" "$(is "$wk_out|$(wk_posts)" '|0')"

wk_case "work: WK18 an exempt job other than pr-title gets no line"
# Stated mutations: private-names was cancelled from outside before it started, and test / test
# passed.
wk_before '(map(select(.name == "private-names") | never_ran)) as $pn | small + $pn | job("test / test"; "success")'
wk_annotate 144766717067 $wk_fa
wk_before_artifact
wk_verdict
wk_verdict success
check "private-names gets no class line, no state line and no dispatch" \
  "$(is "$(contains "$wk_err" '^ci-ok-replace: private-names')|$wk_out|$(wk_posts)" 'false||0')"

wk_case "work: WK19 a superseded run makes no line" ff
# F-f's run as captured: its changes was cancelled for a newer run of the same group.
wk_before
wk_serve 145783942678
wk_verdict
wk_verdict success
check "the whole run was cancelled: changes is CL4" "$(contains "$wk_err" '^ci-ok-replace: changes: CL4 (failure)$')"
check "no line, no dispatch, exit 0" "$(is "$wk_out|$(wk_posts)|$wk_status" '|0|0')"

wk_case "work: WK19 a CL4 cancel on pr-title stops every dispatch"
# Stated mutations: test / test ended CL7 before the whole merge-group run was force-cancelled
# while pr-title ran, so pr-title alone carries F-o's CL4 annotation. WK19 must still recognize
# that the whole run was cancelled and make no line and no dispatch.
wk_before 'small | set("pr-title"; never_ran)'
wk_serve $wk_fa
wk_serve 144781054449 "$(jq -r '.[] | select(.name == "pr-title") | .id' "$wk_jobs")"
wk_before_artifact
wk_answer 1 200 $wk_r1
wk_verdict
wk_verdict success
check "pr-title is CL4: the whole run was cancelled" "$(contains "$wk_err" '^ci-ok-replace: pr-title: CL4 (failure)$')"
check "no line, no dispatch, exit 0" "$(is "$wk_out|$(wk_posts)|$wk_status" '|0|0')"

wk_case "work: WK19 a job displaced in a live group is no whole-run cancel"
# F-p: a browser-image / build displaced by its job-level concurrency group, F-f's annotation with
# the group's name made browser-image-<sha> (a stated mutation), the job cancelled before it ran;
# test / test passed.
wk_before 'small | job("test / test"; "success") | map(if .name == "browser-image" then .name = "browser-image / build" | never_ran else . end)'
jq -c --arg sha "$wk_head_sha" 'map(.message = "Canceling since a higher priority waiting request for browser-image-\($sha) exists")' \
  "$wk_fixtures/annotations-145783942678.json" > "$wk_root/gh/annotations/$(jq -r '.[] | select(.name == "browser-image / build") | .id' "$wk_jobs").json"
wk_before_artifact
wk_verdict
check "the displaced build is cancelled from outside: CL7" "$(wk_is_class 'browser-image / build' CL7)"
check "and gets the rows of a work: upload" "$(is "$(wk_line 'browser-image / build')" "upload	$wk_root/state/merge-group-work")"
wk_case "title: the script reads back the title it lists"
# The title that ci.yaml's run-name lists for a replacement run, its format's four values those
# the dispatch gives: the replaced run, the work, the attempt, and the head the run tests.
title=$(wk_title test 2)
listed=$(yq -r '."run-name"' "$wk_checkout" | jq -R -r --arg run "$wk_run_id" --arg sha "$wk_head_sha" \
  'capture("format\\(\u0027(?<format>[^\u0027]*)\u0027").format
   | sub("\\{0\\}"; $run) | sub("\\{1\\}"; "test") | sub("\\{2\\}"; "2") | sub("\\{3\\}"; $sha)')
check "the title that ci.yaml lists is the cases' replacement title" "$(is "$listed" "$title")"
check "and reads back as its four values" "$(is "$(wk_source replace_title_fields "$title")" "$wk_run_id test 2 $wk_head_sha")"
# The verdict finds a dispatch's run by that title.
wk_test_dispatched 204
wk_run $wk_r1 test 1 in_progress '' 'job("test / test"; "in_progress")'
wk_list $wk_r1
wk_tick
wk_verdict success
check "a dispatch with no run id is answered by the run whose title it lists" "$(is "$(wk_line 'test / test')" "replacing	$wk_r1")"

wk_case "title: a proof title is no replacement title"
# A run whose title names a requested job, as a dispatch that requests the job test writes it (a
# stand-in form: the job and its four values).
proof="CI job test: pull request 6861, head $wk_head_sha, issue ACME-1, check test / test"
check "the proof title reads as no replacement title" "$(is "$(wk_source replace_title_fields "$proof")" '')"
wk_test_dispatched 204
wk_run $wk_r1 test 1 in_progress '' 'job("test / test"; "in_progress")'
wk_list $wk_r1
jq -c --arg proof "$proof" 'map(.display_title = $proof)' "$wk_root/gh/runlist.json" > "$wk_root/gh/runlist.next"
mv "$wk_root/gh/runlist.next" "$wk_root/gh/runlist.json"
wk_tick
wk_verdict success
check "a run of that title on the branch at the head is never taken for the replacement" \
  "$(is "$(wk_line 'test / test') $(wk_posts)" "replacing	pending 1")"
wk_case "work: changes and test both lost make one work"
# test / test ran, as it does when changes did not succeed, and lost its runner too: F-c's record as
# test / test (form 3), a stated mutation.
wk_changes_lost 'set("test / test"; $fc)' --argjson fc "$(wk_record $wk_fc '.name = "test / test"')"
wk_serve $wk_fc
wk_answer 1 200 $wk_r1
wk_verdict
check "changes and test / test are both lost runners" \
  "$(is "$(wk_is_class changes CL8) $(wk_is_class 'test / test' CL8)" 'true true')"
check "one work, changes: upload for every judged job of the run" "$(is "$(wk_lines upload)" "$(wk_owed_all)")"
check "the record holds changes' result and no outputs, no base, as changes did not succeed and committed none, and the event's base" \
  "$(is "$(jq -c . "$wk_root/state/merge-group-work/merge-group-work.json")" "{\"base_sha\":null,\"base_source\":\"none\",\"event_base_sha\":\"$wk_base_sha\",\"head_sha\":\"$wk_head_sha\",\"changes\":{\"result\":\"failure\"}}")"
wk_verdict success
check "one dispatch, of the work changes" "$(is "$(wk_posts) $(contains "$(wk_post 1)" '-f inputs\[job\]=changes ')" '1 true')"
wk_run $wk_r1 changes 1 completed success "$wk_always"' | job("test / test"; "success")'
wk_run_artifact $wk_r1 900101 test=true
wk_tick
wk_verdict success
check "the line of test / test comes from that replacement" \
  "$(is "$(wk_line 'test / test')|$(wk_line changes)|$(wk_states)" "replaced	success	$wk_r1|replaced	success	$wk_r1|replaced")"
check "every judged job has a replaced line, and still one dispatch" "$(is "$(wk_lines replaced)|$(wk_posts)" "$(wk_owed_all)|1")"

wk_case "record: a changes cancelled from outside leaves base_sha null and makes the one dispatch of the work changes"
# Stated mutations: changes of the run before was cancelled from outside before it started (F-o's
# record shape, F-a's annotations), and every other judged job ended skipped, as each job that
# needs changes does when it did not succeed. changes measured no change and committed no base: the
# run's whole list of artifacts is F-l's, its ci-filters alone, with no changes-base. So the record
# names no base: the event's base is no base changes measured against, and the script finds none.
wk_before 'small | map(if .name == "changes" then never_ran elif .name == "ci-ok" or .name == "pr-title" then . else to("skipped") end)'
wk_annotate "$(jq -r '.[] | select(.name == "changes") | .id' "$wk_jobs")" $wk_fa
jq -c .artifacts "$wk_fixtures/artifacts-47251097814-ci-filters.json" > "$wk_root/gh/artifacts/$wk_run_id.json"
wk_answer 1 200 $wk_r1
wk_verdict
check "changes is cancelled from outside: CL7, and one work, changes: upload for every judged job" \
  "$(is "$(wk_is_class changes CL7)|$(wk_lines upload)" "true|$(wk_owed_all)")"
check "the record holds no base and its source none, the event's base, the head and changes' result with no outputs" \
  "$(is "$(jq -c . "$wk_root/state/merge-group-work/merge-group-work.json")" "{\"base_sha\":null,\"base_source\":\"none\",\"event_base_sha\":\"$wk_base_sha\",\"head_sha\":\"$wk_head_sha\",\"changes\":{\"result\":\"cancelled\"}}")"
wk_verdict success
check "one dispatch, of the work changes" "$(is "$(wk_posts) $(contains "$(wk_post 1)" '-f inputs\[job\]=changes ')" '1 true')"

# The commit that a changes lost after its base step commits in its changes-base artifact: a
# stand-in sha, neither the event's base (wk_base_sha) nor the base output a changes-outputs holds
# (wk_changes_base), so a record that holds either of those where it holds this one fails.
wk_committed_base=c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00

wk_case "record: a changes lost after it committed its base records that base"
# changes lost its runner (wk_changes_lost) after the step that uploads changes-base and before its
# last step, which uploads changes-outputs: the run before lists a changes-base made at 22:04:08Z,
# inside F-b's changes (22:04:06Z to 22:04:11Z), holding wk_committed_base, and no changes-outputs
# (stated mutations).
wk_changes_lost
wk_base_artifact 900201 2026-12-01T22:04:08Z "$wk_committed_base"
wk_answer 1 200 $wk_r1
wk_verdict
check "changes is a lost runner, and one work, changes: upload for every judged job" \
  "$(is "$wk_status|$(wk_is_class changes CL8)|$(wk_lines upload)" "0|true|$(wk_owed_all)")"
check "the record holds the committed base, read from changes-base, the event's base, the head and changes' result with no outputs" \
  "$(is "$(jq -c . "$wk_root/state/merge-group-work/merge-group-work.json")" "{\"base_sha\":\"$wk_committed_base\",\"base_source\":\"changes-base\",\"event_base_sha\":\"$wk_base_sha\",\"head_sha\":\"$wk_head_sha\",\"changes\":{\"result\":\"failure\"}}")"
wk_verdict success
check "one dispatch, of the work changes" "$(is "$(wk_posts) $(contains "$(wk_post 1)" '-f inputs\[job\]=changes ')" '1 true')"

wk_case "record: a listed changes-base is the committed base, whatever its capture step concluded"
# changes lost its runner (wk_changes_lost) in the step that uploads changes-base: F-b's step 2,
# which the shutdown left `cancelled`, is that step of ci.yaml by its name (a stated mutation). The
# run before lists a changes-base holding wk_committed_base, made at 22:04:12Z, a second after
# F-b's changes ended (a stated mutation). The list is the boundary: the script reads neither the
# capture step's conclusion nor the artifact's time, so the listed changes-base is the base.
capture=$(yq '.jobs.changes.steps[] | select(.with.name == "changes-base") | .name' "$wk_checkout")
wk_changes_lost 'set("changes"; .steps |= map(if .number == 2 then .name = $capture else . end))' --arg capture "$capture"
wk_base_artifact 900201 2026-12-01T22:04:12Z "$wk_committed_base"
wk_answer 1 200 $wk_r1
wk_verdict
check "changes is a lost runner whose capture step is listed cancelled, and one work, changes: upload for every judged job" \
  "$(is "$wk_status|$(wk_is_class changes CL8)|$(jq -r --arg c "$capture" '.[] | select(.name == "changes") | .steps[] | select(.name == $c) | .conclusion' "$wk_jobs")|$(wk_lines upload)" \
    "0|true|cancelled|$(wk_owed_all)")"
check "the record holds the listed base, read from changes-base" \
  "$(is "$(jq -c '[.base_sha, .base_source]' "$wk_root/state/merge-group-work/merge-group-work.json")" "[\"$wk_committed_base\",\"changes-base\"]")"
wk_verdict success
check "one dispatch, of the work changes" "$(is "$(wk_posts) $(contains "$(wk_post 1)" '-f inputs\[job\]=changes ')" '1 true')"

wk_case "record: a failed read of the run's artifacts gives the work changes no replacement"
# GitHub answers the run's list of artifacts 502 at every attempt (a stated mutation).
wk_changes_lost
touch "$wk_root/gh/artifacts/$wk_run_id.refused"
wk_base_unknown "the read of run $wk_run_id's artifacts failed, so whether changes committed its base is unknown"

wk_case "record: a listed changes-base whose download fails at every attempt gives the work changes no replacement"
# The run before lists its unexpired changes-base, made inside changes, but GitHub serves its
# zip at no attempt (a stated mutation), so the download is tried and fails.
wk_changes_lost
wk_base_artifact 900201 2026-12-01T22:04:08Z "$wk_committed_base"
rm "$wk_root/gh/zips/900201.zip"
wk_base_unknown "the download of run $wk_run_id's changes-base artifact failed, so the base changes committed is unknown"
check "its zip was asked for" "$(is "$(($(grep -c 'artifacts/900201/zip' "$wk_root/gh/calls" || true) > 0))" 1)"

wk_case "record: a changes-base whose zip is no zip gives the work changes no replacement"
# GitHub serves the run before's changes-base, made inside changes, as bytes that are no zip (a
# stated mutation).
wk_changes_lost
wk_base_artifact 900201 2026-12-01T22:04:08Z "$wk_committed_base"
printf 'no zip\n' > "$wk_root/gh/zips/900201.zip"
wk_base_unknown "the download of run $wk_run_id's changes-base artifact failed, so the base changes committed is unknown"

wk_case "record: a changes-base whose zip holds no base file gives the work changes no replacement"
# The run before's changes-base, made inside changes, holds wk_committed_base in a file of another
# name, base.txt, and no changes-base.txt (a stated mutation).
wk_changes_lost
mkdir -p "$wk_root/gh/bases"
printf '%s\n' "$wk_committed_base" > "$wk_root/gh/bases/900201.txt"
wk_listed "$wk_run_id" 900201 changes-base 2026-12-01T22:04:08Z "$wk_root/gh/bases/900201.txt" base.txt
wk_base_unknown "run $wk_run_id's changes-base artifact holds no changes-base.txt, so the base changes committed is unknown"

wk_case "record: a changes-base whose base file holds no commit sha gives the work changes no replacement"
# The run before's changes-base, made inside changes, holds wk_committed_base in upper case (a
# stated mutation): not 40 lower-case hex digits, so no commit the base step wrote.
wk_changes_lost
wk_base_artifact 900201 2026-12-01T22:04:08Z "${wk_committed_base^^}"
wk_base_unknown "the changes-base.txt of run $wk_run_id holds no commit sha, so the base changes committed is unknown"

wk_case "work: WK13b a replacement whose changes succeeded with no changes-outputs artifact"
wk_changes_dispatched
wk_run $wk_r1 changes 1 completed success "$wk_always"' | job("test / test"; "success")'
for read in 1 2 3; do
  wk_tick
  wk_verdict success
  check "read $read: no-replacement naming the missing artifact, for every ended owed job, and no further dispatch" \
    "$(is "$(wk_lines no-replacement)|$(wk_line changes)|$(wk_posts)" "$(wk_owed_all)|no-replacement	replacement run $wk_r1 has no changes-outputs artifact|1")"
done
check "no changes file is written for ci-ok.sh" "$(is "$(ls "$wk_root/state/replace/replaced-changes.json" 2> /dev/null)" '')"

wk_case "work: WK13b an artifact that only a later attempt uploaded is not read"
wk_changes_dispatched
# The replacement's changes of attempt 1 succeeded at F-r's times, 12:21:36Z to 12:22:35Z, and its
# one changes-outputs artifact was made at 13:40:00Z, by a later attempt (a stated mutation).
wk_run $wk_r1 changes 1 completed success "$wk_always"' | job("test / test"; "success")
  | set("changes"; .started_at = "2026-12-04T12:21:36Z" | .completed_at = "2026-12-04T12:22:35Z")'
wk_artifact $wk_r1 900101 2026-12-04T13:40:00Z test=true
wk_tick
wk_verdict success
check "every lost job is no-replacement, naming the missing artifact" \
  "$(is "$(wk_line changes)|$(wk_line 'test / test')" "no-replacement	replacement run $wk_r1 has no changes-outputs artifact|no-replacement	replacement run $wk_r1 has no changes-outputs artifact")"

wk_case "work: WK13 a recovered changes that selects less accepts the skip"
wk_changes_dispatched
wk_run $wk_r1 changes 1 completed success "$wk_always"
wk_run_artifact $wk_r1 900101
wk_tick
wk_verdict success
check "test / test, which the replacement's changes does not select, is replaced by its skip" \
  "$(is "$(wk_line 'test / test')|$(wk_states)" "replaced	skipped	$wk_r1|replaced")"

wk_case "work: WK13 a recovered changes that skips a caller whole replaces its lost leaf"
# changes and test / test both lost their runners, as in "work: changes and test both lost make one
# work". The replacement's changes selects no test, so GitHub lists the caller test once, under its
# own id, skipped, as it lists every caller whose `if:` skipped it whole (run 47608327730 lists
# `daemon-go` and `dispatch-browser` that way, read 2026-12-06): a stated mutation of wk_run's list,
# which lists test / test. For the work changes, a job that the replacement's outputs do not select
# may end skipped (WK13 of .github/ci-notes/ci-job-ci-ok.md#the-work-and-its-states), so the lost
# leaf takes that skip; with no line for it, ci-ok.sh judges its cancel in the run before and fails
# the group.
wk_changes_lost 'set("test / test"; $fc)' --argjson fc "$(wk_record $wk_fc '.name = "test / test"')"
wk_serve $wk_fc
wk_answer 1 200 $wk_r1
wk_verdict
wk_verdict success
wk_run $wk_r1 changes 1 completed success "$wk_always"' | (map(select(.name == "test / test")) | map(.name = "test" | .id = 474000000019)) as $t
  | map(select(.name | startswith("test / ") | not)) + $t'
wk_run_artifact $wk_r1 900101
wk_tick
wk_verdict success
check "the replacement completed and every line it gives is replaced" "$(is "$wk_status|$(wk_states)" '0|replaced')"
check "the lost test / test takes the replacement's skip of its caller test" \
  "$(is "$(wk_line 'test / test')" "replaced	skipped	$wk_r1")"

wk_case "work: WK13 a job that the recovered changes selects and that is skipped fails"
wk_changes_dispatched
wk_run $wk_r1 changes 1 completed success "$wk_always"
wk_run_artifact $wk_r1 900101 test=true
wk_tick
wk_verdict success
check "the selected job test ran no leaf: no-replacement, replacement run <id> did not run test" \
  "$(is "$(wk_line changes)|$(wk_line 'test / test')" "no-replacement	replacement run $wk_r1 did not run test|no-replacement	replacement run $wk_r1 did not run test")"

wk_case "work: WK13 a lost leaf whose caller the recovered changes selects and skips whole fails and names it"
# The run before and the replacement's list of "work: WK13 a recovered changes that skips a caller
# whole replaces its lost leaf" (the same stated mutations), but the replacement's changes-outputs
# select test: the caller it lists skipped whole then did not run, and its lost leaf takes no skip.
wk_caller_skipped_whole test=true
check "no-replacement, replacement run <id> did not run test, for the lost leaf and for changes" \
  "$(is "$(wk_line 'test / test')|$(wk_line changes)" "no-replacement	replacement run $wk_r1 did not run test|no-replacement	replacement run $wk_r1 did not run test")"

wk_case "work: WK13 a skipped caller that the recovered changes selects runs in the replacement"
wk_changes_dispatched
wk_run $wk_r1 changes 1 completed success "$wk_always"' | map(select(.name != "browser-image"))
  | add("browser-image / build"; "success") | add("browser-image / attest"; "success")'
wk_run_artifact $wk_r1 900101 browser_image=true
wk_tick
wk_verdict success
check "lines for its two leaves and for browser-image, all replaced success" \
  "$(is "$(wk_line 'browser-image / build')|$(wk_line 'browser-image / attest')|$(wk_line browser-image)" "replaced	success	$wk_r1|replaced	success	$wk_r1|replaced	success	$wk_r1")"

wk_case "work: WK13 a selected caller with no job in the replacement fails"
wk_changes_dispatched
wk_run $wk_r1 changes 1 completed success "$wk_always"
wk_run_artifact $wk_r1 900101 browser_image=true
wk_tick
wk_verdict success
check "the replacement lists browser-image skipped whole: no-replacement naming it" \
  "$(is "$(wk_line browser-image)" "no-replacement	replacement run $wk_r1 did not run browser-image")"

wk_case "work: WK13 a selected caller with one shard missing beside five passing ones fails"
wk_changes_dispatched
wk_run $wk_r1 changes 1 completed success "$wk_always"' | map(select(.name != "dispatch-browser"))
  | reduce ("binaries", "dashboard", "shard (1)", "shard (2)", "shard (3)", "shard (4)", "shard (5)", "alone (chromium-bus)",
      "alone (webkit-alone)", "alone (chromium-alone)", "alone (firefox-alone)", "multiprocess", "embedder", "visual", "merge") as $leaf
    (.; add("dispatch-browser / " + $leaf; "success"))'
wk_run_artifact $wk_r1 900101 dispatch_browser=true
wk_tick
wk_verdict success
check "no-replacement naming the shard it did not run" \
  "$(is "$(wk_line dispatch-browser)" "no-replacement	replacement run $wk_r1 did not run dispatch-browser / shard (6)")"

wk_case "work: WK13 a named matrix leg absent beside five passing ones fails"
wk_changes_dispatched
wk_run $wk_r1 changes 1 completed success "$wk_always"' | map(select(.name != "envoy-go-race"))
  | reduce range(1; 6) as $leg (.; add("envoy-go-race / envoy-go-race (leg \($leg))"; "success"))'
wk_run_artifact $wk_r1 900101 envoy_go_race=true
wk_tick
wk_verdict success
check "no-replacement naming leg 6 by its name" \
  "$(is "$(wk_line envoy-go-race)" "no-replacement	replacement run $wk_r1 did not run envoy-go-race / envoy-go-race (leg 6)")"

wk_case "work: WK13 a skipped leaf counts as GitHub counts it"
wk_changes_dispatched
wk_run $wk_r1 changes 1 completed success "$wk_always"' | map(select(.name != "browser-image"))
  | add("browser-image / build"; "success") | add("browser-image / attest"; "skipped")'
wk_run_artifact $wk_r1 900101 browser_image=true
wk_tick
wk_verdict success
check "a skipped attest beside a passing build: browser-image replaced success" \
  "$(is "$(wk_line browser-image)|$(wk_line 'browser-image / attest')" "replaced	success	$wk_r1|replaced	skipped	$wk_r1")"

wk_case "work: WK12b a caller the run before skipped whole waits for no leaf"
wk_changes_dispatched
wk_run $wk_r1 changes 1 completed success "$wk_always"
wk_run_artifact $wk_r1 900101
wk_tick
wk_verdict success
check "browser-image, listed under its own id alone, waits for no leaf: replaced" \
  "$(is "$(wk_line browser-image)|$(wk_states)" "replaced	skipped	$wk_r1|replaced")"
wk_case "wait: the jobs file is the array of every page"
# F-i whole, its test / test last of its 99 jobs (a stated reorder): past the first page of 30.
wk_before 'map(select(.name != "test / test")) + map(select(.name == "test / test"))'
wk_serve $wk_fa
wk_before_artifact
cp "$wk_fixtures/run-$wk_run_id.json" "$wk_root/gh/run/$wk_run_id.json"
wk_wait
check "the wait read every page of the run's jobs, 30 a page" \
  "$(contains "$(cat "$wk_root/gh/calls")" "^api --paginate repos/o/r/actions/runs/$wk_run_id/jobs?filter=latest&per_page=30 --jq .jobs\[\]$")"
check "and the verdict saw test / test, the last of them: upload, and the step's output upload" \
  "$(is "$(wk_lines upload)|$(contains "$wk_output" "^upload=$wk_root/state/merge-group-work$")" "$wk_test_jobs|true")"

wk_also "wait: the last wait writes the replacements file"
mkdir -p "$wk_root/runner-temp/ci-ok-replace"
echo '{"result": "an earlier copy"}' > "$wk_root/runner-temp/ci-ok-replace/replaced-changes.json"
wk_answer 1 200 $wk_r1
wk_run $wk_r1 test 1 completed success 'job("test / test"; "success")'
calls_before=$(wc -l < "$wk_root/gh/calls")
wk_wait success
check "the second wait dispatched, read on and stopped once no line says replacing" \
  "$(is "$(wk_posts) $(wk_states)" '1 replaced')"
check "its lines replace the first's in the replacements file: no upload line is left" \
  "$(is "$(wk_states)|$(wk_line 'test / test')|$(wk_line 'test / tooling-checks')|$(grep -c . <<<"$wk_out")" \
    "replaced|replaced	success	$wk_r1|replaced	skipped	$wk_r1|2")"
check "and are the step's output lines" "$(contains "$wk_output" "^test / test	replaced	success	$wk_r1$")"
wk_also "dispatch on the one read of today's verdict"
check "with every job of the run ended, the second wait dispatched on its first read of the run's jobs" \
  "$(is "$(awk -v from="$calls_before" -v route="repos/o/r/actions/runs/$wk_run_id/jobs?filter=latest&per_page=30" \
    'NR <= from { next } /--method POST/ { exit } index($0, route) { n++ } END { print n + 0 }' "$wk_root/gh/calls") $(wk_posts)" '1 1')"
wk_also "wait: a work that is not changes writes no replaced-changes file"
check "the work test replaced, the earlier replaced-changes file is removed" \
  "$(is "$(wk_states)|$(ls "$wk_root/runner-temp/ci-ok-replace")" 'replaced|replacements')"

wk_case "wait: a replaced changes writes the replacement's result and outputs"
wk_changes_lost
cp "$wk_fixtures/run-$wk_run_id.json" "$wk_root/gh/run/$wk_run_id.json"
wk_answer 1 200 $wk_r1
wk_run $wk_r1 changes 1 completed success "$wk_always"' | job("test / test"; "success")'
wk_run_artifact $wk_r1 900101 test=true
wk_wait
wk_wait success
check "the work changes is replaced" "$(is "$(wk_line changes)" "replaced	success	$wk_r1")"
check "replaced-changes.json holds the replacement's success and its changes-outputs.json whole" \
  "$(is "$(jq -c . "$wk_root/runner-temp/ci-ok-replace/replaced-changes.json")" "$(jq -c '{result: "success", outputs: .}' "$wk_root/gh/outputs/900101.json")")"

wk_case "wait: the age ends the wait"
# The group's run was created at 02:22:38Z (F-i), so its age of 10,200 s comes at 05:12:38Z; the
# wait starts at 05:08:00Z, and replacement 1 never ends.
wk_before small
wk_serve $wk_fa
wk_before_artifact
cp "$wk_fixtures/run-$wk_run_id.json" "$wk_root/gh/run/$wk_run_id.json"
date -u -d 2026-12-04T05:08:00Z +%s > "$wk_root/gh/clock"
wk_answer 1 200 $wk_r1
wk_run $wk_r1 test 1 in_progress '' 'job("test / test"; "in_progress")'
wk_wait
wk_wait success
check "the wait ended at the group's age, 05:12:38Z" "$(is "$(cat "$wk_root/gh/clock")" "$(date -u -d 2026-12-04T05:12:38Z +%s)")"
check "after one dispatch, a read every minute, and one at the age" "$(is "$(wk_posts) $(wk_reads)" '1 7')"
wk_also "work: WK21"
check "its lines stay replacing, in the file ci-ok.sh reads" "$(is "$(wk_lines replacing)|$(wk_line 'test / test')" "$wk_test_jobs|replacing	$wk_r1")"
check "and it says so" "$(contains "$wk_err" 'reached its age bound with a replacement still running or pending')"

wk_case "wait: a replacement longer than 10 minutes keeps the wait"
wk_before small
wk_serve $wk_fa
wk_before_artifact
cp "$wk_fixtures/run-$wk_run_id.json" "$wk_root/gh/run/$wk_run_id.json"
wk_answer 1 200 $wk_r1
# Replacement 1 runs 12 minutes from the dispatch, then completes.
wk_run $wk_r1 test 1 completed success 'job("test / test"; "success")'
wk_stamp $((wk_t0 + 720)) "$wk_root/gh/attempt1/$wk_r1.json" "$wk_root/gh/attempt1-jobs/$wk_r1.json"
wk_run $wk_r1 test 1 in_progress '' 'job("test / test"; "in_progress")'
wk_wait
wk_wait success
check "the wait read on past ten minutes until the replacement completed: replaced" \
  "$(is "$(wk_line 'test / test') $(( $(cat "$wk_root/gh/clock") - wk_t0 ))" "replaced	success	$wk_r1 720")"

# wk_two_works: the work test dispatched and its replacement running while daemon-go / daemon-go
# (leg 3) still runs; three minutes on, that leg is cancelled from outside before it started (stated
# mutations), and GitHub refuses its work's dispatch with F-k's 422.
wk_two_works() {
  wk_before 'small | set("daemon-go / daemon-go (leg 3)"; never_ran)'
  wk_stamp $((wk_t0 + 180)) "$wk_root/gh/latest-jobs/$wk_run_id.json"
  cp "$wk_jobs" "$wk_root/jobs-later.json"
  wk_before 'small | job("daemon-go / daemon-go (leg 3)"; "in_progress")'
  wk_serve $wk_fa
  wk_annotate 144773560333 $wk_fa
  wk_before_artifact
  cp "$wk_fixtures/run-$wk_run_id.json" "$wk_root/gh/run/$wk_run_id.json"
  wk_answer 1 200 $wk_r1
  wk_answer 2 422
  wk_run $wk_r1 test 1 in_progress '' 'job("test / test"; "in_progress")'
}

wk_case "work: WK22 a 422 of one work ends a running replacement of another on that read"
wk_two_works
wk_verdict
wk_verdict success
wk_tick
wk_verdict success
check "the work test runs on its replacement" "$(is "$(wk_line 'test / test')" "replacing	$wk_r1")"
cp "$wk_root/jobs-later.json" "$wk_jobs"
wk_tick
wk_verdict success
check "daemon-go's dispatch is refused: every line of every work is no-replacement on that read" \
  "$(is "$(wk_states)|$(wk_line 'daemon-go / daemon-go (leg 3)')|$(wk_line 'test / test')" \
    "no-replacement|no-replacement	$wk_refused|no-replacement	the group fails already: daemon-go / daemon-go (leg 3) has no replacement: $wk_refused")"
check "two dispatches, none after" "$(is "$(wk_posts)" 2)"

wk_case "wait: a no-replacement line ends the wait on that read"
wk_two_works
wk_wait
wk_wait success
check "the wait ended on the read that found the refused dispatch, three minutes on" \
  "$(is "$(( $(cat "$wk_root/gh/clock") - wk_t0 )) $(wk_reads)" '180 5')"
check "its file holds that read's no-replacement lines" \
  "$(is "$(wk_states)|$(wk_line 'test / test')" "no-replacement|no-replacement	the group fails already: daemon-go / daemon-go (leg 3) has no replacement: $wk_refused")"

# wk_first_read <work> <lost job> <jq program> [<jq option>...]: one job lost from outside while the
# other jobs run: the run before, F-i's small list with dispatch-browser's jobs, changed by the
# program (the lost job's record), and every other job but changes and the lost one still running,
# as they run for the 15 stand-in minutes after the loss (stated mutations). The first read after
# the job ended asks for the record and, once its upload succeeded, dispatches the work; then a
# read every 60 seconds for 15 minutes, with replacement 1 running, makes no other dispatch.
wk_first_read() {
  local work=$1 lost=$2 program=$3 minute
  shift 3
  wk_before '. as $all | ($all | small) + ($all | keep("^dispatch-browser / ")) | '"$program"'
    | map(if .name == "changes" or .name == $lost or .name == "ci-ok" then . else to("in_progress") end)' --arg lost "$lost" "$@"
  wk_before_artifact dispatch_browser=true daemon_go_tests=true
  wk_answer 1 200 $wk_r1
  wk_verdict
  check "the first read after $lost ended asks for the record" "$(is "$(wk_line "$lost")|$(wk_posts)" "upload	$wk_root/state/merge-group-work|0")"
  wk_verdict success
  check "and, after the upload, makes one dispatch of the work $work while the other jobs run" \
    "$(is "$(wk_posts) $(contains "$(wk_post 1)" "-f inputs\[job\]=$work ") $(wk_line "$lost")" "1 true replacing	$wk_r1")"
  wk_run $wk_r1 "$work" 1 in_progress '' 'map(if .name == "changes" then . else to("in_progress") end)'
  for minute in $(seq 1 15); do
    wk_tick
    wk_verdict success
    [ "$(wk_posts) $(wk_line "$lost")" = "1 replacing	$wk_r1" ] || break
  done
  check "for 15 minutes of reads 60 s apart: replacing, and no other dispatch" \
    "$(is "$minute $(wk_posts) $(wk_line "$lost")" "15 1 replacing	$wk_r1")"
}

wk_case "dispatch on the first read after the cancel while the other jobs run: CL7 while it runs"
# F-a with its steps 2 to 97 `in_progress`, as the jobs route shows them while the job runs, the
# record itself ended `cancelled` (a stated mutation).
wk_serve $wk_fa
wk_first_read test 'test / test' \
  'set("test / test"; .steps |= map(if .number >= 2 and .number <= 97 then .status = "in_progress" | .conclusion = null | .completed_at = null else . end))'
check "its class line names CL7" "$(wk_is_class 'test / test' CL7)"

wk_case "dispatch on the first read after the cancel while the other jobs run: CL7 before it started"
# F-o's record as captured, job 144781054449 (dispatch-browser / shard (3) of F-i: no runner, no
# step), with F-a's annotations (a stated mutation).
wk_annotate 144781054449 $wk_fa
wk_first_read dispatch-browser 'dispatch-browser / shard (3)' 'set("dispatch-browser / shard (3)"; $fo)' \
  --argjson fo "$(wk_record 144781054449)"
check "its class line names CL7" "$(wk_is_class 'dispatch-browser / shard (3)' CL7)"

wk_case "dispatch on the first read after the cancel while the other jobs run: a lost runner, form 2"
# F-b's record, job 143030674554, in place of F-i's dispatch-browser / shard (3) (a stated mutation).
wk_serve $wk_fb
wk_first_read dispatch-browser 'dispatch-browser / shard (3)' 'set("dispatch-browser / shard (3)"; $fb)' \
  --argjson fb "$(wk_record $wk_fb)"
check "its class line names CL8" "$(wk_is_class 'dispatch-browser / shard (3)' CL8)"

wk_case "dispatch on the first read after the cancel while the other jobs run: a lost runner, form 3"
# F-c's record, job 140956701409, whose log answered 404, in place of F-i's daemon-go /
# daemon-go-race (leg 4) (a stated mutation).
wk_serve $wk_fc
wk_first_read daemon-go 'daemon-go / daemon-go-race (leg 4)' 'set("daemon-go / daemon-go-race (leg 4)"; $fc)' \
  --argjson fc "$(wk_record $wk_fc)"
check "its class line names CL8" "$(wk_is_class 'daemon-go / daemon-go-race (leg 4)' CL8)"

wk_case "changes-outputs: the writer keeps every output as a string"
# The writer, run as the last step of changes runs it, on an environment holding each output of
# ci.yaml's changes job as GitHub hands an output on, a string: `true`, `false`, an empty value and
# a JSON text.
mkdir -p "$wk_root/writer"
wk_writer "$wk_root/writer/changes-outputs.json" test=true docs= matched_filters='["test","docs"]'
written=$wk_root/writer/changes-outputs.json
check "it writes every output of the changes job, in its order" \
  "$(is "$(jq -c 'keys_unsorted' "$written")" "$(yq -o=json '.jobs.changes.outputs | keys' "$wk_checkout" | jq -c .)")"
check "every value a string" "$(is "$(jq -r '[.[] | type] | unique | join(" ")' "$written")" string)"
check "the empty one empty, the JSON text kept as its text, true and false as given" \
  "$(is "$(jq -c '[.docs, .matched_filters, .test, .typecheck]' "$written")" '["","[\"test\",\"docs\"]","true","false"]')"
set +e
missing=$(env -i PATH="$PATH" CI_OK_WORKFLOW="$wk_checkout" test=true "$wk_dir/changes-outputs.sh" "$wk_root/writer/partial.json" 2>&1)
missing_status=$?
set -e
check "an output the environment does not hold writes no file and exits 1" \
  "$(is "$missing_status $(ls "$wk_root/writer")" "1 changes-outputs.json")"
check "and names the missing outputs" "$(contains "$missing" 'holds no value for the changes job')"

# wk_works_of_names: each name on stdin, with the ci.yaml jobs of the definitions that render it,
# as replace_work_ids prints them, on one line: `<name>\t<id> ...`.
wk_works_of_names() {
  local name
  while IFS= read -r name; do
    printf '%s\t%s\n' "$name" "$(replace_work_ids "$name" | tr '\n' ' ')"
  done
}

wk_case "inventory: every job of a whole run has one work"
# Each name of F-i, run 47251097814, against the head's workflow files, but the jobs this tree
# removes (cancel-started, whose cancel this tree's ci.yaml runs in a step of changes): a name of
# that list is passed over only when the head defines no such job.
wk_workflow=$wk_checkout
removed=(cancel-started)
ci_jobs=$(yq -o=json '.jobs | keys' "$wk_checkout")
for name in "${removed[@]}"; do
  check "the head defines no job $name, which this tree removes" \
    "$(is "$(jq --arg name "$name" 'index($name) != null' <<<"$ci_jobs")" false)"
done
works=$(jq -r --args '.[].name | select(. as $n | $ARGS.positional | index($n) | not)' "${removed[@]}" \
  < "$wk_fixtures/jobs-47251097814.json" | sort -u | wk_source wk_works_of_names)
astray=$(jq -R -r --argjson jobs "$ci_jobs" 'split("\t") | select((.[1] | split(" ") | map(select(. != ""))) as $ids
  | ($ids | length) != 1 or ($jobs | index($ids[0]) == null)) | .[0]' <<<"$works")
check "each of F-i's $(grep -c . <<<"$works") names leads to one job of ci.yaml${astray:+, but: $astray}" "$(is "$astray" '')"
check "a leaf leads to its caller, a leg to its matrix's caller" \
  "$(is "$(awk -F '\t' '$1 == "dispatch-browser / shard (3)" { print $2 }' <<<"$works")|$(awk -F '\t' '$1 == "daemon-go / daemon-go-race (leg 4)" { print $2 }' <<<"$works")" \
    'dispatch-browser |daemon-go ')"

wk_case "inventory: no judged job is owed by two works"
wk_workflow=$wk_checkout
check "at the head, no judged job has two producers but changes" "$(is "$(wk_source replace_work_two_producers)" '')"
# A copy whose tool-fallback also needs typecheck, and whose producers map gives tool-fallback-arm
# test beside ci-images: the inventory fails for both.
wk_tree
yq -i '.jobs["tool-fallback"].needs = ["changes", "ci-images", "typecheck"]' "$wk_workflow"
printf '%s\n' 'tool-fallback-arm: [ci-images, test]' > "$wk_root/tree/.github/wait-in-place-producers.yaml"
check "a job with two producers by needs, or by needs and the map, is named with them" \
  "$(is "$(wk_source replace_work_two_producers | sort | tr '\n' '|')" 'tool-fallback-arm: ci-images, test|tool-fallback: ci-images, typecheck|')"

wk_case "inventory: every cause of R2 has its own words"
# The nine causes of a no-replacement line that the group's own facts give (the inputs, the
# upload, the changes-outputs artifact, its missing base output, the four unknown states of
# changes-base: a failed read of the run's artifact list, a failed download, no base file, no commit
# sha in it; a refused dispatch) and the third cancel: each names its own fact.
causes=$(wk_source replace_work_cause inputs replaces-run; wk_source replace_work_cause upload
  wk_source replace_work_cause outputs $wk_run_id; wk_source replace_work_cause base-read $wk_run_id
  wk_source replace_work_cause outputs-base $wk_run_id
  wk_source replace_work_cause base-download $wk_run_id; wk_source replace_work_cause base-file $wk_run_id
  wk_source replace_work_cause base-sha $wk_run_id; wk_source replace_work_cause refused 422 'Unexpected inputs'
  wk_source replace_work_cause third test)
check "ten causes, ten lines, no two alike" "$(is "$(grep -c . <<<"$causes") $(sort -u <<<"$causes" | grep -c .)" '10 10')"
check "each names its own fact" "$(is "$(contains "$causes" 'no workflow_dispatch input replaces-run') $(contains "$causes" 'upload of merge-group-work failed') $(contains "$causes" "run $wk_run_id with no changes-outputs artifact") $(contains "$causes" "run $wk_run_id with no base output") $(contains "$causes" "read of run $wk_run_id's artifacts failed") $(contains "$causes" "download of run $wk_run_id's changes-base artifact failed") $(contains "$causes" "changes-base artifact holds no changes-base.txt") $(contains "$causes" "changes-base.txt of run $wk_run_id holds no commit sha") $(contains "$causes" 'refused the dispatch: 422 Unexpected inputs') $(contains "$causes" 'third cancel from outside of test')" \
  'true true true true true true true true true true')"
set +e
unknown=$(wk_source replace_work_cause no-such-cause)
unknown_status=$?
set -e
check "a cause with no words of its own is refused, with nothing printed" "$(is "$unknown_status|$unknown" '1|')"

# The shard cases run on F-t, run 46755306161, whose dispatch-browser / shard (3) lost its runner
# (F-b, form 2) and whose dispatch-browser / merge failed after it: the work dispatch-browser, read
# on F-t's small list with dispatch-browser's jobs. wk_db_running is a replacement whose jobs of the
# work run (merge, which needs the shards, not listed yet); wk_db_pass one where each of them
# passed, merge listed.
wk_db_jobs='. as $all | ($all | small) + ($all | keep("^dispatch-browser / "))'
wk_db_running='map(select(.name != "dispatch-browser / merge")) | jobs("^dispatch-browser / "; "in_progress")'
wk_db_pass='(if any(.[]; .name == "dispatch-browser / merge") then . else add("dispatch-browser / merge"; "success") end)
  | jobs("^dispatch-browser / "; "success")'

# wk_shard_lost [<jq program> [<jq option>...]]: F-t's run before so read, changed by the program,
# its artifact selecting dispatch-browser, and GitHub answering the first dispatch with replacement
# 1: the record asked for, then the work dispatched (the two calls around the upload).
wk_shard_lost() {
  local program=${1:-.}
  [ "$#" -eq 0 ] || shift
  wk_before "$wk_db_jobs | $program" "$@"
  wk_serve $wk_fb
  wk_serve 143039316770
  wk_dispatched dispatch_browser=true
  check "the work dispatch-browser is dispatched for its lost shard (3)" \
    "$(is "$(wk_posts) $(contains "$(wk_post 1)" '-f inputs\[job\]=dispatch-browser ') $(wk_line 'dispatch-browser / shard (3)')" "1 true replacing	$wk_r1")"
}

wk_case "work: WK12b a sibling of the run before still running keeps the lines replacing: shard (5)" 'ft'
wk_shard_lost "$wk_shard5_running"
wk_run $wk_r1 dispatch-browser 1 completed success "$wk_db_pass"
for minute in 1 2 3; do
  wk_tick
  wk_verdict success
done
check "replacement 1 passed every job of the work, shard (5) of the run before runs: replacing" \
  "$(is "$(wk_states)|$(wk_line 'dispatch-browser / shard (3)')|$(wk_posts)" "replacing|replacing	$wk_r1|1")"
check "the running sibling, an owed job of the work, is replacing too" "$(is "$(wk_line 'dispatch-browser / shard (5)')" "replacing	$wk_r1")"
wk_also "work: WK12b the sibling then fails and every line becomes no-replacement: shard (5)"
wk_shard5_fails "$wk_db_jobs"
wk_tick
wk_verdict success
check "every line is no-replacement, naming shard (5)" \
  "$(is "$(wk_states)|$(wk_line 'dispatch-browser / shard (3)')|$(wk_line 'dispatch-browser / shard (1)')" \
    "no-replacement|no-replacement	$wk_shard5_failed|no-replacement	$wk_shard5_failed")"
wk_tick
wk_verdict success
check "a later read keeps it, with no further dispatch" "$(is "$(wk_states)|$(wk_posts)" 'no-replacement|1')"

wk_case "work: WK12b the sibling then passes and the lines become replaced: shard (5)" 'ft'
wk_shard_lost "$wk_shard5_running"
wk_run $wk_r1 dispatch-browser 1 completed success "$wk_db_pass"
wk_tick
wk_verdict success
check "replacing while shard (5) of the run before runs" "$(is "$(wk_states)" replacing)"
# F-t's list as captured: shard (5) passed, and merge, listed once its needs ended, failed after the
# lost shard (3).
wk_before "$wk_db_jobs"
wk_tick
wk_verdict success
check "the sibling passed: every line is replaced from replacement 1" \
  "$(is "$(wk_states)|$(wk_line 'dispatch-browser / shard (3)')|$(wk_line 'dispatch-browser / merge')" \
    "replaced|replaced	success	$wk_r1|replaced	success	$wk_r1")"
check "and the merge job's class line says it followed the lost shard" "$(wk_is_class 'dispatch-browser / merge' CL9b)"
check "one dispatch" "$(is "$(wk_posts)" 1)"

wk_case "work: WK22 a sibling that fails after the dispatch still fails the group" 'ft'
wk_shard_lost "$wk_shard5_running"
wk_run $wk_r1 dispatch-browser 1 in_progress '' "$wk_db_running"
wk_tick
wk_verdict success
check "replacing while both run" "$(is "$(wk_states)" replacing)"
wk_shard5_fails "$wk_db_jobs"
wk_tick
wk_verdict success
check "shard (5) failed while replacement 1 runs: every line is no-replacement on that read" \
  "$(is "$(wk_states)|$(wk_line 'dispatch-browser / shard (3)')|$(wk_posts)" "no-replacement|no-replacement	$wk_shard5_failed|1")"

wk_case "work: WK14 attempt 2 goes on the first read after the cancel while replacement 1 runs on: a shard cancelled before it started" 'ft'
wk_shard_lost
wk_answer 2 200 $wk_r2
wk_run $wk_r1 dispatch-browser 1 in_progress '' "$wk_db_running"
wk_tick
wk_verdict success
check "replacement 1 runs: replacing, one dispatch" "$(is "$(wk_states)|$(wk_posts)" 'replacing|1')"
# Stated mutation: shard (3) of replacement 1 is cancelled from outside before it started, while
# its sibling shards run on.
wk_run $wk_r1 dispatch-browser 1 in_progress '' "$wk_db_running"' | job("dispatch-browser / shard (3)"; "cancelled")'
wk_tick
wk_verdict success
post=$(wk_post 2)
check "the first read after that cancel makes the second dispatch, attempt 2 of dispatch-browser" \
  "$(is "$(wk_posts) $(contains "$post" '-f inputs\[attempt\]=2') $(contains "$post" '-f inputs\[job\]=dispatch-browser ')" '2 true true')"
check "replacing replacement 2" "$(is "$(wk_states)|$(wk_line 'dispatch-browser / shard (3)')" "replacing|replacing	$wk_r2")"
wk_run $wk_r2 dispatch-browser 2 in_progress '' "$wk_db_running"
for minute in $(seq 1 16); do
  wk_tick
  wk_verdict success
  [ "$(wk_states)|$(wk_posts)" = 'replacing|2' ] || break
done
check "for 16 minutes of reads with the sibling shards of replacement 1 running on: replacing, two dispatches" \
  "$(is "$minute $(wk_states) $(wk_posts)" '16 replacing 2')"
wk_run $wk_r2 dispatch-browser 2 completed success "$wk_db_pass"
wk_tick
wk_verdict success
check "replacement 2 completed while replacement 1 runs: the lines stay replacing" \
  "$(is "$(wk_states)|$(wk_line 'dispatch-browser / shard (3)')" "replacing|replacing	$wk_r2")"
wk_also "work: WK14 the results come from replacement 2: a shard cancelled before it started"
# Stated mutation: replacement 1 ends, its sibling shards passed, its shard (3) cancelled and its
# merge skipped.
wk_run $wk_r1 dispatch-browser 1 completed cancelled 'jobs("^dispatch-browser / "; "success")
  | job("dispatch-browser / shard (3)"; "cancelled") | job("dispatch-browser / merge"; "skipped")'
wk_tick
wk_verdict success
check "both completed: every line is replaced from replacement 2" \
  "$(is "$(wk_states)|$(wk_line 'dispatch-browser / shard (3)')|$(wk_line 'dispatch-browser / merge')" \
    "replaced|replaced	success	$wk_r2|replaced	success	$wk_r2")"
check "and replacement 1's cancel stays its own: two dispatches" "$(is "$(wk_posts)" 2)"

wk_case "work: WK14b a failure that replacement 1 reports after attempt 2 still fails the group: a shard cancelled before it started" 'ft'
wk_shard_lost
wk_answer 2 200 $wk_r2
wk_run $wk_r1 dispatch-browser 1 in_progress '' "$wk_db_running"' | job("dispatch-browser / shard (3)"; "cancelled")'
wk_tick
wk_verdict success
check "attempt 2 goes" "$(is "$(wk_posts)|$(wk_line 'dispatch-browser / shard (3)')" "2|replacing	$wk_r2")"
wk_run $wk_r2 dispatch-browser 2 completed success "$wk_db_pass"
# Stated mutation: shard (5) of replacement 1, which ran on, then failed.
wk_run $wk_r1 dispatch-browser 1 completed failure 'jobs("^dispatch-browser / "; "success")
  | job("dispatch-browser / shard (3)"; "cancelled") | job("dispatch-browser / merge"; "skipped")
  | job("dispatch-browser / shard (5)"; "failure")'
wk_tick
wk_verdict success
check "replacement 2 passed, and the failure in replacement 1 fails the group" \
  "$(is "$(wk_states)|$(wk_line 'dispatch-browser / shard (3)')" \
    "no-replacement|no-replacement	the group fails already: dispatch-browser / shard (5) of replacement run $wk_r1 ended failure")"
check "no further dispatch" "$(is "$(wk_posts)" 2)"

wk_case "work: WK14 a replacement that lost its changes is dispatched again for its work" 'ft'
wk_shard_lost
wk_answer 2 200 $wk_r2
# Stated mutation: changes of replacement 1 was cancelled from outside before it started, and every
# job that needs it skipped.
wk_lost_changes='job("changes"; "cancelled") | map(if .name == "changes" then never_ran else . end)'
wk_run $wk_r1 dispatch-browser 1 completed cancelled "$wk_lost_changes"
wk_tick
wk_verdict success
post=$(wk_post 2)
check "replacement 1 lost its changes: attempt 2 of the same work" \
  "$(is "$(wk_posts) $(contains "$post" '-f inputs\[attempt\]=2') $(contains "$post" '-f inputs\[job\]=dispatch-browser ')" '2 true true')"
check "replacing replacement 2, not judged by WK13" "$(is "$(wk_states)|$(wk_line 'dispatch-browser / shard (3)')" "replacing|replacing	$wk_r2")"
wk_also "work: WK15 three replacements that lost their changes end as the third cancel"
wk_run $wk_r2 dispatch-browser 2 completed cancelled "$wk_lost_changes"
wk_tick
wk_verdict success
check "replacement 2 lost its changes too: no-replacement, the third cancel" \
  "$(is "$(wk_states)|$(wk_line 'dispatch-browser / shard (3)')|$(wk_posts)" \
    "no-replacement|no-replacement	the third cancel from outside of dispatch-browser in this group|2")"
wk_tick
wk_verdict success
check "and no further dispatch on a later read" "$(is "$(wk_posts) $(wk_states)" '2 no-replacement')"

# The cases of dispatch-browser's shards and merge job, of a producer and its consumers, of matrix
# instances, lost legs and image builds, and of base capture and unknown listed bases, on the same helpers.
# shellcheck source=.github/scripts/ci-ok-replace-browser-cases.sh
source "$wk_dir/ci-ok-replace-browser-cases.sh"
# shellcheck source=.github/scripts/ci-ok-replace-consumer-cases.sh
source "$wk_dir/ci-ok-replace-consumer-cases.sh"
# shellcheck source=.github/scripts/ci-ok-replace-matrix-cases.sh
source "$wk_dir/ci-ok-replace-matrix-cases.sh"
# shellcheck source=.github/scripts/ci-ok-replace-capture-cases.sh
source "$wk_dir/ci-ok-replace-capture-cases.sh"

summary "ci-ok-replace.sh's verdict and wait modes replace the work of each job lost from outside its run"
