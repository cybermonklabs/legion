#!/usr/bin/env bash
# The `work:` cases of ci-ok-replace.sh's verdict for the work dispatch-browser: a lost shard, or a
# lost dashboard and the legs it leaves skipped, a matrix job that GitHub lists once under its bare
# id, a second replacement while the first runs on (WK14, WK14b), and a sibling of the run before
# that still runs, fails or passes beside the replacement (WK12b, WK22).
#
# Sourced, never run, by ci-ok-replace-work.test.sh after ci-ok-replace-work-test-lib.sh, whose
# stand-in GitHub, clock and helpers (wk_*) these cases drive the real script with, as separate
# `verdict` processes on one CI_OK_REPLACE_STATE: the two reads around the upload of the record in
# one minute, as the wait makes them, and every later read 60 stand-in seconds after the one before.
# Every class is the script's own, read from the records, annotations and logs GitHub recorded.
# Each case reads the run before F-t, run 46755306161: `dispatch-browser / shard (3)` lost its
# runner (F-b, job 143030674554) while every other leg succeeded. That run also lists
# `dispatch-browser / merge`, a job INFRA-7837 removed from dispatch-browser.yaml; wk_before leaves
# it out of every run before, so each case reads the jobs this tree judges. Each change a case makes
# to a fixture is named beside it as a stated mutation; no fixture file is edited.

# F-t's dashboard; F-b and F-h are the library's wk_fb and wk_fh.
wb_dashboard=143029640744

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

# A replacement run that has started: binaries and dashboard run, and no job that needs them is
# listed yet, as GitHub lists a job only once its needs have ended.
wb_starting='map(select((.name | startswith("dispatch-browser / ") | not)
    or .name == "dispatch-browser / binaries" or .name == "dispatch-browser / dashboard"))
  | jobs("^dispatch-browser / (binaries|dashboard)$"; "in_progress")'
# A replacement run whose legs run: binaries and dashboard succeeded, and every leg runs.
wb_running='jobs("^dispatch-browser / (binaries|dashboard)$"; "success")
  | jobs("^dispatch-browser / (shard|alone|multiprocess|embedder|visual)"; "in_progress")'
# A replacement run whose every job of dispatch-browser succeeded.
wb_passed='jobs("^dispatch-browser / "; "success")'

# wb_lost_dashboard [<jq program>]: F-t's run with stated mutations: `dispatch-browser / dashboard`
# is F-b's record, its answers served under the dashboard's id, and every leg is skipped (no leg
# needs the dashboard since INFRA-7838, which waits for it in place, so a skipped leg here is no
# lost job: it is owed by the work alone). The program changes the run further.
wb_lost_dashboard() {
  wk_before 'map(if .name == "dispatch-browser / dashboard" then $fb
      elif (.name | test("^dispatch-browser / (shard|alone|multiprocess|embedder|visual)")) then .conclusion = "skipped" | .steps = []
      else . end)
    | '"${1:-.}" \
    --argjson fb "$(wk_record $wk_fb '.id = '$wb_dashboard' | .name = "dispatch-browser / dashboard"')"
  wk_serve $wk_fb $wb_dashboard
}

# Stated mutation: GitHub lists `dispatch-browser / shard` once, under its bare id, skipped, in place
# of its six legs, as it lists a matrix job that ended before its legs were made (F-u's run
# 47376410725 lists `dispatch-browser-pr / shard` so).
wb_bare_shard='map(if .name == "dispatch-browser / shard (1)" then .name = "dispatch-browser / shard"
  elif (.name | startswith("dispatch-browser / shard (")) then empty else . end)'

wk_case 'work: a lost shard makes one work that recovers' ft
wk_before
wk_serve $wk_fb
wk_dispatched dispatch_browser=true
check "shard (3) is a lost runner" "$(wk_is_class 'dispatch-browser / shard (3)' CL8)"
check "one work: one dispatch, of the work dispatch-browser, attempt 1" \
  "$(is "$(wk_posts) $(contains "$(wk_post 1)" '-f inputs\[job\]=dispatch-browser ') $(contains "$(wk_post 1)" '-f inputs\[attempt\]=1')" '1 true true')"
