#!/usr/bin/env bash
# The `work:` cases of a producer and its consumers (WK12, WK12b, WK17, WK20 and WK22 of
# .github/ci-notes/ci-job-ci-ok.md#the-work-and-its-states): a consumer is owed by its producer's
# work, whatever it ended in the run before; a lost producer and its lost consumers make one
# work; a consumer's work dispatched before its producer is found lost is folded into the
# producer's: it makes no further attempt, and a failure of its own replacement still fails the
# group.
#
# Sourced, never run, by ci-ok-replace-work.test.sh after its common setup
# (ci-ok-replace-work-test-lib.sh), whose fixtures, stand-in GitHub and helpers every case here
# drives; it sets no trap and no shell option. Each case runs the real script's `verdict` as
# separate processes on reads 60 stand-in seconds apart, after the two calls of its first minute
# around the upload. Every class is the script's own, read from the records, annotations and logs
# GitHub recorded: the producers are F-a (job 144773559520, cancelled from outside, CL7) and F-c
# (job 140956701409, a runner the service stopped hearing from, form 3 of CL8), and the consumer
# that ends on its wait is F-s (job 145045733165), with the class harness's stated mutations of
# its marker. The run before is F-i, which lists ci-images, tool-fallback and tool-fallback-arm
# under their own ids, skipped; each case names how it makes them the one job of each caller, as
# a run that ran them lists them (jobs-46040426159-p1.json of testdata/go-cpu names them so).

# The ids of F-i's ci-images, tool-fallback and tool-fallback-arm, which the cases' jobs keep.
wkc_ci_images=144773560649
wkc_fallback=144773564822
wkc_fallback_arm=144773564189
# F-s, a real step that wrote an `::error::` line and exited 1 (its log's line 291 the error, 292
# the exit-code line, 293 the next step's start, 12 ms later).
wkc_fs=145045733165
# The wait step a waiting job begins with, and the marker it writes when the producer it waits
# for was cancelled from outside (.github/ci-notes/ci-job-ci-ok.md#the-classification-rule).
wkc_wait_step='Wait for the output of the job this one waits for'
wkc_marker='cancelled from outside, upstream: ci-images / ci-images'
# The jobs of the work ci-images in these cases: the producer and both fallbacks, sorted.
wkc_three=$(printf '%s\n' 'ci-images / ci-images' 'tool-fallback / tool-fallback' 'tool-fallback-arm / tool-fallback-arm' | sort)
# The jq programs that make tool-fallback-arm, and both fallbacks, of the run before the one job of
# each caller, passed (F-i's skipped jobs renamed so and ended success, a stated mutation).
wkc_arm_passed='set("tool-fallback-arm"; .name = "tool-fallback-arm / tool-fallback-arm" | to("success"))'
wkc_passed='set("tool-fallback"; .name = "tool-fallback / tool-fallback" | to("success")) | '"$wkc_arm_passed"
# The jq program of a replacement of the work ci-images whose three jobs end with that conclusion.
wkc_ran() { printf 'jobs("^(ci-images|tool-fallback|tool-fallback-arm) / "; "%s")' "$1"; }

# wkc_tree <map> [<ci.yaml job id>...]: the case reads a tree of its own whose
# .github/wait-in-place-producers.yaml is the map (each waiting ci.yaml job id mapped to the
# producer job ids it waits for), and whose called file of each job named begins with a wait step
# whose `run:` names ci-images (stated mutations).
wkc_tree() {
  local map=$1 id
  shift
  wk_tree
  printf '%s\n' "$map" > "$wk_root/tree/.github/wait-in-place-producers.yaml"
  for id in "$@"; do
    WAIT_STEP=$wkc_wait_step ID=$id yq -i '.jobs[strenv(ID)].steps = [{"name": strenv(WAIT_STEP), "run": ".github/scripts/wait-in-place.sh ci-images"}] + .jobs[strenv(ID)].steps' \
      "$wk_root/tree/.github/workflows/ci-job-$id.yaml"
  done
}

