#!/usr/bin/env bash
# Sourced by large-pr-lanes.test.sh for the cases at each read's refusal boundary, a permanent
# refusal and five transient ones, and for the mixed-attempt sequences of jobs reads. The harness
# calls the two functions below one after the other, where these cases fall among its own, so the
# order holds.
# The harness owns work, the stand-in gh, sleep, timeout and date and what they record,
# test-lib.sh's counters, and reset, reads, reads_of, head_runs, head_run_pages, run_lead,
# run_hold, output, reads_made and sleeps_made, which set a case up, run the script and read what
# it did, and self, lead_done and follower, the rows of this run's jobs the cases build on. These
# cases read the harness's status and out, and each begins with the harness's reset.
#
# Not executable: the harness sources it after its own set -euo pipefail and test-lib.sh.
# shellcheck disable=SC2154 # work, status, out and the job rows belong to the harness

# refusal_boundary_cases: a permanent refusal of each read the hold and lead make ends the mode
# with status 1 at an exact count of reads, with no diagnostic re-list, sleep or budget probe after
# it; five transient 502 refusals of each read the hold makes leave its outer observation, which
# reaches the success queued after them.
refusal_boundary_cases() {
  # Refusal slots have valid completed success after them. Every negative ends at a count,
  # never at the enclosing timeout. The 502 rows retain the helper ladder and outer observation.
  for boundary in own-jobs caller-refresh earlier-list earlier-job followed-jobs lead-list lead-job; do
    case $boundary in
      own-jobs) case_name="permanent own-jobs refusal ends hold before a second read" ;;
      caller-refresh) case_name="permanent caller refresh refusal ends hold_caller" ;;
      earlier-list) case_name="permanent earlier-run list refusal ends hold_follow" ;;
      earlier-job) case_name="permanent earlier-job refusal ends hold_follow selection" ;;
      followed-jobs) case_name="permanent followed-jobs refusal ends hold_follow polling" ;;
      lead-*) case_name="permanent lead read fails without launching suites ($boundary)" ;;
    esac
    echo "case: $case_name"
    reset
    head_runs 40
    reads "$self;approval / ci-ok|completed|success|1"
    reads_of 40 "ci-ok|completed|success|1" "ci-ok|completed|success|1" "ci-ok|completed|success|1"
    expected_own=1 expected_earlier=0 expected_lists=0 expected_sleeps=0
    case $boundary in
      own-jobs) touch "$work/reads-41/permanent.1" ;;
      caller-refresh)
        reads "$self;approval / changes|in_progress|-|1" \
          "$self;approval / ci-ok|completed|success|1" "$self;approval / ci-ok|completed|success|1"
        touch "$work/reads-41/permanent.2"
        expected_own=2 expected_sleeps=1 ;;
      earlier-list | earlier-job | followed-jobs)
        reads "$follower"
        expected_lists=1
        case $boundary in
          earlier-list) touch "$work/runs-permanent" ;;
          earlier-job) touch "$work/reads-40/permanent.1"; expected_earlier=1 ;;
          followed-jobs)
            reads_of 40 "ci-ok|in_progress|-|1" "ci-ok|completed|success|1" "ci-ok|completed|success|1"
            touch "$work/reads-40/permanent.2"; expected_earlier=2 ;;
        esac ;;
      lead-list) touch "$work/runs-permanent"; expected_own=0 expected_lists=1 ;;
      lead-job) touch "$work/reads-40/permanent.1"; expected_own=0 expected_lists=1 expected_earlier=1 ;;
    esac
    case $boundary in lead-*) run_lead ;; *) run_hold ;; esac
    check "terminal CLI failure with status 1" "$(is "$status" 1)"
    check "own-jobs exact count" "$(is "$(cat "$work/read-count-41" 2>/dev/null || echo 0)" "$expected_own")"
    check "earlier/followed jobs exact count" "$(is "$(cat "$work/read-count-40" 2>/dev/null || echo 0)" "$expected_earlier")"
    check "no diagnostic re-list" "$(is "$(cat "$work/runs-count" 2>/dev/null || echo 0)" "$expected_lists")"
    check "no post-refusal sleep" "$(is "$(sleeps_made)" "$expected_sleeps")"
    check "no budget probe" "$(is "$(grep -c 'api rate_limit' "$work/calls" || true)" 0)"
    check "non-reading remedy still names this run" "$(contains "$out" 'gh run rerun 41 --failed')"
    case $boundary in lead-*) check "writes neither decision" "$(is "$(output)" '')" ;; esac
  done

  for boundary in own-jobs caller-refresh earlier-list earlier-job followed-jobs; do
    echo "case: $boundary retains the outer observation after five transient 502 refusals"
    reset
    head_runs 40
    reads "$self;approval / ci-ok|completed|success|1"
    reads_of 40 "ci-ok|completed|success|1"
    expected_own=6 expected_earlier=0 expected_lists=0
    case $boundary in
      own-jobs) slots='1 2 3 4 5'; target=41 ;;
      caller-refresh)
        reads "$self;approval / changes|in_progress|-|1" "$self;approval / ci-ok|completed|success|1"
        slots='2 3 4 5 6'; target=41; expected_own=7 ;;
      earlier-list)
        reads "$follower"; echo 5 > "$work/runs-fail"
        slots='' target=40 expected_own=1 expected_earlier=2 expected_lists=6 ;;
      earlier-job)
        reads "$follower"; slots='1 2 3 4 5' target=40
        expected_own=1 expected_earlier=7 expected_lists=2 ;;
      followed-jobs)
        reads "$follower"
        reads_of 40 "ci-ok|in_progress|-|1" "ci-ok|completed|success|1"
        slots='2 3 4 5 6' target=40 expected_own=1 expected_earlier=7 expected_lists=1 ;;
    esac
    for slot in $slots; do touch "$work/reads-$target/fail.$slot"; done
    run_hold
    check "reaches the queued success answer only after transient exhaustion" "$(is "$status" 0)"
    check "own-jobs count" "$(is "$(cat "$work/read-count-41")" "$expected_own")"
    check "earlier/followed count" "$(is "$(cat "$work/read-count-40" 2>/dev/null || echo 0)" "$expected_earlier")"
    check "selection-list count" "$(is "$(cat "$work/runs-count" 2>/dev/null || echo 0)" "$expected_lists")"
  done
}