check "every job of dispatch-browser is replacing replacement 1" \
  "$(is "$wk_status|$(wk_lines replacing)|$(wk_line 'dispatch-browser / dashboard')" "0|$(wb_owed)|replacing	$wk_r1")"
wk_run $wk_r1 dispatch-browser 1 in_progress '' "$wb_starting"
wk_tick
wk_verdict success
check "while replacement 1 runs: replacing, no replaced line, one dispatch" \
  "$(is "$wk_status|$(wk_states)|$(wk_lines replaced)|$(wk_posts)" '0|replacing||1')"
wk_run $wk_r1 dispatch-browser 1 completed success "$wb_passed"
wk_tick
wk_verdict success
check "once it completed, its passing shard and dashboard give both replaced success" \
  "$(is "$(wk_line 'dispatch-browser / shard (3)')|$(wk_line 'dispatch-browser / dashboard')" "replaced	success	$wk_r1|replaced	success	$wk_r1")"
check "every other job of the work takes its result too, and still one dispatch" \
  "$(is "$wk_status|$(wk_lines replaced)|$(wk_states)|$(wk_posts)" "0|$(wb_owed)|replaced|1")"
check "the replacement was read at GitHub's attempt 1 alone" "$(wk_never_latest $wk_r1)"

wk_case 'work: a lost dashboard and its skipped legs make one work that recovers' ft
wb_lost_dashboard
wk_dispatched dispatch_browser=true
check "the dashboard is a lost runner" "$(wk_is_class 'dispatch-browser / dashboard' CL8)"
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
check "the dashboard and the legs skipped in the run before: replaced success" \
  "$(is "$(wk_line 'dispatch-browser / dashboard')|$(wk_line 'dispatch-browser / shard (4)')|$(wk_line 'dispatch-browser / alone (webkit-alone)')" \
    "replaced	success	$wk_r1|replaced	success	$wk_r1|replaced	success	$wk_r1")"
check "every job of the work is replaced, and still one dispatch" \
  "$(is "$wk_status|$(wk_lines replaced)|$(wk_states)|$(wk_posts)" "0|$(wb_owed)|replaced|1")"

wk_case "work: WK12 a bare skipped shard of the run before takes its six legs' results" ft
wb_lost_dashboard "$wb_bare_shard"
wk_dispatched dispatch_browser=true
check "the dashboard is a lost runner" "$(wk_is_class 'dispatch-browser / dashboard' CL8)"
check "one dispatch; the bare shard is replacing replacement 1 with every job of the work" \
  "$(is "$wk_status|$(wk_posts)|$(wk_lines replacing)|$(wk_line 'dispatch-browser / shard')" "0|1|$(wb_owed)|replacing	$wk_r1")"
wk_run $wk_r1 dispatch-browser 1 in_progress '' "$wb_starting"
wk_tick
wk_verdict success
check "while replacement 1 runs: replacing, no replaced line" "$(is "$wk_status|$(wk_states)|$(wk_lines replaced)" '0|replacing|')"
# The replacement lists the dashboard, shard (1) to shard (6) and every other job of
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
check "and one for every other owed job, the dashboard among them; still one dispatch" \
  "$(is "$wk_status|$(wk_lines replaced)|$(wk_states)|$(wk_posts)" \
    "0|$({ wb_owed; printf 'dispatch-browser / shard (%s)\n' 1 2 3 4 5 6; } | sort)|replaced|1")"

