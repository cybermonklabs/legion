#!/usr/bin/env bash
# The `work:` cases of ci-ok-replace.sh's verdict for the work dispatch-browser: a lost shard or a
# lost dashboard and the merge job that follows it (CL9b), a matrix job that GitHub lists once under
# its bare id, a second replacement while the first runs on (WK14, WK14b), and a sibling of the run
# before that still runs, fails or passes beside the replacement (WK12b, WK22).
#
# Sourced, never run, by ci-ok-replace-work.test.sh after ci-ok-replace-work-test-lib.sh, whose
# stand-in GitHub, clock and helpers (wk_*) these cases drive the real script with, as separate
# `verdict` processes on one CI_OK_REPLACE_STATE: the two reads around the upload of the record in
# one minute, as the wait makes them, and every later read 60 stand-in seconds after the one before.
# Every class is the script's own, read from the records, annotations and logs GitHub recorded.
# Each case reads the run before F-t, run 46755306161: `dispatch-browser / shard (3)` lost its
# runner (F-b, job 143030674554) while every other leg succeeded, and `dispatch-browser / merge`
# (job 143039316770) ended `failure` on lines that name that lost leg. Each change a case makes to
# a fixture is named beside it as a stated mutation; no fixture file is edited.

# F-b, F-t's merge job, F-t's dashboard, and F-h (a `test / test` that failed on its own).
wb_fb=143030674554
wb_merge=143039316770
wb_dashboard=143029640744
wb_fh=143634541770

# The causes of WK22 for a job of the run before that failed on its own: the plan's words for a
# failed shard (5), and the same words for a failed merge job.
wb_shard5_failed='the group fails already: dispatch-browser / shard (5) failed'
wb_merge_failed='the group fails already: dispatch-browser / merge failed'

# wb_owed [<job name>]: the jobs of dispatch-browser in the case's run before, sorted as wk_lines
# sorts them, the one named left out: the owed jobs of the work dispatch-browser, as ci.yaml has no
# judged job that needs dispatch-browser.
wb_owed() {
  jq -r --arg out "${1:-}" '.[] | select((.name | startswith("dispatch-browser / ")) and .name != $out) | .name' "$wk_jobs" | sort
}

# wb_as <captured job id> <job name>: a wk_run program that puts the job captured under that id in
# place of the replacement's job of that name, its name, id and run made the replacement's (a
# stated mutation), so that the classifier reads it as GitHub recorded it.
wb_as() {
  jq -r -n --arg name "$2" --slurpfile job "$wk_fixtures/job-$1.json" \
    '"set(\($name | tojson); . as $j | \($job[0] | tojson) | .name = $j.name | .id = $j.id | .run_id = $j.run_id)"'
}

# wb_dispatched: the work dispatch-browser of the case's run before, whose changes selected it, read
# twice at the first read, as wk_test_dispatched reads the work test: the record asked for, then
# dispatched once its upload succeeded. GitHub answers the first dispatch 200 with replacement 1.
wb_dispatched() {
  wk_before_artifact dispatch_browser=true
  wk_answer 1 200 $wk_r1
  wk_verdict
  wk_verdict success
}

# A replacement run that has started: binaries and dashboard run, and no job that needs them is
# listed yet, as GitHub lists a job only once its needs have ended.
wb_starting='map(select((.name | startswith("dispatch-browser / ") | not)
    or .name == "dispatch-browser / binaries" or .name == "dispatch-browser / dashboard"))
  | jobs("^dispatch-browser / (binaries|dashboard)$"; "in_progress")'
# A replacement run whose legs run: binaries and dashboard succeeded, every leg runs, and the merge
# job, which needs them all, is not listed yet.
wb_running='jobs("^dispatch-browser / (binaries|dashboard)$"; "success")
  | jobs("^dispatch-browser / (shard|alone|multiprocess|embedder|visual)"; "in_progress")
  | map(select(.name != "dispatch-browser / merge"))'
# A replacement run whose every job of dispatch-browser succeeded.
wb_passed='jobs("^dispatch-browser / "; "success")'
# The same, for a run before whose merge job is not listed: the replacement lists its merge job too.
wb_passed_merge="$wb_passed"' | add("dispatch-browser / merge"; "success")'