# wkc_unneed <ci.yaml job id>...: in the case's tree, those jobs of ci.yaml no longer need
# ci-images: the wait in place holds them, and no needs: edge (a stated mutation; the checkout's
# ci.yaml already has none since INFRA-7838, so this holds a case to that even if one comes back).
wkc_unneed() {
  local id
  for id in "$@"; do
    ID=$id yq -i '.jobs[strenv(ID)].needs |= map(select(. != "ci-images"))' "$wk_workflow"
  done
}

# wkc_need <ci.yaml job id>...: in the case's tree, those jobs of ci.yaml need ci-images, the
# needs: edge INFRA-7838 took out of the checkout's ci.yaml for both fallbacks (a stated mutation),
# so a case can owe a consumer by that edge alone.
wkc_need() {
  local id
  for id in "$@"; do
    ID=$id yq -i '.jobs[strenv(ID)].needs |= (([.] | flatten) + ["ci-images"] | unique)' "$wk_workflow"
  done
}

# wkc_producer <captured job id>: that captured record as ci-images / ci-images of the run before,
# under F-i's id of ci-images (a stated mutation).
wkc_producer() { wk_record "$1" ".name = \"ci-images / ci-images\" | .id = $wkc_ci_images"; }

# wkc_consumer <ci.yaml job id> <job id>: F-s's record as the one job of that caller, under that
# id, its failed step 3 named as the wait step (stated mutations).
wkc_consumer() {
  wk_record $wkc_fs ".name = \"$1 / $1\" | .id = $2 | .steps |= map(if .number == 3 then .name = \"$wkc_wait_step\" else . end)"
}

# wkc_serve_marker <job id>: GitHub answers F-s's log and annotations for that job, with the stated
# mutations of a consumer that ended on its wait: its annotations are its exit-code line and the
# marker naming ci-images / ci-images, and its log's line 291, the failed step's error, is that
# marker, at its own time.
wkc_serve_marker() {
  wk_serve $wkc_fs "$1"
  wk_annotations "$1" 'Process completed with exit code 1.' "$wkc_marker"
  awk -v marker="##[error]$wkc_marker" 'NR == 291 { print substr($0, 1, 29) marker; next } { print }' "$wk_root/gh/logs/$1" \
    > "$wk_root/gh/logs/$1.next"
  mv "$wk_root/gh/logs/$1.next" "$wk_root/gh/logs/$1"
}

wk_case 'work: both fallbacks naming their lost ci-images make one ci-images work'
# Two CL9 consumers of one producer make one work and one dispatch (WK17). Stated mutations: the
# tree's two fallbacks begin with a wait step naming ci-images, and its map lists ci-images for
# both; in the run before, F-a's record is ci-images / ci-images, cancelled from outside, F-s's
# record is each fallback's job, ended on its wait with the marker naming ci-images / ci-images,
# and test / test passed, so no other work is made.
wkc_tree $'tool-fallback: [ci-images]\ntool-fallback-arm: [ci-images]' tool-fallback tool-fallback-arm
wk_before 'small | job("test / test"; "success") | set("ci-images"; $producer) | set("tool-fallback"; $fallback)
  | set("tool-fallback-arm"; $arm)' --argjson producer "$(wkc_producer $wk_fa)" \
  --argjson fallback "$(wkc_consumer tool-fallback $wkc_fallback)" --argjson arm "$(wkc_consumer tool-fallback-arm $wkc_fallback_arm)"
wk_serve $wk_fa $wkc_ci_images
wkc_serve_marker $wkc_fallback
wkc_serve_marker $wkc_fallback_arm
wk_before_artifact ci_images=true tool_fallback=true
wk_answer 1 200 $wk_r1
wk_verdict
check "the read exits 0" "$(wk_ok)"
check "the producer is cancelled from outside: CL7" "$(wk_is_class 'ci-images / ci-images' CL7)"
check "both fallbacks ended on the marker of their lost producer: CL9" \
  "$(is "$(wk_is_class 'tool-fallback / tool-fallback' CL9) $(wk_is_class 'tool-fallback-arm / tool-fallback-arm' CL9)" 'true true')"
