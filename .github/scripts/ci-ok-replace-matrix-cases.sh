#!/usr/bin/env bash
# The `work:` cases of ci-ok-replace.sh's verdict for the instances of a job and for the lost jobs
# of a work across two replacement runs: the three instance cases of the plan's "The instances of
# a job" on F-u (WK12b), an original leaf that GitHub lists late (WK12b), a lost leg that its
# replacement skipped (WK13), a leg that replacement 1 lost ("The lost jobs of a work", WK14), and
# the builds of the job-level group browser-image-<sha> that two replacements of one work keep,
# with the displaced build of a third (WK14, WK15, the plan's "Fixtures").
#
# Sourced, never run, by ci-ok-replace-work.test.sh after its common setup: the stand-ins, the tree
# and the helpers are ci-ok-replace-work-test-lib.sh's, the checks test-lib.sh's. Each case runs
# the real script as separate processes on reads 60 stand-in seconds apart, and states beside it
# each change it makes to a captured record. A job keeps its id and its life: a job that GitHub
# lists later gets an id of its own, and a job that has ended never changes its conclusion.

# F-c's record (form 3, a lost runner with no log), which a case takes as a job of a replacement.
wkm_fc=$(jq -c . "$wk_fixtures/job-140956701409.json")

# The run before of the F-u cases is F-u's list as a merge group's (wk_group fu), with
# dispatch-browser-pr / merge cancelled from outside before it started, as F-o's record shows such
# a job, with F-a's annotations (a stated mutation): the one lost job, so the one work is
# dispatch-browser-pr.
wkm_merge_lost='set("dispatch-browser-pr / merge"; never_ran)'

# wkm_fu_dispatched [<jq program>]: that run before, changed further by the program, its
# changes-outputs selecting dispatch-browser-pr, read and dispatched as wk_test_dispatched reads
# the work test: replacement 1 answers the dispatch.
wkm_fu_dispatched() {
  wk_before "$wkm_merge_lost | ${1:-.}"
  wk_annotate 145204295791 $wk_fa
  wk_before_artifact dispatch_browser_pr=true
  wk_answer 1 200 $wk_r1
  wk_verdict
  wk_verdict success
}

# The jobs that replacement 1 of the work dispatch-browser-pr runs as F-u ran them: binaries,
# dashboard, embedder, the six shard legs and merge pass; multiprocess, visual and alone, whose
# conditions the pull-request lane skips, are skipped.
wkm_fu_ran='jobs("^dispatch-browser-pr / (binaries|dashboard|embedder|merge|shard \\([1-6]\\))$"; "success")'

# wkm_named <prefix>: the jobs of the run before whose names start with the prefix, sorted.
wkm_named() { jq -r --arg p "$1" '.[] | select(.name | startswith($p)) | .name' "$wk_jobs" | sort; }

wk_case "work: WK12b every leg listed and no bare id ends the wait" fu
wkm_fu_dispatched
check "the lost merge job's work is dispatched once" \
  "$(is "$(wk_posts) $(contains "$(wk_post 1)" '-f inputs\[job\]=dispatch-browser-pr ')" '1 true')"
wk_run $wk_r1 dispatch-browser-pr 1 completed success "$wkm_fu_ran"
wk_tick
wk_verdict success
check "the run before lists shard (1) to (6) and no bare shard: every line is replaced on the first read after the replacement completed" \
  "$(is "$(wk_states)|$(wk_lines replaced)" "replaced|$(wkm_named 'dispatch-browser-pr / ')")"
check "each shard leg and the lost merge job take the replacement's success" \
  "$(is "$(for leg in 1 2 3 4 5 6; do wk_line "dispatch-browser-pr / shard ($leg)"; done | sort -u)|$(wk_line 'dispatch-browser-pr / merge')" \
    "replaced	success	$wk_r1|replaced	success	$wk_r1")"
check "still one dispatch" "$(is "$(wk_posts)" 1)"