# wb_lost_dashboard [<jq program>]: F-t's run with the stated mutations of `class: a merge job after
# a lost dashboard is outside` (ci-ok-replace.test.sh): `dispatch-browser / dashboard` is F-b's
# record, its answers served under the dashboard's id; every leg that needs it is skipped; the merge
# job's steps 8, 10 and 14 concluded failure, step 8's segment ends on the merge step's line and an
# exit-code line, and the lines of steps 10 and 14 are reading one's and the verdict's for a lost
# dashboard, each among its annotations. The program changes the run further.
wb_lost_dashboard() {
  local program=${1:-.}
  local merge='no leg uploaded a blob report, so there is nothing to merge; the reading below names the legs that owed one'
  local reading="this run's jobs hold no shard or alone leg, so there is nothing to hold the merged report against"
  local verdict="the dashboard job's result is failure, and every job that runs rows serves what that job built: only success is a run of this workflow"
  wk_before 'map(if .name == "dispatch-browser / dashboard" then $fb
      elif (.name | test("^dispatch-browser / (shard|alone|multiprocess|embedder|visual)")) then .conclusion = "skipped" | .steps = []
      elif .id == $merge then .steps |= map(if .number == 8 then .conclusion = "failure" else . end) else . end)
    | '"$program" --argjson merge $wb_merge \
    --argjson fb "$(wk_record $wb_fb '.id = '$wb_dashboard' | .name = "dispatch-browser / dashboard"')"
  wk_serve $wb_fb $wb_dashboard
  printf '%s\n' 'dispatch-browser ended failure, but changes selected it (needs.changes.outputs.dispatch_browser is true); a selected job must succeed, and this one failed: its log says what broke' \
    'Process completed with exit code 1.' "$merge" 'Process completed with exit code 1.' "$reading" \
    'Process completed with exit code 1.' "$verdict" |
    jq -R '{annotation_level: "failure", message: .}' | jq -s . > "$wk_root/gh/annotations/$wb_merge.json"
  awk -v merge="$merge" -v reading="$reading" -v verdict="$verdict" '
    NR == 3854 { print "2026-12-01T22:18:32.2990000Z ##[error]" merge; print "2026-12-01T22:18:32.2991000Z ##[error]Process completed with exit code 1." }
    NR == 3894 { print substr($0, 1, 29) "##[error]" reading; next }
    NR == 3928 { print substr($0, 1, 29) "##[error]" verdict; next }
    { print }' "$wk_fixtures/job-$wb_merge.log" > "$wk_root/gh/logs/$wb_merge"
}

# Stated mutation: GitHub lists `dispatch-browser / shard` once, under its bare id, skipped, in place
# of its six legs, as it lists a matrix job that ended before its legs were made (F-u's run
# 47376410725 lists `dispatch-browser-pr / shard` so).
wb_bare_shard='map(if .name == "dispatch-browser / shard (1)" then .name = "dispatch-browser / shard"
  elif (.name | startswith("dispatch-browser / shard (")) then empty else . end)'

wk_case 'work: a lost shard and its merge job make one work that recovers' ft
wk_before
wk_serve $wb_fb
wk_serve $wb_merge
wb_dispatched
check "shard (3) is a lost runner and the merge job after it is CL9b" \
  "$(is "$(contains "$wk_err" '^ci-ok-replace: dispatch-browser / shard (3): CL8 (outside)$') $(contains "$wk_err" '^ci-ok-replace: dispatch-browser / merge: CL9b (outside)$')" 'true true')"
check "one work: one dispatch, of the work dispatch-browser, attempt 1" \
  "$(is "$(wk_posts) $(contains "$(wk_post 1)" '-f inputs\[job\]=dispatch-browser ') $(contains "$(wk_post 1)" '-f inputs\[attempt\]=1')" '1 true true')"
check "every job of dispatch-browser is replacing replacement 1" \
  "$(is "$wk_status|$(wk_lines replacing)|$(wk_line 'dispatch-browser / merge')" "0|$(wb_owed)|replacing	$wk_r1")"