check "one work: upload for the producer and both consumers, and no dispatch" \
  "$(is "$(wk_lines upload)|$(wk_states)|$(wk_posts)" "$wkc_three|upload|0")"
wk_verdict success
check "after the upload: one dispatch, of the work ci-images, attempt 1" \
  "$(is "$(wk_posts) $(contains "$(wk_post 1)" '-f inputs\[job\]=ci-images -f inputs\[attempt\]=1')" '1 true')"
check "the producer and both consumers replacing it" \
  "$(is "$(wk_lines replacing)|$(wk_line 'tool-fallback / tool-fallback')|$(wk_line 'tool-fallback-arm / tool-fallback-arm')" \
    "$wkc_three|replacing	$wk_r1|replacing	$wk_r1")"
wk_run $wk_r1 ci-images 1 in_progress '' "$(wkc_ran in_progress)"
wk_tick
wk_verdict success
check "a minute on, while it runs: replacing, and no second dispatch" "$(is "$(wk_states) $(wk_posts)" 'replacing 1')"
wk_run $wk_r1 ci-images 1 completed success "$(wkc_ran success)"
wk_tick
wk_verdict success
check "once it completed: the three replaced success from it, and still one dispatch" \
  "$(is "$(wk_lines replaced)|$(wk_line 'ci-images / ci-images')|$(wk_line 'tool-fallback-arm / tool-fallback-arm')|$(wk_states)|$(wk_posts)" \
    "$wkc_three|replaced	success	$wk_r1|replaced	success	$wk_r1|replaced|1")"
check "the replacement was read at GitHub's attempt 1 alone" "$(wk_never_latest $wk_r1)"

wk_case 'work: WK12 a consumer that passed before and fails in the replacement fails the group'
# Stated mutations: ci-images lost its runner after its fill step had served both fallbacks:
# F-c's record, which lists no step as form 3 can, as ci-images / ci-images; both fallbacks passed
# (wkc_passed); test / test passed. The tree is the declared one, whose producers map (the
# checkout's) has both fallbacks wait for ci-images.
wk_before 'small | job("test / test"; "success") | set("ci-images"; $producer) | '"$wkc_passed" \
  --argjson producer "$(wkc_producer $wk_fc)"
wk_serve $wk_fc $wkc_ci_images
wk_before_artifact ci_images=true tool_fallback=true
wk_answer 1 200 $wk_r1
wk_verdict
check "the producer lost its runner: CL8" "$(wk_is_class 'ci-images / ci-images' CL8)"
check "the consumers that passed are owed: upload for them beside the producer, and no dispatch" \
  "$(is "$(wk_lines upload)|$(wk_posts)" "$wkc_three|0")"
wk_verdict success
check "one dispatch, of the work ci-images" "$(is "$(wk_posts) $(contains "$(wk_post 1)" '-f inputs\[job\]=ci-images ')" '1 true')"
check "the consumer that passed is replacing, not its own success" \
  "$(is "$(wk_lines replacing)|$(wk_line 'tool-fallback / tool-fallback')" "$wkc_three|replacing	$wk_r1")"
# The replacement passes ci-images and tool-fallback-arm and fails tool-fallback.
wk_run $wk_r1 ci-images 1 completed failure "$(wkc_ran success)"' | job("tool-fallback / tool-fallback"; "failure")'
wk_tick
wk_verdict success
cause="the group fails already: tool-fallback / tool-fallback of replacement run $wk_r1 ended failure"
check "the consumer's failure in the replacement fails the group: every line no-replacement" \
  "$(is "$(wk_lines no-replacement)|$(wk_states)|$(wk_line 'tool-fallback / tool-fallback')|$(wk_line 'ci-images / ci-images')" \
    "$wkc_three|no-replacement|no-replacement	$cause|no-replacement	$cause")"