wk_case 'work: WK13 a bare shard cancelled before its legs, with one leg missing in the replacement, fails' ft
# The lost instance is the bare shard: GitHub lists it once under its bare id (wb_bare_shard), and a
# cancel ended it before a runner took it (never_ran, as F-o's record shows such a job), so it is
# cancelled from outside, CL7. A skipped bare shard would be no lost instance here: since
# INFRA-7838 the shard job of dispatch-browser.yaml has no `needs:` (b5a43c58, `shard:` waits in
# place for binaries and dashboard), so a lost dashboard leaves no leg skipped because of it.
wb_lost_dashboard "$wb_bare_shard"' | set("dispatch-browser / shard"; never_ran)'
wk_dispatched dispatch_browser=true
check "the bare shard is cancelled from outside before its legs: CL7" "$(wk_is_class 'dispatch-browser / shard' CL7)"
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
wk_serve $wk_fb
wk_dispatched dispatch_browser=true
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
  wk_serve $wk_fb
  wk_answer 2 200 $wk_r2
  wk_dispatched dispatch_browser=true
  wk_run $wk_r1 dispatch-browser 1 in_progress '' "$wb_running"
  wk_tick
  wk_verdict success
  check "while replacement 1 runs with no lost job: replacing it, one dispatch" \
    "$(is "$wk_status|$(wk_states)|$(wk_posts)|$(wk_line 'dispatch-browser / shard (3)')" "0|replacing|1|replacing	$wk_r1")"
  wk_run $wk_r1 dispatch-browser 1 in_progress '' "$wb_running"' | '"$wb_passed"' | job("dispatch-browser / shard (5)"; "in_progress")
    | '"$(wb_as $wk_fb 'dispatch-browser / shard (3)')"
  wk_serve $wk_fb "$(wk_id $wk_r1 'dispatch-browser / shard (3)')"
  wk_tick
  wk_verdict success
}

wk_case 'work: WK14 attempt 2 goes on the first read after the cancel while replacement 1 runs on' ft
# Stated mutation: F-t's run read just after shard (3) lost its runner, every other leg still
# running.
wb_r1_spent 'map(if (.name | test("^dispatch-browser / (shard|alone|multiprocess|embedder|visual)")) and .name != "dispatch-browser / shard (3)"
      then to("in_progress") else . end)'
check "the first read after replacement 1 lost shard (3) makes the second dispatch" "$(is "$wk_status $(wk_posts)" '0 2')"
post=$(wk_post 2)
check "with attempt 2, the same replaced run and the work dispatch-browser" \
  "$(is "$(contains "$post" '-f inputs\[attempt\]=2') $(contains "$post" "-f inputs\[replaces-run\]=$wk_run_id") $(contains "$post" '-f inputs\[job\]=dispatch-browser ')" 'true true true')"
check "no new upload: every job of the work is replacing replacement 2" \
  "$(is "$(wk_states)|$(wk_lines replacing)|$(wk_line 'dispatch-browser / shard (3)')" "replacing|$(wb_owed)|replacing	$wk_r2")"
# Replacement 2 runs, and completes with every job of dispatch-browser success 8 minutes after the
# second dispatch. The run before's legs end 4 minutes after it, as captured, but its shard (5),
# which still runs (a stated mutation: in_progress, wk_shard5_running). Replacement 1's shard (5)
# runs on past minute 15.
spent_at=$(cat "$wk_root/gh/clock")
wk_run $wk_r2 dispatch-browser 2 completed success "$wb_passed"
wk_stamp $((spent_at + 480)) "$wk_root/gh/attempt1/$wk_r2.json" "$wk_root/gh/attempt1-jobs/$wk_r2.json"
wk_run $wk_r2 dispatch-browser 2 in_progress '' "$wb_starting"
for minute in $(seq 1 16); do
  if [ "$minute" = 4 ]; then wk_before "$wk_shard5_running"; fi
  wk_tick
  wk_verdict success
  [ "$wk_status|$(wk_states)|$(wk_posts)" = '0|replacing|2' ] || break