# mixed_attempt_cases: jobs reads that mix attempts. A failed or cancelled lead is the cause,
# whatever history the hold recovers and whether the caller is listed; a newer attempt's lead,
# caller or follow decision overrides an older attempt's; a hold-only rerun keeps the decision an
# earlier attempt proved; and a missing or older lead certifies no older work.
mixed_attempt_cases() {
  # Synthetic mixed-attempt event sequences. Each argument to reads is one successful jobs read.
  echo "case: failed lead does not follow recovered empty history"
  reset
  head_run_pages short
  run_lead
  check "lead refuses without a decision" "$(is "$status|$(output)" '3|')"
  head_runs 41 40=.github/workflows/ci.yaml
  reads "$self;lead|completed|failure|1;approval|completed|skipped|1"
  run_hold
  check "fails for the lead" "$(is "$status" 1)"
  check "names the failed lead and its URL" "$(contains "$out" '::error::.*lead.*failure.*https://github.com/o/r/actions/runs/41/job/1')"
  check "does not invent a chosen-run failure" "$(is "$(contains "$out" 'the one it followed failed or was cancelled')" false)"
  check "follows no run" "$(is "$(contains "$out" '^following run ')" false)"
  check "decides on the first jobs read" "$(is "$(reads_made)" 1)"

  echo "case: failed lead does not adopt recovered successful history"
  for refusal in incomplete sort; do
    reset
    head_run_pages short
    if [ "$refusal" = sort ]; then
      head_runs 40
      printf '#!/usr/bin/env bash\nexit 42\n' > "$work/bin/sort"
      chmod +x "$work/bin/sort"
    fi
    run_lead
    if [ "$refusal" = sort ]; then
      rm "$work/bin/sort"
      check "sort refusal writes no decision" "$(is "$status|$(output)" '2|')"
    else
      check "incomplete refusal writes no decision" "$(is "$status|$(output)" '3|')"
    fi
    head_runs 40
    reads_of 40 "ci-ok|completed|success|1"
    reads "$self;lead|completed|failure|1;approval|completed|skipped|1"
    run_hold
    check "$refusal cannot adopt the recovered success" "$(is "$status" 1)"
    check "$refusal names the failed lead" "$(contains "$out" '::error::.*lead.*failure')"
    check "$refusal follows no run" "$(is "$(contains "$out" '^following run ')" false)"
    check "$refusal never concludes as run 40" "$(is "$(contains "$out" 'the ci-ok of run 40 concluded success')" false)"
    check "$refusal stops on the first jobs read" "$(is "$(reads_made)" 1)"
  done

  echo "case: failed or cancelled lead is the cause before caller visibility"
  for conclusion in failure cancelled; do
    for caller in absent skipped; do
      reset
      row=''
      [ "$caller" = absent ] || row=';approval|completed|skipped|1'
      reads "$self;lead|completed|$conclusion|1$row"
      START=0 run_hold
      check "$conclusion with caller $caller fails" "$(is "$status" 1)"
      check "$conclusion with caller $caller names lead's conclusion" "$(contains "$out" "::error::.*lead.*$conclusion")"
      check "$conclusion with caller $caller names lead's URL" "$(contains "$out" 'https://github.com/o/r/actions/runs/41/job/1')"
      check "$conclusion with caller $caller stops on the first jobs read" "$(is "$(reads_made)" 1)"
      check "$conclusion with caller $caller follows nothing" "$(is "$(contains "$out" '^following run ')" false)"
      check "$conclusion with caller $caller is not a chosen-run failure" "$(is "$(contains "$out" 'the one it followed failed or was cancelled')" false)"
    done
  done

  echo "case: new lead waits past an old skipped caller"
  for decision in caller follow; do
    reset
    head_runs 40
    reads_of 40 "ci-ok|completed|success|1"
    pending='ci-ok|in_progress|-|2;lead|in_progress|-|2;approval|completed|skipped|1'
    decided='ci-ok|in_progress|-|2;lead|completed|success|2;approval|completed|skipped|1'
    if [ "$decision" = caller ]; then
      reads "$pending" "$decided" \
        "$decided;approval / changes|in_progress|-|2" \
        "$decided;approval / changes|completed|failure|2;approval / ci-ok|completed|failure|2"
      run_hold 2
      check "current called work fails instead of old skip following" "$(is "$status" 1)"
      check "waits for all current called-work reads" "$(is "$(reads_made)" 4)"
      check "names the current verdict" "$(contains "$out" '::error::approval / ci-ok concluded failure')"
      check "called branch follows nothing" "$(is "$(contains "$out" '^following run ')" false)"
    else
      reads "$pending" "$decided" "ci-ok|in_progress|-|2;lead|completed|success|2;approval|completed|skipped|2"
      run_hold 2
      check "a current skip legitimately follows" "$(is "$status" 0)"
      check "waits for the current skip" "$(is "$(reads_made)" 3)"
      check "follows run 40" "$(contains "$out" '^following run 40, the approval-time run at abc$')"
    fi
  done

  echo "case: new lead failure overrides old caller success"
  reset
  old_success='approval / changes|completed|success|1;approval / ci-ok|completed|success|1'
  reads "ci-ok|in_progress|-|2;lead|in_progress|-|2;$old_success" \
    "ci-ok|in_progress|-|2;lead|completed|failure|2;$old_success;approval|completed|skipped|2"
  run_hold 2
  check "fails rather than borrow old success" "$(is "$status" 1)"
  check "waits for the new lead" "$(is "$(reads_made)" 2)"
  check "names the failed new lead" "$(contains "$out" '::error::.*lead.*failure')"
  check "follows nothing" "$(is "$(contains "$out" '^following run ')" false)"

  echo "case: new caller failure overrides old caller success"
  reset
  reads "ci-ok|in_progress|-|2;lead|in_progress|-|2;$old_success" \
    "ci-ok|in_progress|-|2;lead|completed|success|2;$old_success" \
    "ci-ok|in_progress|-|2;lead|completed|success|2;approval / changes|in_progress|-|2;approval / ci-ok|completed|success|1" \
    "ci-ok|in_progress|-|2;lead|completed|success|2;$old_success" \
    "ci-ok|in_progress|-|2;lead|completed|success|2;approval / changes|completed|failure|2;approval / ci-ok|completed|failure|2"
  run_hold 2
  check "fails rather than borrow an older verdict on a later read" "$(is "$status" 1)"
  check "keeps the lead-attempt floor through every caller read" "$(is "$(reads_made)" 5)"
  check "names the new caller's failure" "$(contains "$out" '::error::approval / ci-ok concluded failure')"
  check "uses the current verdict's URL" "$(contains "$out" 'https://github.com/o/r/actions/runs/41/job/5')"

  echo "case: new follow decision ignores old called work"
  reset
  head_runs 40
  reads_of 40 "ci-ok|completed|success|1"
  reads "ci-ok|in_progress|-|2;lead|completed|success|2;approval|completed|skipped|2;approval / changes|completed|failure|1;approval / ci-ok|completed|failure|1"
  run_hold 2
  check "new follow succeeds instead of borrowing old failure" "$(is "$status" 0)"
  check "follows the chosen run" "$(contains "$out" '^following run 40, the approval-time run at abc$')"
  check "concludes as run 40" "$(contains "$out" '^the ci-ok of run 40 concluded success:')"
  check "reads this decision once" "$(is "$(reads_made)" 1)"
  check "reads the chosen run for selection and verdict" "$(is "$(reads_made 40)" 2)"

  echo "case: hold-only rerun retains proven caller and follower decisions"
  for decision in caller follow; do
    reset
    if [ "$decision" = caller ]; then
      reads "ci-ok|in_progress|-|2;$lead_done;$old_success"
      run_hold 2
      check "hold-only caller borrows the proven success" "$(is "$status" 0)"
      check "caller names its old verdict" "$(contains "$out" '^approval / ci-ok concluded success:')"
      check "caller follows nothing" "$(is "$(contains "$out" '^following run ')" false)"
    else
      head_runs 40
      reads_of 40 "ci-ok|completed|success|1"
      reads "ci-ok|in_progress|-|2;$lead_done;approval|completed|skipped|1"
      run_hold 2
      check "hold-only follower keeps its proven decision" "$(is "$status" 0)"
      check "follower names run 40" "$(contains "$out" '^following run 40, the approval-time run at abc$')"
    fi
    check "hold-only $decision decides on one jobs read" "$(is "$(reads_made)" 1)"
  done

  echo "case: missing lead does not certify older work"
  for caller in older-work skipped current-work; do
    reset
    head_runs 40
    reads_of 40 "ci-ok|completed|success|1"
    case $caller in
      older-work) reads "ci-ok|in_progress|-|2;$old_success" ;;
      skipped) reads "ci-ok|in_progress|-|2;approval|completed|skipped|2" ;;
      current-work)
        reads "ci-ok|in_progress|-|2;approval / changes|in_progress|-|2;approval / ci-ok|completed|success|1" \
          "ci-ok|in_progress|-|2;approval / changes|completed|success|2;approval / ci-ok|completed|success|2"
        ;;
    esac
    START=0 run_hold 2
    if [ "$caller" = current-work ]; then
      check "current work proves the run decision" "$(is "$status" 0)"
      check "current work waits for its own verdict" "$(is "$(reads_made)" 2)"
      check "current work names its verdict" "$(contains "$out" '^approval / ci-ok concluded success: https://github.com/o/r/actions/runs/41/job/2$')"
    else
      check "$caller fails at the existing start bound" "$(is "$status" 1)"
      check "$caller names the missing lead decision" "$(contains "$out" '::error::lead is not listed')"
      check "$caller cannot follow without a decision" "$(is "$(contains "$out" '^following run ')" false)"
      check "$caller reaches the bound in one read" "$(is "$(reads_made)" 1)"
    fi
  done

  echo "case: older failed lead waits for current metadata without following"
  for next in caller follow deadline; do
    reset
    head_runs 40
    reads_of 40 "ci-ok|completed|success|1"
    stale="ci-ok|in_progress|-|2;lead|completed|failure|1;approval|completed|skipped|1;$old_success"
    case $next in
      caller)
        reads "$stale" "ci-ok|in_progress|-|2;lead|in_progress|-|2;$old_success" \
          "ci-ok|in_progress|-|2;lead|completed|success|2;approval / ci-ok|completed|failure|2"
        run_hold 2
        check "waits for current caller metadata" "$(is "$(reads_made)" 3)"
        check "concludes the current caller's failure" "$(is "$status" 1)"
        check "names the current caller" "$(contains "$out" '::error::approval / ci-ok concluded failure')"
        ;;
      follow)
        reads "$stale" "ci-ok|in_progress|-|2;lead|completed|success|2;approval|completed|skipped|2"
        run_hold 2
        check "waits for the current follow decision" "$(is "$(reads_made)" 2)"
        check "current follow succeeds" "$(is "$status" 0)"
        check "only the new decision follows run 40" "$(contains "$out" '^following run 40, the approval-time run at abc$')"
        ;;
      deadline)
        reads "$stale"
        START=0 run_hold 2
        check "fails at the existing metadata bound" "$(is "$status" 1)"
        check "names the older failed lead's attempt, failure and URL" \
          "$(contains "$out" '::error::lead from attempt 1 concluded failure: https://github.com/o/r/actions/runs/41/job/1,')"
        check "follows no stale decision" "$(is "$(contains "$out" '^following run ')" false)"
        check "does not borrow old success" "$(is "$(contains "$out" '^approval / ci-ok concluded success:')" false)"
        check "reaches the bound in one read" "$(is "$(reads_made)" 1)"
        ;;
    esac
  done
}