wk_tick
wk_verdict success
check "a later read stays there, and still one dispatch" "$(is "$(wk_states) $(wk_posts)" 'no-replacement 1')"

wk_case 'work: a consumer that wait-in-place-producers.yaml names is owed'
# Stated mutations: the tree's map lists ci-images for tool-fallback alone, and its ci.yaml has
# tool-fallback need changes alone, so no needs: edge leads from it to ci-images; tool-fallback-arm
# needs ci-images in ci.yaml (wkc_need) and the map does not name it, so each fallback is owed by
# one path only. In the run before, F-a's record is ci-images / ci-images, cancelled from outside,
# both fallbacks passed (wkc_passed), and test / test passed.
wkc_tree 'tool-fallback: [ci-images]'
wkc_unneed tool-fallback
wkc_need tool-fallback-arm
wk_before 'small | job("test / test"; "success") | set("ci-images"; $producer) | '"$wkc_passed" \
  --argjson producer "$(wkc_producer $wk_fa)"
wk_serve $wk_fa $wkc_ci_images
wk_before_artifact ci_images=true tool_fallback=true
wk_answer 1 200 $wk_r1
wk_verdict
check "tool-fallback / tool-fallback, which only the map names, is owed: upload beside the producer" \
  "$(is "$(wk_lines upload)|$(wk_line 'tool-fallback / tool-fallback')|$(wk_posts)" "$wkc_three|upload	$wk_root/state/merge-group-work|0")"
wk_verdict success
check "one dispatch, of the work ci-images, and the consumer replacing it" \
  "$(is "$(wk_posts) $(contains "$(wk_post 1)" '-f inputs\[job\]=ci-images ') $(wk_line 'tool-fallback / tool-fallback')" "1 true replacing	$wk_r1")"
wk_run $wk_r1 ci-images 1 completed success "$(wkc_ran success)"
wk_tick
wk_verdict success
check "its line comes from the replacement" \
  "$(is "$(wk_line 'tool-fallback / tool-fallback')|$(wk_lines replaced)|$(wk_posts)" "replaced	success	$wk_r1|$wkc_three|1")"

wk_case 'work: a producer and its consumer both lost make one work'
# Stated mutations: F-a's record is ci-images / ci-images, cancelled from outside; tool-fallback /
# tool-fallback still runs at the first reads (F-i's job renamed so) and then loses its runner,
# F-c's record under the same id; tool-fallback-arm passed; test / test passed. The tree is the
# declared one, whose producers map has both fallbacks wait for ci-images.
wk_before 'small | job("test / test"; "success") | set("ci-images"; $producer) | '"$wkc_passed"' | set("tool-fallback / tool-fallback"; $lost)' \
  --argjson producer "$(wkc_producer $wk_fa)" --argjson lost "$(wk_record $wk_fc ".name = \"tool-fallback / tool-fallback\" | .id = $wkc_fallback")"
cp "$wk_jobs" "$wk_root/consumer-later.json"
wk_before 'small | job("test / test"; "success") | set("ci-images"; $producer) | '"$wkc_passed"' | job("tool-fallback / tool-fallback"; "in_progress")' \
  --argjson producer "$(wkc_producer $wk_fa)"
wk_serve $wk_fa $wkc_ci_images
wk_serve $wk_fc $wkc_fallback
wk_before_artifact ci_images=true tool_fallback=true
wk_answer 1 200 $wk_r1
wk_verdict
check "ci-images lost first: one work, upload for it and its consumers, and no dispatch" \
  "$(is "$(wk_lines upload)|$(wk_posts)" "$wkc_three|0")"