wk_case "work: WK12b a matrix job listed once under its bare id ends the wait" fu
# Stated mutation: the first reads come before GitHub lists dispatch-browser-pr / alone, so no name
# of the run before lists any of its four legs yet. Replacement 1 lists it as F-u does: once,
# under its bare id, skipped.
wkm_fu_dispatched 'map(select(.name != "dispatch-browser-pr / alone"))'
wk_run $wk_r1 dispatch-browser-pr 1 completed success "$wkm_fu_ran"' | add("dispatch-browser-pr / alone"; "skipped")'
wk_tick
wk_verdict success
check "the replacement completed while the run before lists no leg of alone: replacing" \
  "$(is "$(wk_states)|$(wk_line 'dispatch-browser-pr / shard (1)')|$(wk_posts)" "replacing|replacing	$wk_r1|1")"
# The next read lists alone as F-u lists it, its own id: once, under its bare id, skipped, no leg.
wk_before "$wkm_merge_lost"
wk_tick
wk_verdict success
check "that one bare entry stands for its four legs: every line is replaced" \
  "$(is "$(wk_states)|$(wk_lines replaced)" "replaced|$(wkm_named 'dispatch-browser-pr / ')")"
check "alone takes the replacement's skip, and no leg of it gets a line" \
  "$(is "$(wk_line 'dispatch-browser-pr / alone')|$(contains "$wk_out" '^dispatch-browser-pr / alone (')" "replaced	skipped	$wk_r1|false")"
check "still one dispatch" "$(is "$(wk_posts)" 1)"

wk_case "work: WK12b a missing leg keeps the wait" fu
# Stated mutation: F-u with dispatch-browser-pr / shard (4) taken out, which GitHub lists later.
wkm_fu_dispatched 'map(select(.name != "dispatch-browser-pr / shard (4)"))'
wk_run $wk_r1 dispatch-browser-pr 1 completed success "$wkm_fu_ran"' | add("dispatch-browser-pr / shard (4)"; "success")'
for read in 1 2; do
  wk_tick
  wk_verdict success
  check "read $read after the replacement completed, shard (4) not listed in the run before: replacing, and one dispatch" \
    "$(is "$(wk_states)|$(wk_line 'dispatch-browser-pr / shard (1)')|$(wk_posts)" "replacing|replacing	$wk_r1|1")"
done
# GitHub lists shard (4), F-u's record of it still running (a stated mutation), then as F-u
# recorded it, ended.
wk_before "$wkm_merge_lost"' | job("dispatch-browser-pr / shard (4)"; "in_progress")'
wk_tick
wk_verdict success
check "listed and still running: replacing, and one dispatch" \
  "$(is "$(wk_states)|$(wk_line 'dispatch-browser-pr / shard (4)')|$(wk_posts)" "replacing|replacing	$wk_r1|1")"
wk_before "$wkm_merge_lost"
wk_tick
wk_verdict success
check "listed and ended: every line is replaced, shard (4) by the replacement's success" \
  "$(is "$(wk_states)|$(wk_lines replaced)|$(wk_line 'dispatch-browser-pr / shard (4)')" \
    "replaced|$(wkm_named 'dispatch-browser-pr / ')|replaced	success	$wk_r1")"
check "still one dispatch" "$(is "$(wk_posts)" 1)"

wk_case "work: WK12b an original leaf listed late that fails after the replacement passed fails the group"
# The run before: test / test passed, and worker-image / build was cancelled from outside before it
# started (F-i's worker-image as that leaf, F-o's record shape, F-a's annotations: stated
# mutations); it lists no worker-image / attest yet, since GitHub lists that leaf once build ended.
wkm_worker='small | job("test / test"; "success")
  | map(if .name == "worker-image" then .name = "worker-image / build" | never_ran else . end)'