wk_run $wk_r1 dispatch-browser 1 in_progress '' "$wb_starting"
wk_tick
wk_verdict success
check "while replacement 1 runs: replacing, no replaced line, one dispatch" \
  "$(is "$wk_status|$(wk_states)|$(wk_lines replaced)|$(wk_posts)" '0|replacing||1')"
wk_run $wk_r1 dispatch-browser 1 completed success "$wb_passed"
wk_tick
wk_verdict success
check "once it completed, its passing shard and merge job give both replaced success" \
  "$(is "$(wk_line 'dispatch-browser / shard (3)')|$(wk_line 'dispatch-browser / merge')" "replaced	success	$wk_r1|replaced	success	$wk_r1")"
check "every other job of the work takes its result too, and still one dispatch" \
  "$(is "$wk_status|$(wk_lines replaced)|$(wk_states)|$(wk_posts)" "0|$(wb_owed)|replaced|1")"
check "the replacement was read at GitHub's attempt 1 alone" "$(wk_never_latest $wk_r1)"

wk_case 'work: a lost dashboard, its skipped legs and the merge job make one work that recovers' ft
wb_lost_dashboard
wb_dispatched
check "the dashboard is a lost runner and the merge job after it is CL9b" \
  "$(is "$(contains "$wk_err" '^ci-ok-replace: dispatch-browser / dashboard: CL8 (outside)$') $(contains "$wk_err" '^ci-ok-replace: dispatch-browser / merge: CL9b (outside)$')" 'true true')"
check "one work: one dispatch, of the work dispatch-browser" \
  "$(is "$(wk_posts) $(contains "$(wk_post 1)" '-f inputs\[job\]=dispatch-browser ')" '1 true')"
check "every job of dispatch-browser, each skipped leg among them, is replacing replacement 1" \
  "$(is "$wk_status|$(wk_lines replacing)|$(wk_line 'dispatch-browser / shard (1)')" "0|$(wb_owed)|replacing	$wk_r1")"
wk_run $wk_r1 dispatch-browser 1 in_progress '' "$wb_starting"
wk_tick
wk_verdict success
check "while replacement 1 runs: replacing, no replaced line, one dispatch" \
  "$(is "$wk_status|$(wk_states)|$(wk_lines replaced)|$(wk_posts)" '0|replacing||1')"
wk_run $wk_r1 dispatch-browser 1 completed success "$wb_passed"
wk_tick
wk_verdict success
check "the dashboard, a leg skipped in the run before and the merge job: replaced success" \
  "$(is "$(wk_line 'dispatch-browser / dashboard')|$(wk_line 'dispatch-browser / shard (4)')|$(wk_line 'dispatch-browser / alone (webkit-alone)')|$(wk_line 'dispatch-browser / merge')" \
    "replaced	success	$wk_r1|replaced	success	$wk_r1|replaced	success	$wk_r1|replaced	success	$wk_r1")"
check "every job of the work is replaced, and still one dispatch" \
  "$(is "$wk_status|$(wk_lines replaced)|$(wk_states)|$(wk_posts)" "0|$(wb_owed)|replaced|1")"

wk_case "work: WK12 a bare skipped shard of the run before takes its six legs' results" ft
wb_lost_dashboard "$wb_bare_shard"
wb_dispatched
check "the dashboard is a lost runner and the merge job after it is CL9b" \
  "$(is "$(contains "$wk_err" '^ci-ok-replace: dispatch-browser / dashboard: CL8 (outside)$') $(contains "$wk_err" '^ci-ok-replace: dispatch-browser / merge: CL9b (outside)$')" 'true true')"
check "one dispatch; the bare shard is replacing replacement 1 with every job of the work" \
  "$(is "$wk_status|$(wk_posts)|$(wk_lines replacing)|$(wk_line 'dispatch-browser / shard')" "0|1|$(wb_owed)|replacing	$wk_r1")"
wk_run $wk_r1 dispatch-browser 1 in_progress '' "$wb_starting"
wk_tick
wk_verdict success
check "while replacement 1 runs: replacing, no replaced line" "$(is "$wk_status|$(wk_states)|$(wk_lines replaced)" '0|replacing|')"
# The replacement lists the dashboard, shard (1) to shard (6), the merge job and every other job of
# dispatch-browser, all success.
wk_run $wk_r1 dispatch-browser 1 completed success "$wb_passed"' | map(select(.name != "dispatch-browser / shard"))
  | reduce range(1; 7) as $n (.; add("dispatch-browser / shard (\($n))"; "success"))'