wk_verdict success
check "one dispatch, of the work ci-images" "$(is "$(wk_posts) $(contains "$(wk_post 1)" '-f inputs\[job\]=ci-images ')" '1 true')"
wk_run $wk_r1 ci-images 1 in_progress '' "$(wkc_ran in_progress)"
cp "$wk_root/consumer-later.json" "$wk_jobs"
wk_tick
wk_verdict success
check "then tool-fallback / tool-fallback lost its runner: CL8" "$(wk_is_class 'tool-fallback / tool-fallback' CL8)"
check "it is a lost job of ci-images' work: replacing its run, and no second dispatch" \
  "$(is "$(wk_lines replacing)|$(wk_line 'tool-fallback / tool-fallback')|$(wk_posts)" "$wkc_three|replacing	$wk_r1|1")"
wk_run $wk_r1 ci-images 1 completed success "$(wkc_ran success)"
wk_tick
wk_verdict success
check "the one replacement gives both lost jobs their lines, and still one dispatch" \
  "$(is "$(wk_line 'ci-images / ci-images')|$(wk_line 'tool-fallback / tool-fallback')|$(wk_lines replaced)|$(wk_posts)" \
    "replaced	success	$wk_r1|replaced	success	$wk_r1|$wkc_three|1")"

# wkc_consumer_dispatched <answer>...: the cases whose consumer's work is dispatched before its
# producer is found lost, as a wait in place lets happen (the consumer ends before its producer).
# Stated mutations: the tree is the wait in place's, its map listing ci-images for both fallbacks
# and its ci.yaml with no needs: edge from either to ci-images; in the run before, ci-images /
# ci-images still runs (F-i's job renamed so), tool-fallback / tool-fallback lost its runner (F-c's
# record under F-i's id), tool-fallback-arm passed and test / test passed. Its later jobs list,
# which wkc_producer_found reads, has ci-images / ci-images cancelled from outside (F-a's record).
# Two reads at the first minute, the record asked for and then the work tool-fallback dispatched,
# answered as given; replacement 1 then runs, and a 204's run is listed only where a case lists it.
wkc_consumer_dispatched() {
  wkc_tree $'tool-fallback: [ci-images]\ntool-fallback-arm: [ci-images]'
  wkc_unneed tool-fallback tool-fallback-arm
  local lost
  lost=$(wk_record $wk_fc ".name = \"tool-fallback / tool-fallback\" | .id = $wkc_fallback")
  wk_before 'small | job("test / test"; "success") | set("ci-images"; $producer) | set("tool-fallback"; $lost) | '"$wkc_arm_passed" \
    --argjson producer "$(wkc_producer $wk_fa)" --argjson lost "$lost"
  cp "$wk_jobs" "$wk_root/consumer-later.json"
  wk_before 'small | job("test / test"; "success") | set("ci-images"; .name = "ci-images / ci-images" | to("in_progress"))
    | set("tool-fallback"; $lost) | '"$wkc_arm_passed" --argjson lost "$lost"
  wk_serve $wk_fc $wkc_fallback
  wk_serve $wk_fa $wkc_ci_images
  wk_before_artifact ci_images=true tool_fallback=true
  wk_answer 1 "$@"
  wk_verdict
  wk_verdict success
  wk_run $wk_r1 tool-fallback 1 in_progress '' 'job("tool-fallback / tool-fallback"; "in_progress")'
}

# wkc_producer_found: a minute on, the later jobs list: ci-images / ci-images cancelled from
# outside, read with the dispatch of its work answered 200 with replacement 2, which then runs.
wkc_producer_found() {
  cp "$wk_root/consumer-later.json" "$wk_jobs"
  wk_answer 2 200 $wk_r2
  wk_tick
  wk_verdict success
  wk_run $wk_r2 ci-images 1 in_progress '' "$(wkc_ran in_progress)"
}

wk_case "work: a consumer dispatched before its producer is found lost folds into the producer's work"
wkc_consumer_dispatched 200 $wk_r1
check "the consumer lost first is a work of its own: one dispatch, of the work tool-fallback" \
  "$(is "$(wk_posts) $(contains "$(wk_post 1)" '-f inputs\[job\]=tool-fallback -f inputs\[attempt\]=1')" '1 true')"