wk_before "$wkm_worker"
wk_annotate 144773563109 $wk_fa
wk_before_artifact worker_image=true
wk_answer 1 200 $wk_r1
wk_verdict
wk_verdict success
check "the work worker-image is dispatched once" "$(is "$(wk_posts) $(contains "$(wk_post 1)" '-f inputs\[job\]=worker-image ')" '1 true')"
wk_run $wk_r1 worker-image 1 completed success 'job("worker-image / build"; "success") | add("worker-image / attest"; "success")'
for read in 1 2; do
  wk_tick
  wk_verdict success
  check "read $read: the replacement passed, the run before lists no attest yet: replacing, no line replaced" \
    "$(is "$(wk_states)|$(wk_line 'worker-image / build')|$(wk_lines replaced)|$(wk_posts)" "replacing|replacing	$wk_r1||1")"
done
# GitHub lists worker-image / attest, a job of its own id that failed on its own: F-h's failed test
# record as that leaf (a stated mutation).
wk_before "$wkm_worker"' + [$fh]' --argjson fh "$(wk_record 143634541770 '.name = "worker-image / attest"')"
wk_serve 143634541770
wk_tick
wk_verdict success
cause="the group fails already: worker-image / attest failed"
check "its failure fails the group: build is no-replacement naming it, attest keeps its own conclusion, no line is replaced" \
  "$(is "$(wk_line 'worker-image / build')|$(wk_line 'worker-image / attest')|$(wk_lines replaced)" "no-replacement	$cause||")"
check "and no further dispatch" "$(is "$(wk_posts)" 1)"
wk_tick
wk_verdict success
check "a later read stays there with no further dispatch" "$(is "$(wk_states)|$(wk_line 'worker-image / build')|$(wk_posts)" "no-replacement|no-replacement	$cause|1")"

wk_case "work: WK13 a skipped lost leg beside a passing sibling"
# Stated mutations: daemon-go / daemon-go (leg 3) was cancelled from outside before it started, as
# F-o's record shows such a job, with F-a's annotations; test / test passed.
wk_before 'small | job("test / test"; "success") | set("daemon-go / daemon-go (leg 3)"; never_ran)'
wk_annotate 144773560333 $wk_fa
wk_before_artifact daemon_go_tests=true
wk_answer 1 200 $wk_r1
wk_verdict
wk_verdict success
wk_run $wk_r1 daemon-go 1 completed success 'jobs("^daemon-go / "; "success") | job("daemon-go / daemon-go (leg 3)"; "skipped")'
cause="replacement run $wk_r1 did not run daemon-go / daemon-go (leg 3)"
for read in 1 2; do
  wk_tick
  wk_verdict success
  check "read $read: the lost leg skipped beside its passing siblings: no-replacement naming it, for every job of the work; none replaced; one dispatch" \
    "$(is "$(wk_lines no-replacement)|$(wk_line 'daemon-go / daemon-go (leg 3)')|$(wk_line 'daemon-go / daemon-go (leg 1)')|$(wk_lines replaced)|$(wk_posts)" \
      "$(wkm_named 'daemon-go / ')|no-replacement	$cause|no-replacement	$cause||1")"
done

# wkm_leg_spent: the run before's daemon-go / daemon-go (leg 1) cancelled from outside before it
# started, as F-o's record shows such a job, with F-a's annotations, and its leg 2 passed as F-i
# recorded it (test / test passed: stated mutations); the work daemon-go dispatched; replacement 1
# completed with its leg 1 passed and its leg 2 a lost runner (F-c's record as that leg of
# replacement 1, a stated mutation); and the first read after it, which dispatches attempt 2.
wkm_leg_spent() {
  wk_before 'small | job("test / test"; "success") | set("daemon-go / daemon-go (leg 1)"; never_ran)'
  wk_annotate 144773560343 $wk_fa
  wk_before_artifact daemon_go_tests=true
  wk_answer 1 200 $wk_r1
  wk_answer 2 200 $wk_r2
  wk_verdict
  wk_verdict success
  wk_run $wk_r1 daemon-go 1 completed failure 'jobs("^daemon-go / "; "success")
    | set("daemon-go / daemon-go (leg 2)"; '"$wkm_fc"' + {run_id, name})'
  wk_serve 140956701409
  wk_tick
  wk_verdict success
}