done
check "for 16 minutes after the cancel, replacement 2 completed at minute 8: replacing replacement 2, no replaced line, two dispatches" \
  "$(is "$minute|$wk_status|$(wk_states)|$(wk_lines replaced)|$(wk_posts)|$(wk_line 'dispatch-browser / shard (3)')" "16|0|replacing||2|replacing	$wk_r2")"
check "every job of the run before is listed, its running shard (5) among them, and replacing" \
  "$(is "$(wk_lines replacing)|$(wk_line 'dispatch-browser / shard (5)')" "$(wb_owed)|replacing	$wk_r2")"
check "replacement 1 runs on: no call cancelled it" "$(is "$(grep -c -e '/cancel' "$wk_root/gh/calls" || true)" 0)"
wk_also 'work: WK14 the results come from replacement 2'
# Replacement 1 completes, failure: its shard (5) succeeded, and its shard (3) is the lost runner
# that made attempt 2 (F-b's record as its own, its answers served under its id).
wk_run $wk_r1 dispatch-browser 1 completed failure "$wb_passed"' | '"$(wb_as $wk_fb 'dispatch-browser / shard (3)')"
wk_serve $wk_fb "$(wk_id $wk_r1 'dispatch-browser / shard (3)')"
wk_tick
wk_verdict success
check "both replacements completed while the run before's shard (5) runs: replacing replacement 2, no replaced line" \
  "$(is "$wk_status|$(wk_states)|$(wk_lines replaced)|$(wk_posts)|$(wk_line 'dispatch-browser / shard (5)')" "0|replacing||2|replacing	$wk_r2")"
# The run before's shard (5) then ends as captured, success.
wk_before
wk_tick
wk_verdict success
check "once both replacements completed and every job of the run before ended: every job of the work replaced, still two dispatches" \
  "$(is "$wk_status|$(wk_lines replaced)|$(wk_states)|$(wk_posts)" "0|$(wb_owed)|replaced|2")"
check "with replacement 2's results, shard (3) and shard (5) among them" \
  "$(is "$(wk_line 'dispatch-browser / shard (3)')|$(wk_line 'dispatch-browser / shard (5)')" "replaced	success	$wk_r2|replaced	success	$wk_r2")"
check "no line names replacement 1" "$(is "$(contains "$wk_out" "$wk_r1")" false)"
check "both replacements were read at GitHub's attempt 1 alone" "$(is "$(wk_never_latest $wk_r1) $(wk_never_latest $wk_r2)" 'true true')"

wk_case 'work: WK14b a failure that replacement 1 reports after attempt 2 still fails the group' ft
wb_r1_spent
check "replacement 1 lost shard (3): attempt 2" "$(is "$wk_status|$(wk_posts)|$(wk_line 'dispatch-browser / shard (3)')" "0|2|replacing	$wk_r2")"
wk_run $wk_r2 dispatch-browser 2 completed success "$wb_passed"
wk_tick
wk_verdict success
check "replacement 2 completed while replacement 1 runs on: replacing replacement 2, no replaced line" \
  "$(is "$wk_status|$(wk_states)|$(wk_lines replaced)|$(wk_line 'dispatch-browser / dashboard')" "0|replacing||replacing	$wk_r2")"
# Replacement 1's shard (5) then fails on its own: F-h's record as that job, its answers served under
# its id; replacement 1 still runs.
wk_run $wk_r1 dispatch-browser 1 in_progress '' "$wb_running"' | '"$wb_passed"' | '"$(wb_as $wk_fb 'dispatch-browser / shard (3)')"' | '"$(wb_as $wk_fh 'dispatch-browser / shard (5)')"
wk_serve $wk_fh "$(wk_id $wk_r1 'dispatch-browser / shard (5)')"
wk_tick
wk_verdict success
cause="the group fails already: dispatch-browser / shard (5) of replacement run $wk_r1 ended failure"
check "on that read every job of the work is no-replacement naming replacement 1's failure" \
  "$(is "$wk_status|$(wk_lines no-replacement)|$(wk_line 'dispatch-browser / shard (3)')" "0|$(wb_owed)|no-replacement	$cause")"