wk_tick
wk_verdict success
legs=''
for n in 1 2 3 4 5 6; do legs+="$(wk_line "dispatch-browser / shard ($n)")|"; done
check "a replaced success line for each of the six legs" \
  "$(is "$legs" "$(for n in 1 2 3 4 5 6; do printf 'replaced\tsuccess\t%s|' $wk_r1; done)")"
check "one for the bare dispatch-browser / shard" "$(is "$(wk_line 'dispatch-browser / shard')" "replaced	success	$wk_r1")"
check "and one for every other owed job, the dashboard and the merge job among them; still one dispatch" \
  "$(is "$wk_status|$(wk_lines replaced)|$(wk_states)|$(wk_posts)" \
    "0|$({ wb_owed; printf 'dispatch-browser / shard (%s)\n' 1 2 3 4 5 6; } | sort)|replaced|1")"

wk_case 'work: WK13 a bare skipped shard with one leg missing in the replacement fails' ft
wb_lost_dashboard "$wb_bare_shard"
wb_dispatched
check "one dispatch, of the work dispatch-browser" "$(is "$(wk_posts) $(contains "$(wk_post 1)" '-f inputs\[job\]=dispatch-browser ')" '1 true')"
# The replacement of the case before with no shard (4).
wk_run $wk_r1 dispatch-browser 1 completed success "$wb_passed"' | map(select(.name != "dispatch-browser / shard"))
  | reduce (range(1; 7) | select(. != 4)) as $n (.; add("dispatch-browser / shard (\($n))"; "success"))'
wk_tick
wk_verdict success
cause="replacement run $wk_r1 did not run dispatch-browser / shard (4)"
check "the bare shard is no-replacement naming the leg the replacement did not run" \
  "$(is "$wk_status|$(wk_line 'dispatch-browser / shard')" "0|no-replacement	$cause")"
check "the group fails: every job of the work is no-replacement, none replaced, one dispatch" \
  "$(is "$(wk_lines no-replacement)|$(wk_states)|$(wk_lines replaced)|$(wk_posts)" "$(wb_owed)|no-replacement||1")"
wk_tick
wk_verdict success
check "a later read stays there and makes no further dispatch" \
  "$(is "$wk_status|$(wk_line 'dispatch-browser / shard')|$(wk_states)|$(wk_posts)" "0|no-replacement	$cause|no-replacement|1")"

wk_case 'work: WK13 a lost leg whose replacement lists its job bare and skipped fails' ft
wk_before
wk_serve $wb_fb
wk_serve $wb_merge
wb_dispatched
check "one dispatch, of the work dispatch-browser" "$(is "$(wk_posts) $(contains "$(wk_post 1)" '-f inputs\[job\]=dispatch-browser ')" '1 true')"
# Stated mutation, the listing shape of F-u: the replacement lists `dispatch-browser / shard` once,
# under its bare id, skipped, and no leg of it; every other job of dispatch-browser succeeded.
wk_run $wk_r1 dispatch-browser 1 completed success "$wb_passed"' | map(if .name == "dispatch-browser / shard (1)" then .name = "dispatch-browser / shard" | to("skipped")
  elif (.name | startswith("dispatch-browser / shard (")) then empty else . end)'
wk_tick
wk_verdict success
cause="replacement run $wk_r1 did not run dispatch-browser / shard (3)"
check "the lost leg takes the bare skip, which is no run of it: no-replacement naming it" \
  "$(is "$wk_status|$(wk_line 'dispatch-browser / shard (3)')" "0|no-replacement	$cause")"
check "the group fails: every job of the work is no-replacement, none replaced, one dispatch" \
  "$(is "$(wk_lines no-replacement)|$(wk_states)|$(wk_lines replaced)|$(wk_posts)" "$(wb_owed)|no-replacement||1")"