check "its one job replacing that run, and the producer, still running, has no line" \
  "$(is "$(wk_lines replacing)|$(wk_line 'tool-fallback / tool-fallback')|$(wk_line 'ci-images / ci-images')" \
    "tool-fallback / tool-fallback|replacing	$wk_r1|")"
wk_tick
wk_verdict success
check "a minute on, while it runs: replacing, and no second dispatch" "$(is "$(wk_states) $(wk_posts)" 'replacing 1')"
wkc_producer_found
check "the producer is found cancelled from outside: CL7" "$(wk_is_class 'ci-images / ci-images' CL7)"
check "one more dispatch, for the work ci-images, its own attempt 1" \
  "$(is "$(wk_posts) $(contains "$(wk_post 2)" '-f inputs\[job\]=ci-images -f inputs\[attempt\]=1')" '2 true')"
check "every line of tool-fallback comes from it: the three replacing replacement 2" \
  "$(is "$(wk_lines replacing)|$(wk_line 'tool-fallback / tool-fallback')|$(wk_line 'ci-images / ci-images')" \
    "$wkc_three|replacing	$wk_r2|replacing	$wk_r2")"
wk_run $wk_r1 tool-fallback 1 completed success 'job("tool-fallback / tool-fallback"; "success")'
wk_tick
wk_verdict success
check "the success of its own replacement is not used: replacing replacement 2, and no further dispatch" \
  "$(is "$(wk_line 'tool-fallback / tool-fallback')|$(wk_states)|$(wk_posts)" "replacing	$wk_r2|replacing|2")"
wk_run $wk_r2 ci-images 1 completed success "$(wkc_ran success)"
wk_tick
wk_verdict success
check "once the producer's replacement completed: the three replaced from it, and still two dispatches" \
  "$(is "$(wk_lines replaced)|$(wk_line 'tool-fallback / tool-fallback')|$(wk_states)|$(wk_posts)" \
    "$wkc_three|replaced	success	$wk_r2|replaced|2")"

wk_case 'work: a folded consumer whose own replacement failed still fails the group'
wkc_consumer_dispatched 200 $wk_r1
wkc_producer_found
check "folded: two dispatches, the three replacing replacement 2" \
  "$(is "$(wk_posts)|$(wk_lines replacing)|$(wk_line 'tool-fallback / tool-fallback')" "2|$wkc_three|replacing	$wk_r2")"
# Replacement 1, the folded consumer's, completes with its tool-fallback / tool-fallback failed,
# while replacement 2 runs.
wk_run $wk_r1 tool-fallback 1 completed failure 'job("tool-fallback / tool-fallback"; "failure")'
wk_tick
wk_verdict success
cause="the group fails already: tool-fallback / tool-fallback of replacement run $wk_r1 ended failure"
check "its failure fails the group: every line no-replacement, naming it" \
  "$(is "$(wk_lines no-replacement)|$(wk_states)|$(wk_line 'tool-fallback / tool-fallback')|$(wk_line 'tool-fallback-arm / tool-fallback-arm')" \
    "$wkc_three|no-replacement|no-replacement	$cause|no-replacement	$cause")"
check "and no further dispatch" "$(is "$(wk_posts)" 2)"
wk_run $wk_r2 ci-images 1 completed success "$(wkc_ran success)"
wk_tick
wk_verdict success
check "the producer's passing replacement after it changes nothing" "$(is "$(wk_states)|$(wk_lines replaced)|$(wk_posts)" 'no-replacement||2')"

wk_case 'work: a folded consumer whose own replacement loses a job makes no attempt 2 of its work'
# The folded consumer's work makes no further attempt: a loss in its own replacement, which would
# send attempt 2 of a work of its own (WK14), sends none.
wkc_consumer_dispatched 200 $wk_r1
wkc_producer_found
check "folded: two dispatches, the three replacing replacement 2" \
  "$(is "$(wk_posts)|$(wk_lines replacing)|$(wk_line 'tool-fallback / tool-fallback')" "2|$wkc_three|replacing	$wk_r2")"