wk_case "work: WK14 a leg that replacement 1 lost must run in replacement 2"
wkm_leg_spent
check "replacement 1 lost leg 2: attempt 2 of daemon-go on that read" \
  "$(is "$(wk_posts) $(contains "$(wk_post 2)" '-f inputs\[job\]=daemon-go -f inputs\[attempt\]=2') $(wk_line 'daemon-go / daemon-go (leg 2)')" "2 true replacing	$wk_r2")"
wk_run $wk_r2 daemon-go 2 completed success 'jobs("^daemon-go / "; "success") | job("daemon-go / daemon-go (leg 2)"; "skipped")'
cause="replacement run $wk_r2 did not run daemon-go / daemon-go (leg 2)"
for read in 1 2; do
  wk_tick
  wk_verdict success
  check "read $read: replacement 2 ran leg 1 and skipped leg 2, which replacement 1 lost: no-replacement naming leg 2, for every job of the work; none replaced" \
    "$(is "$(wk_lines no-replacement)|$(wk_line 'daemon-go / daemon-go (leg 1)')|$(wk_line 'daemon-go / daemon-go (leg 2)')|$(wk_lines replaced)|$(wk_posts)" \
      "$(wkm_named 'daemon-go / ')|no-replacement	$cause|no-replacement	$cause||2")"
done

wk_case "work: WK14 a replacement 2 that runs both lost legs is replaced"
wkm_leg_spent
wk_run $wk_r2 daemon-go 2 completed success 'jobs("^daemon-go / "; "success")'
wk_tick
wk_verdict success
check "both lost legs take replacement 2's success, and so does every other job of the work" \
  "$(is "$(wk_states)|$(wk_lines replaced)|$(wk_line 'daemon-go / daemon-go (leg 1)')|$(wk_line 'daemon-go / daemon-go (leg 2)')" \
    "replaced|$(wkm_named 'daemon-go / ')|replaced	success	$wk_r2|replaced	success	$wk_r2")"
check "every line names replacement 2, and two dispatches" "$(is "$(awk -F '\t' '{ print $4 }' <<<"$wk_out" | sort -u) $(wk_posts)" "$wk_r2 2")"
check "both replacements were read at GitHub's attempt 1 alone" "$(is "$(wk_never_latest $wk_r1) $(wk_never_latest $wk_r2)" 'true true')"

# The builds of the work changes (wk_changes_lost: changes lost its runner). Replacement 1's
# changes passed and selected browser-image, so its browser-image / build runs, while its
# test / test loses its runner (F-c's record as that job of replacement 1, a stated mutation).
wkm_r1_running="$wk_always"' | map(select(.name != "browser-image")) | add("browser-image / build"; "in_progress")
  | set("test / test"; '"$wkm_fc"' + {run_id, name})'
# Replacement 2: its changes passed, its ALWAYS_RUN jobs and test / test run, and its
# browser-image / build waits queued behind replacement 1's in the job-level group
# browser-image-<head>, where GitHub keeps one running and one pending job.
wkm_r2_queued='jobs("^(lint / .*|priority-conflicts|test / test)$"; "in_progress")
  | map(select(.name != "browser-image")) | add("browser-image / build"; "queued")'
# Replacement 2 once its ALWAYS_RUN jobs and test / test have passed, its build still to come.
wkm_r2_ran='jobs("^(lint / .*|priority-conflicts|test / test)$"; "success") | map(select(.name != "browser-image"))'