# wb_r1_spent [<jq program>]: the work dispatch-browser of F-t's run, changed by the program,
# dispatched, GitHub answering the second dispatch 200 with replacement 2; replacement 1 runs its
# legs, and a read while it runs; then its shard (3) loses its runner as the run before's did (F-b's
# record as that job, its answers served under its id) while its shard (5) runs on, and the first
# read after that loss.
wb_r1_spent() {
  wk_before "${1:-.}"
  wk_serve $wb_fb
  wk_serve $wb_merge
  wk_answer 2 200 $wk_r2
  wb_dispatched
  wk_run $wk_r1 dispatch-browser 1 in_progress '' "$wb_running"
  wk_tick
  wk_verdict success
  check "while replacement 1 runs with no lost job: replacing it, one dispatch" \
    "$(is "$wk_status|$(wk_states)|$(wk_posts)|$(wk_line 'dispatch-browser / shard (3)')" "0|replacing|1|replacing	$wk_r1")"
  wk_run $wk_r1 dispatch-browser 1 in_progress '' "$wb_running"' | '"$wb_passed"' | job("dispatch-browser / shard (5)"; "in_progress")
    | '"$(wb_as $wb_fb 'dispatch-browser / shard (3)')"
  wk_serve $wb_fb "$(wk_id $wk_r1 'dispatch-browser / shard (3)')"
  wk_tick
  wk_verdict success
}

wk_case 'work: WK14 attempt 2 goes on the first read after the cancel while replacement 1 runs on' ft
# Stated mutation: F-t's run read just after shard (3) lost its runner, every other leg still
# running and the merge job, which needs them all, not listed yet.
wb_r1_spent 'map(select(.name != "dispatch-browser / merge"))
  | map(if (.name | test("^dispatch-browser / (shard|alone|multiprocess|embedder|visual)")) and .name != "dispatch-browser / shard (3)"
      then to("in_progress") else . end)'
check "the first read after replacement 1 lost shard (3) makes the second dispatch" "$(is "$wk_status $(wk_posts)" '0 2')"
post=$(wk_post 2)
check "with attempt 2, the same replaced run and the work dispatch-browser" \
  "$(is "$(contains "$post" '-f inputs\[attempt\]=2') $(contains "$post" "-f inputs\[replaces-run\]=$wk_run_id") $(contains "$post" '-f inputs\[job\]=dispatch-browser ')" 'true true true')"
check "no new upload: every job of the work is replacing replacement 2" \
  "$(is "$(wk_states)|$(wk_lines replacing)|$(wk_line 'dispatch-browser / shard (3)')" "replacing|$(wb_owed)|replacing	$wk_r2")"
# Replacement 2 runs, and completes with every job of dispatch-browser success 8 minutes after the
# second dispatch. The run before's legs end 4 minutes after it, as captured, and its merge job is
# then listed and runs (a stated mutation: in_progress). Replacement 1's shard (5) runs on past
# minute 15.
spent_at=$(cat "$wk_root/gh/clock")
wk_run $wk_r2 dispatch-browser 2 completed success "$wb_passed_merge"
wk_stamp $((spent_at + 480)) "$wk_root/gh/attempt1/$wk_r2.json" "$wk_root/gh/attempt1-jobs/$wk_r2.json"
wk_run $wk_r2 dispatch-browser 2 in_progress '' "$wb_starting"
for minute in $(seq 1 16); do
  if [ "$minute" = 4 ]; then wk_before 'job("dispatch-browser / merge"; "in_progress")'; fi
  wk_tick
  wk_verdict success
  [ "$wk_status|$(wk_states)|$(wk_posts)" = '0|replacing|2' ] || break
done
check "for 16 minutes after the cancel, replacement 2 completed at minute 8: replacing replacement 2, no replaced line, two dispatches" \
  "$(is "$minute|$wk_status|$(wk_states)|$(wk_lines replaced)|$(wk_posts)|$(wk_line 'dispatch-browser / shard (3)')" "16|0|replacing||2|replacing	$wk_r2")"
check "every job of the run before is listed, the running merge job among them, and replacing" \
  "$(is "$(wk_lines replacing)|$(wk_line 'dispatch-browser / merge')" "$(wb_owed)|replacing	$wk_r2")"