# Replacement 1, the folded consumer's, runs on with its tool-fallback / tool-fallback cancelled
# from outside before a runner took it (stated mutations: F-o's shape of such a job, never_ran,
# with F-a's annotations), while replacement 2 runs.
wk_run $wk_r1 tool-fallback 1 in_progress '' 'set("tool-fallback / tool-fallback"; never_ran)'
wk_annotate "$(wk_id $wk_r1 'tool-fallback / tool-fallback')" $wk_fa
wk_tick
wk_verdict success
check "the read after the loss makes no attempt 2 of the work tool-fallback: still two dispatches" \
  "$(is "$(wk_posts) $(contains "$(wk_post 1)$(wk_post 2)" 'inputs\[attempt\]=2')" '2 false')"
check "the consumer's lines still come from the producer's work: replacing replacement 2, none failed" \
  "$(is "$(wk_states)|$(wk_line 'tool-fallback / tool-fallback')|$(wk_lines replacing)" "replacing|replacing	$wk_r2|$wkc_three")"
# Replacement 1 completes with that job cancelled, as GitHub concludes such a run (`failure`, as
# wk_run's other spent runs give it); replacement 2 still runs.
wk_run $wk_r1 tool-fallback 1 completed failure 'set("tool-fallback / tool-fallback"; never_ran)'
wk_tick
wk_verdict success
check "once the folded run completed, the group neither fails nor passes before the producer's replacement does" \
  "$(is "$(wk_states)|$(wk_lines replaced)|$(wk_line 'tool-fallback / tool-fallback')|$(wk_posts)" "replacing||replacing	$wk_r2|2")"
wk_run $wk_r2 ci-images 1 completed success "$(wkc_ran success)"
wk_tick
wk_verdict success
check "the producer's replacement completed: the three replaced from it, and still two dispatches" \
  "$(is "$(wk_lines replaced)|$(wk_line 'tool-fallback / tool-fallback')|$(wk_states)|$(wk_posts)" \
    "$wkc_three|replaced	success	$wk_r2|replaced|2")"

wk_case "work: a folded consumer's replacement that fails after the producer's passes still fails the group"
wkc_consumer_dispatched 200 $wk_r1
wkc_producer_found
check "folded: two dispatches, the three replacing replacement 2" \
  "$(is "$(wk_posts)|$(wk_lines replacing)" "2|$wkc_three")"
# The producer's replacement passes first, while the folded consumer's still runs; no other job
# of the run before runs.
wk_run $wk_r2 ci-images 1 completed success "$(wkc_ran success)"
wk_tick
wk_verdict success
check "the producer's replacement passed while the folded one runs: no line replaced" \
  "$(is "$(wk_states)|$(wk_lines replaced)|$(wk_line 'tool-fallback / tool-fallback')|$(wk_posts)" "replacing||replacing	$wk_r2|2")"
wk_run $wk_r1 tool-fallback 1 completed failure 'job("tool-fallback / tool-fallback"; "failure")'
wk_tick
wk_verdict success
cause="the group fails already: tool-fallback / tool-fallback of replacement run $wk_r1 ended failure"
check "then the folded replacement fails: every line no-replacement, naming it" \
  "$(is "$(wk_lines no-replacement)|$(wk_states)|$(wk_line 'ci-images / ci-images')" "$wkc_three|no-replacement|no-replacement	$cause")"
check "and still two dispatches" "$(is "$(wk_posts)" 2)"

wk_case "work: WK12b a folded dispatch listed late that fails after the producer's replacement passed fails the group"
# The consumer's dispatch is answered 204: GitHub accepted it, and the run list shows its run late.
wkc_consumer_dispatched 204
check "the consumer's work is dispatched with no run id: replacing pending" \
  "$(is "$(wk_posts)|$(wk_line 'tool-fallback / tool-fallback')" "1|replacing	pending")"