# wkm_changes_builds: the work changes dispatched; replacement 1 running with its build running and
# its test / test lost; the first read after it, which dispatches attempt 2; and replacement 2
# running with its build queued.
wkm_changes_builds() {
  wk_changes_dispatched
  wk_answer 2 200 $wk_r2
  wk_run $wk_r1 changes 1 in_progress '' "$wkm_r1_running"
  wk_serve 140956701409
  wk_tick
  wk_verdict success
  wk_run $wk_r2 changes 2 in_progress '' "$wkm_r2_queued"
}

wk_case "work: WK14 two replacements of the work changes keep both builds"
wkm_changes_builds
check "replacement 1 lost test / test while its build runs: attempt 2 of the work changes" \
  "$(is "$(wk_posts) $(contains "$(wk_post 2)" '-f inputs\[job\]=changes -f inputs\[attempt\]=2')" '2 true')"
wk_tick
wk_verdict success
check "read 1: replacement 1's build running, replacement 2's queued behind it: no line is no-replacement, each owed job replacing replacement 2, two dispatches" \
  "$(is "$(wk_states)|$(wk_lines replacing)|$(wk_line browser-image)|$(wk_posts)" "replacing|$(wk_owed_all)|replacing	$wk_r2|2")"
# Replacement 2's other jobs pass while its build still waits queued: every job it lists but that
# one has ended.
wk_run $wk_r2 changes 2 in_progress '' "$wkm_r2_ran"' | add("browser-image / build"; "queued")'
wk_tick
wk_verdict success
check "read 2: replacement 2's build is its one job left, queued behind replacement 1's running build: no line is no-replacement, each owed job replacing replacement 2, two dispatches" \
  "$(is "$(wk_states)|$(wk_lines replacing)|$(wk_line browser-image)|$(wk_posts)" "replacing|$(wk_owed_all)|replacing	$wk_r2|2")"
# Replacement 1's build passes, its attest after it, and replacement 1 completes; replacement 2's
# build runs.
wk_run $wk_r1 changes 1 completed failure "$wk_always"' | map(select(.name != "browser-image"))
  | add("browser-image / build"; "success") | set("test / test"; '"$wkm_fc"' + {run_id, name}) | add("browser-image / attest"; "success")'
wk_run $wk_r2 changes 2 in_progress '' "$wkm_r2_ran"' | add("browser-image / build"; "in_progress")'
wk_tick
wk_verdict success
check "replacement 1's build passed, replacement 2's runs: still no no-replacement, replacing replacement 2, two dispatches" \
  "$(is "$(wk_states)|$(wk_line browser-image)|$(wk_posts)" "replacing|replacing	$wk_r2|2")"

wk_case "work: a displaced build of replacement 2 is the third cancel"
wkm_changes_builds
wk_tick
wk_verdict success
check "both builds alive: replacing replacement 2, two dispatches" "$(is "$(wk_states)|$(wk_posts)" "replacing|2")"
# A person's dispatch of ci.yaml on the group's branch at its head queues a third build of the
# group, and GitHub cancels the pending one, replacement 2's, before it started: F-o's record shape
# with F-p's annotation, F-f's annotation with its group made browser-image-<head>, as the WK19
# case makes it (stated mutations).
wk_run $wk_r2 changes 2 in_progress '' "$wkm_r2_queued"' | set("browser-image / build"; never_ran)'
jq -c --arg sha "$wk_head_sha" 'map(.message = "Canceling since a higher priority waiting request for browser-image-\($sha) exists")' \
  "$wk_fixtures/annotations-145783942678.json" > "$wk_root/gh/annotations/$(wk_id $wk_r2 'browser-image / build').json"
cause="the third cancel from outside of changes in this group"
for read in 1 2; do
  wk_tick
  wk_verdict success
  check "read $read: no-replacement, the third cancel of changes, for every ended job of the work, and no new dispatch" \
    "$(is "$(wk_lines no-replacement)|$(wk_line browser-image)|$(wk_line changes)|$(wk_posts)" "$(wk_owed_all)|no-replacement	$cause|no-replacement	$cause|2")"