check "replacement 1 runs on: no call cancelled it" "$(is "$(grep -c -e '/cancel' "$wk_root/gh/calls" || true)" 0)"
wk_also 'work: WK14 the results come from replacement 2'
# Replacement 1 completes, failure: its shard (5) succeeded, and its merge job then ran and failed
# on the lines of F-t's merge job (that record as its own, its answers served under its id).
wk_run $wk_r1 dispatch-browser 1 completed failure "$wb_passed"' | '"$(wb_as $wb_fb 'dispatch-browser / shard (3)')"' | '"$(wb_as $wb_merge 'dispatch-browser / merge')"
wk_serve $wb_merge "$(wk_id $wk_r1 'dispatch-browser / merge')"
wk_tick
wk_verdict success
check "both replacements completed while the run before's merge job runs: replacing replacement 2, no replaced line" \
  "$(is "$wk_status|$(wk_states)|$(wk_lines replaced)|$(wk_posts)|$(wk_line 'dispatch-browser / merge')" "0|replacing||2|replacing	$wk_r2")"
# The run before's merge job then ends as captured, after its lost shard (3).
wk_before
wk_tick
wk_verdict success
check "the run before's merge job is CL9b" "$(contains "$wk_err" '^ci-ok-replace: dispatch-browser / merge: CL9b (outside)$')"
check "once both replacements completed and every job of the run before ended: every job of the work replaced, still two dispatches" \
  "$(is "$wk_status|$(wk_lines replaced)|$(wk_states)|$(wk_posts)" "0|$(wb_owed)|replaced|2")"
check "with replacement 2's results, shard (3) and the merge job among them" \
  "$(is "$(wk_line 'dispatch-browser / shard (3)')|$(wk_line 'dispatch-browser / merge')" "replaced	success	$wk_r2|replaced	success	$wk_r2")"
check "no line names replacement 1" "$(is "$(contains "$wk_out" "$wk_r1")" false)"
check "both replacements were read at GitHub's attempt 1 alone" "$(is "$(wk_never_latest $wk_r1) $(wk_never_latest $wk_r2)" 'true true')"

wk_case 'work: WK14b a failure that replacement 1 reports after attempt 2 still fails the group' ft
wb_r1_spent
check "replacement 1 lost shard (3): attempt 2" "$(is "$wk_status|$(wk_posts)|$(wk_line 'dispatch-browser / shard (3)')" "0|2|replacing	$wk_r2")"
wk_run $wk_r2 dispatch-browser 2 completed success "$wb_passed"
wk_tick
wk_verdict success
check "replacement 2 completed while replacement 1 runs on: replacing replacement 2, no replaced line" \
  "$(is "$wk_status|$(wk_states)|$(wk_lines replaced)|$(wk_line 'dispatch-browser / merge')" "0|replacing||replacing	$wk_r2")"
# Replacement 1's shard (5) then fails on its own: F-h's record as that job, its answers served under
# its id; replacement 1 still runs, its merge job not listed yet.
wk_run $wk_r1 dispatch-browser 1 in_progress '' "$wb_running"' | '"$wb_passed"' | '"$(wb_as $wb_fb 'dispatch-browser / shard (3)')"' | '"$(wb_as $wb_fh 'dispatch-browser / shard (5)')"
wk_serve $wb_fh "$(wk_id $wk_r1 'dispatch-browser / shard (5)')"
wk_tick
wk_verdict success
cause="the group fails already: dispatch-browser / shard (5) of replacement run $wk_r1 ended failure"
check "on that read every job of the work is no-replacement naming replacement 1's failure" \
  "$(is "$wk_status|$(wk_lines no-replacement)|$(wk_line 'dispatch-browser / shard (3)')" "0|$(wb_owed)|no-replacement	$cause")"
check "no line is replaced, and no further dispatch" "$(is "$(wk_states)|$(wk_lines replaced)|$(wk_posts)" 'no-replacement||2')"
wk_tick
wk_verdict success
check "a later read stays there and makes no further dispatch" \
  "$(is "$wk_status|$(wk_line 'dispatch-browser / merge')|$(wk_states)|$(wk_posts)" "0|no-replacement	$cause|no-replacement|2")"