wkc_producer_found
check "folded: one more dispatch, of ci-images, and the three replacing replacement 2" \
  "$(is "$(wk_posts)|$(contains "$(wk_post 2)" '-f inputs\[job\]=ci-images ')|$(wk_lines replacing)|$(wk_line 'tool-fallback / tool-fallback')" \
    "2|true|$wkc_three|replacing	$wk_r2")"
wk_run $wk_r2 ci-images 1 completed success "$(wkc_ran success)"
wk_tick
wk_verdict success
check "the producer's replacement passed while the folded dispatch shows no run: no line replaced" \
  "$(is "$(wk_states)|$(wk_lines replaced)|$(wk_posts)" 'replacing||2')"
# Two reads later the run list shows the consumer's run, still running; then its job fails.
wk_list $wk_r1
wk_tick
wk_verdict success
check "two reads later its run is listed, still running: no line replaced, no further dispatch" \
  "$(is "$(wk_states)|$(wk_lines replaced)|$(wk_line 'tool-fallback / tool-fallback')|$(wk_posts)" "replacing||replacing	$wk_r2|2")"
wk_run $wk_r1 tool-fallback 1 completed failure 'job("tool-fallback / tool-fallback"; "failure")'
wk_tick
wk_verdict success
cause="the group fails already: tool-fallback / tool-fallback of replacement run $wk_r1 ended failure"
check "its job failed: the group fails, every line no-replacement, naming it" \
  "$(is "$(wk_lines no-replacement)|$(wk_states)|$(wk_line 'tool-fallback / tool-fallback')" "$wkc_three|no-replacement|no-replacement	$cause")"
check "two dispatches, none after" "$(is "$(wk_posts)" 2)"

wk_case 'work: WK20'
# A job lost after the dispatch of the work changes is a lost job of changes too: changes lost its
# runner (wk_changes_lost); test / test, which runs because changes did not succeed, still runs at
# the first reads, and loses its runner after the dispatch: F-c's record as test / test under F-i's
# id of that job, a stated mutation.
wk_changes_lost 'set("test / test"; $fc)' --argjson fc "$(wk_record $wk_fc ".name = \"test / test\" | .id = $wk_fa")"
cp "$wk_jobs" "$wk_root/consumer-later.json"
wk_changes_lost 'job("test / test"; "in_progress")'
wk_serve $wk_fc $wk_fa
wk_answer 1 200 $wk_r1
wk_verdict
check "changes lost its runner: one work, changes, upload for every judged job, and no dispatch" \
  "$(is "$(wk_is_class changes CL8)|$(wk_lines upload)|$(wk_posts)" "true|$(wk_owed_all)|0")"
wk_verdict success
check "one dispatch, of the work changes, and test / test replacing it" \
  "$(is "$(wk_posts) $(contains "$(wk_post 1)" '-f inputs\[job\]=changes ') $(wk_line 'test / test')" "1 true replacing	$wk_r1")"
wk_run $wk_r1 changes 1 in_progress '' 'job("test / test"; "in_progress")'
cp "$wk_root/consumer-later.json" "$wk_jobs"
wk_tick
wk_verdict success
check "test / test lost its runner after the dispatch: CL8" "$(wk_is_class 'test / test' CL8)"
check "it is a lost job of changes: every judged job replacing that run, and no second dispatch" \
  "$(is "$(wk_lines replacing)|$(wk_line 'test / test')|$(wk_posts)" "$(wk_owed_all)|replacing	$wk_r1|1")"
wk_run $wk_r1 changes 1 completed success "$wk_always"' | job("test / test"; "success")'
wk_run_artifact $wk_r1 900101 test=true
wk_tick
wk_verdict success
check "the line of test / test comes from that replacement, and still one dispatch" \
  "$(is "$(wk_line 'test / test')|$(wk_lines replaced)|$(wk_states)|$(wk_posts)" "replaced	success	$wk_r1|$(wk_owed_all)|replaced|1")"