done

# The work browser-image. The run before: browser-image / build cancelled from outside before it
# started (F-i's browser-image as that leaf, F-o's record shape, F-a's annotations) and its
# browser-image / attest listed skipped one second after, as GitHub lists the leaf of a need that
# did not succeed (a job of an id of its own); test / test passed (stated mutations).
wkm_image='small | job("test / test"; "success")
  | map(if .name == "browser-image" then .name = "browser-image / build" | never_ran else . end)
  | . + [map(select(.name == "browser-image / build"))[0] | .name = "browser-image / attest" | .id = 144773561761
         | .created_at = "2026-12-04T02:38:08Z" | .started_at = .created_at | .completed_at = .created_at]'

# wkm_latest <run id>: GitHub answers the run's latest attempt (actions/runs/<id> and its
# jobs?filter=latest) as its attempt 1, since nobody has re-run it.
wkm_latest() {
  cp "$wk_root/gh/attempt1/$1.json" "$wk_root/gh/run/$1.json"
  cp "$wk_root/gh/attempt1-jobs/$1.json" "$wk_root/gh/latest-jobs/$1.json"
}

# wkm_image_spent: that run before, its work dispatched; replacement 1 completed at GitHub's attempt
# 1 with its build passed and its attest, created once its build ended, a lost runner (F-c's record
# as that leaf of replacement 1, a stated mutation); and the first read after it, which dispatches
# attempt 2.
wkm_image_spent() {
  wk_before "$wkm_image"
  wk_annotate 144773561760 $wk_fa
  wk_before_artifact browser_image=true
  wk_answer 1 200 $wk_r1
  wk_answer 2 200 $wk_r2
  wk_verdict
  wk_verdict success
  wk_run $wk_r1 browser-image 1 completed failure 'job("browser-image / build"; "success")
    | set("browser-image / attest"; '"$wkm_fc"' + {run_id, name})'
  wkm_latest $wk_r1
  wk_serve 140956701409
  wk_tick
  wk_verdict success
}
# Replacement 2's jobs: its changes passed, its build in the state given, its attest listed once
# the build ended.
wkm_image_r2() { printf '%s' 'map(select(.name != "browser-image / attest")) | job("browser-image / build"; "'"$1"'")'; }

wk_case "work: WK14 a browser-image work whose replacement 1 lost its attest takes replacement 2's build"
wkm_image_spent
check "replacement 1's build passed and its attest was lost: attempt 2 of browser-image" \
  "$(is "$(wk_posts) $(contains "$(wk_post 2)" '-f inputs\[job\]=browser-image -f inputs\[attempt\]=2') $(wk_line 'browser-image / build')" "2 true replacing	$wk_r2")"
wk_run $wk_r2 browser-image 2 in_progress '' "$(wkm_image_r2 in_progress)"
wkm_latest $wk_r2
wk_tick
wk_verdict success
check "replacement 2's build runs after replacement 1's passed: no no-replacement, replacing replacement 2, two dispatches" \
  "$(is "$(wk_states)|$(wk_lines replacing)|$(wk_posts)" "replacing|$(wkm_named 'browser-image / ')|2")"
wk_run $wk_r2 browser-image 2 completed success 'jobs("^browser-image / "; "success")'
wkm_latest $wk_r2
wk_tick
wk_verdict success
check "replacement 2 completed: the build and the attest replacement 1 lost take its success" \
  "$(is "$(wk_line 'browser-image / build')|$(wk_line 'browser-image / attest')|$(wk_posts)" "replaced	success	$wk_r2|replaced	success	$wk_r2|2")"
check "each replacement was read at GitHub's attempt 1 alone, and no call cancelled anything" \
  "$(is "$(wk_never_latest $wk_r1) $(wk_never_latest $wk_r2) $(contains "$(<"$wk_root/gh/calls")" 'cancel')" 'true true false')"