# wb_sibling_dispatched: F-t's run read while its shards still ran, the work dispatch-browser
# dispatched. Stated mutations: shard (5) is running, and the merge job, whose needs have not all
# ended, is not listed yet.
wb_shard5_running='job("dispatch-browser / shard (5)"; "in_progress") | map(select(.name != "dispatch-browser / merge"))'
wb_sibling_dispatched() {
  wk_before "$wb_shard5_running"
  wk_serve $wb_fb
  wb_dispatched
  check "one dispatch, of the work dispatch-browser, beside the running sibling" \
    "$(is "$(wk_posts) $(contains "$(wk_post 1)" '-f inputs\[job\]=dispatch-browser ')" '1 true')"
  check "every job of the work, the running sibling's too, is replacing replacement 1" \
    "$(is "$wk_status|$(wk_lines replacing)|$(wk_line 'dispatch-browser / shard (5)')" "0|$(wb_owed)|replacing	$wk_r1")"
}
# wb_shard5_fails: shard (5) of the run before then fails on its own: F-h's record as that job, its
# answers served; the merge job is still not listed.
wb_shard5_fails() {
  wk_before 'set("dispatch-browser / shard (5)"; $fh) | map(select(.name != "dispatch-browser / merge"))' \
    --argjson fh "$(wk_record $wb_fh '.name = "dispatch-browser / shard (5)"')"
  wk_serve $wb_fh
}

wk_case 'work: WK22 a sibling that fails before the replacement passes still fails the group' ft
wb_sibling_dispatched
wk_run $wk_r1 dispatch-browser 1 in_progress '' "$wb_starting"
wk_tick
wk_verdict success
check "while replacement 1 runs: replacing, one dispatch" "$(is "$wk_status|$(wk_states)|$(wk_posts)" '0|replacing|1')"
wb_shard5_fails
wk_tick
wk_verdict success
check "the sibling failed on its own: CL10" "$(contains "$wk_err" '^ci-ok-replace: dispatch-browser / shard (5): CL10 (failure)$')"
check "on that read every line of an ended job is no-replacement naming the sibling" \
  "$(is "$wk_status|$(wk_lines no-replacement)|$(wk_line 'dispatch-browser / shard (3)')" "0|$(wb_owed 'dispatch-browser / shard (5)')|no-replacement	$wb_shard5_failed")"
check "the sibling keeps its own conclusion: no line" "$(is "$(wk_line 'dispatch-browser / shard (5)')" '')"
wk_run $wk_r1 dispatch-browser 1 completed success "$wb_passed_merge"
wk_tick
wk_verdict success
check "the replacement then passes every shard: still no-replacement for every ended job, none replaced, one dispatch" \
  "$(is "$wk_status|$(wk_lines no-replacement)|$(wk_line 'dispatch-browser / shard (3)')|$(wk_lines replaced)|$(wk_posts)" \
    "0|$(wb_owed 'dispatch-browser / shard (5)')|no-replacement	$wb_shard5_failed||1")"
check "and the sibling still has no line" "$(is "$(wk_line 'dispatch-browser / shard (5)')" '')"

wk_case 'work: WK22 a replacement that passes before a sibling fails still fails the group' ft
wb_sibling_dispatched
wk_run $wk_r1 dispatch-browser 1 completed success "$wb_passed_merge"
for read in 1 2 3; do
  wk_tick
  wk_verdict success
  [ "$wk_status|$(wk_states)|$(wk_posts)" = '0|replacing|1' ] || break
done
check "the replacement passed every shard while the sibling runs: three reads replacing, no replaced line, one dispatch" \
  "$(is "$read|$wk_status|$(wk_states)|$(wk_lines replaced)|$(wk_posts)|$(wk_line 'dispatch-browser / shard (3)')" "3|0|replacing||1|replacing	$wk_r1")"
wb_shard5_fails
wk_tick
wk_verdict success
check "the sibling then fails: on that read every line of an ended job is no-replacement naming it" \
  "$(is "$wk_status|$(wk_lines no-replacement)|$(wk_line 'dispatch-browser / shard (3)')" "0|$(wb_owed 'dispatch-browser / shard (5)')|no-replacement	$wb_shard5_failed")"
check "the sibling keeps its own conclusion, no line is replaced, one dispatch" \
  "$(is "$(wk_line 'dispatch-browser / shard (5)')|$(wk_states)|$(wk_lines replaced)|$(wk_posts)" '|no-replacement||1')"