check "no line is replaced, and no further dispatch" "$(is "$(wk_states)|$(wk_lines replaced)|$(wk_posts)" 'no-replacement||2')"
wk_tick
wk_verdict success
check "a later read stays there and makes no further dispatch" \
  "$(is "$wk_status|$(wk_line 'dispatch-browser / dashboard')|$(wk_states)|$(wk_posts)" "0|no-replacement	$cause|no-replacement|2")"

# wb_sibling_dispatched: F-t's run read while its shards still ran (wk_shard5_running), the work
# dispatch-browser dispatched. Its shard (5) then fails on its own: wk_shard5_fails.
wb_sibling_dispatched() {
  wk_before "$wk_shard5_running"
  wk_serve $wk_fb
  wk_dispatched dispatch_browser=true
  check "one dispatch, of the work dispatch-browser, beside the running sibling" \
    "$(is "$(wk_posts) $(contains "$(wk_post 1)" '-f inputs\[job\]=dispatch-browser ')" '1 true')"
  check "every job of the work, the running sibling's too, is replacing replacement 1" \
    "$(is "$wk_status|$(wk_lines replacing)|$(wk_line 'dispatch-browser / shard (5)')" "0|$(wb_owed)|replacing	$wk_r1")"
}

wk_case 'work: WK22 a sibling that fails before the replacement passes still fails the group' ft
wb_sibling_dispatched
wk_run $wk_r1 dispatch-browser 1 in_progress '' "$wb_starting"
wk_tick
wk_verdict success
check "while replacement 1 runs: replacing, one dispatch" "$(is "$wk_status|$(wk_states)|$(wk_posts)" '0|replacing|1')"
wk_shard5_fails
wk_tick
wk_verdict success
check "the sibling failed on its own: CL10" "$(contains "$wk_err" '^ci-ok-replace: dispatch-browser / shard (5): CL10 (failure)$')"
check "on that read every line of an ended job is no-replacement naming the sibling" \
  "$(is "$wk_status|$(wk_lines no-replacement)|$(wk_line 'dispatch-browser / shard (3)')" "0|$(wb_owed 'dispatch-browser / shard (5)')|no-replacement	$wk_shard5_failed")"
check "the sibling keeps its own conclusion: no line" "$(is "$(wk_line 'dispatch-browser / shard (5)')" '')"
wk_run $wk_r1 dispatch-browser 1 completed success "$wb_passed"
wk_tick
wk_verdict success
check "the replacement then passes every shard: still no-replacement for every ended job, none replaced, one dispatch" \
  "$(is "$wk_status|$(wk_lines no-replacement)|$(wk_line 'dispatch-browser / shard (3)')|$(wk_lines replaced)|$(wk_posts)" \
    "0|$(wb_owed 'dispatch-browser / shard (5)')|no-replacement	$wk_shard5_failed||1")"
check "and the sibling still has no line" "$(is "$(wk_line 'dispatch-browser / shard (5)')" '')"

wk_case 'work: WK22 a replacement that passes before a sibling fails still fails the group' ft
wb_sibling_dispatched
wk_run $wk_r1 dispatch-browser 1 completed success "$wb_passed"
for read in 1 2 3; do
  wk_tick
  wk_verdict success
  [ "$wk_status|$(wk_states)|$(wk_posts)" = '0|replacing|1' ] || break
done
check "the replacement passed every shard while the sibling runs: three reads replacing, no replaced line, one dispatch" \
  "$(is "$read|$wk_status|$(wk_states)|$(wk_lines replaced)|$(wk_posts)|$(wk_line 'dispatch-browser / shard (3)')" "3|0|replacing||1|replacing	$wk_r1")"