wk_case "work: WK14 two replacements of the work browser-image keep both builds"
# Replacement 1 is spent and has completed at GitHub's attempt 1 with its build passed and its attest
# lost, and replacement 2 starts. Then a person re-runs every job of replacement 1: its latest
# attempt, 2, runs its build again (stated mutations of its run object and jobs: a person its
# triggering_actor, new job ids), and replacement 2's build waits queued behind that re-run build in
# the job-level group browser-image-<head>. The person's re-run is what makes the queued build: for
# this work the two replacements' own first attempts never have live builds at once, since attest
# is listed only once build has ended, and the case claims no such overlap. The verdict judges each
# replacement by its attempt 1 alone, never reads the re-run, and cancels nothing.
wkm_image_spent
jq -c '.run_attempt = 2 | .status = "in_progress" | .conclusion = null | .triggering_actor.login = "a-person"' \
  "$wk_root/gh/attempt1/$wk_r1.json" > "$wk_root/gh/run/$wk_r1.json"
jq -c 'map(select(.name != "browser-image / attest") | .id += 100000
  | if .name == "browser-image / build" then .status = "in_progress" | .conclusion = null | .completed_at = null else . end)' \
  "$wk_root/gh/attempt1-jobs/$wk_r1.json" > "$wk_root/gh/latest-jobs/$wk_r1.json"
wk_run $wk_r2 browser-image 2 in_progress '' "$(wkm_image_r2 queued)"
wkm_latest $wk_r2
for read in 1 2; do
  wk_tick
  wk_verdict success
  check "read $read: replacement 1's re-run build running, replacement 2's queued behind it: no line is no-replacement, replacing replacement 2, two dispatches, each replacement read at its attempt 1 alone" \
    "$(is "$(wk_states)|$(wk_lines replacing)|$(wk_line 'browser-image / build')|$(wk_posts)|$(wk_never_latest $wk_r1) $(wk_never_latest $wk_r2)" \
      "replacing|$(wkm_named 'browser-image / ')|replacing	$wk_r2|2|true true")"
done
# The re-run build passes; replacement 2's build runs, then replacement 2 completes.
jq -c '.status = "completed" | .conclusion = "success"' "$wk_root/gh/run/$wk_r1.json" > "$wk_root/gh/run.next"
mv "$wk_root/gh/run.next" "$wk_root/gh/run/$wk_r1.json"
jq -c 'map(.status = "completed" | .conclusion = (.conclusion // "success") | .completed_at = (.completed_at // "2026-12-04T03:05:00Z"))' \
  "$wk_root/gh/latest-jobs/$wk_r1.json" > "$wk_root/gh/latest.next"
mv "$wk_root/gh/latest.next" "$wk_root/gh/latest-jobs/$wk_r1.json"
wk_run $wk_r2 browser-image 2 in_progress '' "$(wkm_image_r2 in_progress)"
wkm_latest $wk_r2
wk_tick
wk_verdict success
check "replacement 2's build runs: replacing replacement 2, two dispatches" "$(is "$(wk_states)|$(wk_posts)" "replacing|2")"
wk_run $wk_r2 browser-image 2 completed success 'jobs("^browser-image / "; "success")'
wkm_latest $wk_r2
wk_tick
wk_verdict success
check "replacement 2 completed: its attempt 1 gives the lines, the attest that replacement 1's attempt 1 lost among them" \
  "$(is "$(wk_line 'browser-image / build')|$(wk_line 'browser-image / attest')|$(wk_posts)" "replaced	success	$wk_r2|replaced	success	$wk_r2|2")"
check "neither replacement was read at its latest attempt, replacement 1's re-run among them, and no call cancelled anything" \
  "$(is "$(wk_never_latest $wk_r1) $(wk_never_latest $wk_r2) $(contains "$(<"$wk_root/gh/calls")" 'cancel')" 'true true false')"