# wb_merge_running: F-t's run read while its merge job still ran and every other job had ended (a
# stated mutation: the merge job in_progress, as from 22:17:45Z to 22:18:53Z), the work
# dispatch-browser dispatched, its replacement completed with every job of dispatch-browser success,
# and the read after.
wb_merge_running() {
  wk_before 'job("dispatch-browser / merge"; "in_progress")'
  wk_serve $wb_fb
  wb_dispatched
  check "one dispatch, of the work dispatch-browser" "$(is "$(wk_posts) $(contains "$(wk_post 1)" '-f inputs\[job\]=dispatch-browser ')" '1 true')"
  wk_run $wk_r1 dispatch-browser 1 completed success "$wb_passed"
  wk_tick
  wk_verdict success
}

wk_case 'work: WK12b a sibling of the run before still running keeps the lines replacing' ft
wb_merge_running
for read in 1 2 3; do
  [ "$wk_status|$(wk_states)|$(wk_posts)" = '0|replacing|1' ] || break
  [ "$read" = 3 ] || { wk_tick; wk_verdict success; }
done
check "the replacement completed, the merge job of the run before runs: three reads replacing, no replaced line, one dispatch" \
  "$(is "$read|$wk_status|$(wk_states)|$(wk_lines replaced)|$(wk_posts)" '3|0|replacing||1')"
check "every job of the work, the running merge job's too, is replacing replacement 1" \
  "$(is "$(wk_lines replacing)|$(wk_line 'dispatch-browser / merge')" "$(wb_owed)|replacing	$wk_r1")"
wk_also 'work: WK12b the sibling then fails and every line becomes no-replacement'
# The merge job then fails on its own: F-t's merge record with the stated mutation of `class: a
# merge job that also reports a failed row is a failure` (ci-ok-replace.test.sh), the line `the
# merged report holds 1 failed rows; …` in step 14's segment and among its annotations.
wk_before
wk_serve $wb_merge
row='the merged report holds 1 failed rows; reading three above says which legs they came from'
awk -v row="$row" 'NR == 3929 { print "2026-12-01T22:18:39.4812500Z ##[error]" row } { print }' "$wk_fixtures/job-$wb_merge.log" \
  > "$wk_root/gh/logs/$wb_merge"
jq --arg row "$row" '. + [{annotation_level: "failure", message: $row}]' "$wk_fixtures/annotations-$wb_merge.json" \
  > "$wk_root/gh/annotations/$wb_merge.json"
wk_tick
wk_verdict success
check "the merge job failed on its own: CL10" "$(contains "$wk_err" '^ci-ok-replace: dispatch-browser / merge: CL10 (failure)$')"
check "every line of an ended job is no-replacement naming the merge job" \
  "$(is "$wk_status|$(wk_lines no-replacement)|$(wk_line 'dispatch-browser / shard (3)')" "0|$(wb_owed 'dispatch-browser / merge')|no-replacement	$wb_merge_failed")"
check "the merge job keeps its own conclusion, no line is replaced, one dispatch" \
  "$(is "$(wk_line 'dispatch-browser / merge')|$(wk_states)|$(wk_lines replaced)|$(wk_posts)" '|no-replacement||1')"

wk_case 'work: WK12b the sibling then passes and the lines become replaced' ft
wb_merge_running
check "the replacement completed, the merge job of the run before runs: replacing, no replaced line" \
  "$(is "$wk_status|$(wk_states)|$(wk_lines replaced)|$(wk_posts)" '0|replacing||1')"
# The merge job then passes: its conclusion and its failed steps' made success (a stated mutation).
wk_before 'set("dispatch-browser / merge"; .conclusion = "success" | .steps |= map(if .conclusion == "failure" then .conclusion = "success" else . end))'
wk_tick
wk_verdict success
check "every job of the work is replaced with the replacement's result, the merge job's too" \
  "$(is "$wk_status|$(wk_lines replaced)|$(wk_line 'dispatch-browser / merge')|$(wk_line 'dispatch-browser / shard (3)')" \
    "0|$(wb_owed)|replaced	success	$wk_r1|replaced	success	$wk_r1")"
check "and still one dispatch" "$(is "$(wk_states)|$(wk_posts)" 'replaced|1')"