wk_shard5_fails
wk_tick
wk_verdict success
check "the sibling then fails: on that read every line of an ended job is no-replacement naming it" \
  "$(is "$wk_status|$(wk_lines no-replacement)|$(wk_line 'dispatch-browser / shard (3)')" "0|$(wb_owed 'dispatch-browser / shard (5)')|no-replacement	$wk_shard5_failed")"
check "the sibling keeps its own conclusion, no line is replaced, one dispatch" \
  "$(is "$(wk_line 'dispatch-browser / shard (5)')|$(wk_states)|$(wk_lines replaced)|$(wk_posts)" '|no-replacement||1')"

# wb_sibling_running: F-t's run read while its shard (5) still ran and every other job had ended (a
# stated mutation, wk_shard5_running), the work dispatch-browser dispatched, its replacement
# completed with every job of dispatch-browser success, and the read after.
wb_sibling_running() {
  wk_before "$wk_shard5_running"
  wk_serve $wk_fb
  wk_dispatched dispatch_browser=true
  check "one dispatch, of the work dispatch-browser" "$(is "$(wk_posts) $(contains "$(wk_post 1)" '-f inputs\[job\]=dispatch-browser ')" '1 true')"
  wk_run $wk_r1 dispatch-browser 1 completed success "$wb_passed"
  wk_tick
  wk_verdict success
}

wk_case 'work: WK12b a sibling of the run before still running keeps the lines replacing' ft
wb_sibling_running
for read in 1 2 3; do
  [ "$wk_status|$(wk_states)|$(wk_posts)" = '0|replacing|1' ] || break
  [ "$read" = 3 ] || { wk_tick; wk_verdict success; }
done
check "the replacement completed, shard (5) of the run before runs: three reads replacing, no replaced line, one dispatch" \
  "$(is "$read|$wk_status|$(wk_states)|$(wk_lines replaced)|$(wk_posts)" '3|0|replacing||1')"
check "every job of the work, the running shard (5)'s too, is replacing replacement 1" \
  "$(is "$(wk_lines replacing)|$(wk_line 'dispatch-browser / shard (5)')" "$(wb_owed)|replacing	$wk_r1")"
wk_also 'work: WK12b the sibling then fails and every line becomes no-replacement'
# Shard (5) then fails on its own: F-h's record as that job (wk_shard5_fails).
wk_shard5_fails
wk_tick
wk_verdict success
check "shard (5) failed on its own: CL10" "$(contains "$wk_err" '^ci-ok-replace: dispatch-browser / shard (5): CL10 (failure)$')"
check "every line of an ended job is no-replacement naming shard (5)" \
  "$(is "$wk_status|$(wk_lines no-replacement)|$(wk_line 'dispatch-browser / shard (3)')" "0|$(wb_owed 'dispatch-browser / shard (5)')|no-replacement	$wk_shard5_failed")"
check "shard (5) keeps its own conclusion, no line is replaced, one dispatch" \
  "$(is "$(wk_line 'dispatch-browser / shard (5)')|$(wk_states)|$(wk_lines replaced)|$(wk_posts)" '|no-replacement||1')"

wk_case 'work: WK12b the sibling then passes and the lines become replaced' ft
wb_sibling_running
check "the replacement completed, shard (5) of the run before runs: replacing, no replaced line" \
  "$(is "$wk_status|$(wk_states)|$(wk_lines replaced)|$(wk_posts)" '0|replacing||1')"
# Shard (5) then ends as captured, success.
wk_before
wk_tick
wk_verdict success
check "every job of the work is replaced with the replacement's result, shard (5)'s too" \
  "$(is "$wk_status|$(wk_lines replaced)|$(wk_line 'dispatch-browser / shard (5)')|$(wk_line 'dispatch-browser / shard (3)')" \
    "0|$(wb_owed)|replaced	success	$wk_r1|replaced	success	$wk_r1")"
check "and still one dispatch" "$(is "$(wk_states)|$(wk_posts)" 'replaced|1')"
