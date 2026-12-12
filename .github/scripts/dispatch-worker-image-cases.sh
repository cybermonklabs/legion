#!/usr/bin/env bash
# Sourced by dispatch-worker-image.test.sh for cases 15 to 19 of its list: a build job GitHub
# cancels, after which the script reads the list of SHA's runs again and waits on another run of
# SHA, ends the wait at a success the list names, or fails by name. The one function below is one
# run of these cases, called where that run falls among the harness's, so the order holds.
# The harness owns work, its stand-in gh and sleep, drive and the answers it stages (RUNS_LIST,
# JOBS, OTHER_JOBS), count, calls_of, error_names, error_count, test-lib.sh's check, is, contains
# and counters, and repo, run_id and head_sha. These cases read the harness's status and out and
# the calls the drive records under work.
#
# Not executable: the harness sources it after its own set -euo pipefail and test-lib.sh.
# shellcheck disable=SC2154 # work, repo, run_id, head_sha, status and out belong to the harness

# cancelled_build_cases: GitHub cancels the build job of the run the script waits on. The script
# reads the list again, at most MOVE_READS times, and waits on the oldest run of SHA there it has
# not waited on, at most MOVES_MAX times, or ends the wait at a successful run the list names.
cancelled_build_cases() {
  # GitHub keeps one running and one pending build of a commit, and cancels the pending one 2-3 s
  # after a newer run of the commit is created, when that run queues its build. The script then reads
  # the list again and waits on the oldest run there it has not waited on yet; the lists read again
  # name newer runs of SHA in progress.
  newer_run_id=48520315144
  echo "case: the build job of the run it waits on is cancelled while a newer run of SHA runs, whose build job then succeeds"
  RUNS_LIST="runs-list-none.json runs-list-newer-in-progress.hand-made.json" \
    JOBS="jobs-build-queued.hand-made.json jobs-build-cancelled.hand-made.json jobs-47589722506.json" \
    OTHER_JOBS="jobs-build-in-progress.hand-made.json jobs-build-success-attest-queued.hand-made.json" \
    drive fixture-branch "$head_sha" accepted run-queued.json
  check "exits 0, on the success of the newer run's build job" "$(is "$status" 0)"
  check "prints no ::error:: line" "$(is "$(contains "$out" '^::error::')" false)"
  check "names both runs: the one whose build job was cancelled, and the one it waits on instead" \
    "$(contains "$out" "^the build job of worker-image.yaml run $run_id .*cancelled.* worker-image.yaml run $newer_run_id")"
  check "  with the newer run's html_url" "$(contains "$out" "https://github.com/$repo/actions/runs/$newer_run_id")"
  check "says the newer run's build job built the image" "$(contains "$out" "^worker-image.yaml run $newer_run_id's build job built")"
  check "dispatches once, and reads the list three times: at first, while its build job was queued, and after the cancellation" \
    "$(is "$(count dispatch-calls)|$(count list-calls)" '1|3')"
  check "reads the cancelled run's jobs no more after the cancellation" "$(is "$(count jobs-calls)" 2)"
  check "reads the newer run once, and its jobs until its build job succeeded" \
    "$(is "$(calls_of "$newer_run_id" run)|$(calls_of "$newer_run_id" jobs)" '1|2')"
  check "makes no other call" "$(is "$(cat "$work/unexpected")" "")"

  # runs-list-in-progress.json names only the dispatched run, still in progress: a script that did not
  # leave out the runs it waited on would wait on it again, and read its jobs' later success.
  # MOVE_READS is 7: the list is read at first, and 7 times after the cancellation with 6 pauses
  # between them.
  echo "case: the build job of the run it waits on is cancelled, and none of the MOVE_READS reads of the list after it names another run of SHA"
  RUNS_LIST="runs-list-none.json runs-list-in-progress.json" \
    JOBS="jobs-build-cancelled.hand-made.json jobs-47589722506.json" \
    drive fixture-branch "$head_sha" accepted run-queued.json
  check "exits 1" "$(is "$status" 1)"
  check "prints one ::error:: line" "$(is "$(error_count)" 1)"
  check "  the build job's, naming the run and its conclusion, cancelled" \
    "$(error_names "build job of worker-image.yaml run $run_id of $head_sha" "completed with conclusion cancelled, not success")"
  check "reads the list at first and seven times after the cancellation, and waits on no run after it" \
    "$(is "$(count list-calls)|$(count jobs-calls)|$(count run-calls)" '8|1|1')"
  check "  with six pauses of WAIT_SECONDS between those seven reads, and one dispatch" \
    "$(is "$(tr '\n' ' ' < "$work/sleeps")|$(count dispatch-calls)" '0 0 0 0 0 0 |1')"
  check "  printing the runs each of the seven reads listed" \
    "$(is "$(grep -c "^worker-image.yaml's dispatched runs of $head_sha (read [1-7] of 7 after the cancellation), newest first: $run_id (in_progress, null)\$" <<<"$out" || true)" 7)"
  check "makes no other call" "$(is "$(cat "$work/unexpected")" "")"

  # MOVES_MAX is 3: the dispatched run and the three newer runs the list read again names are each
  # cancelled, and the script waits on each of the newer ones in turn, the oldest first.
  echo "case: the build jobs of the run it waits on and of the MOVES_MAX runs it then waits on are each cancelled"
  RUNS_LIST="runs-list-none.json runs-list-three-newer-in-progress.hand-made.json" \
    JOBS="jobs-build-cancelled.hand-made.json" OTHER_JOBS="jobs-build-cancelled.hand-made.json" \
    drive fixture-branch "$head_sha" accepted run-queued.json
  check "exits 1" "$(is "$status" 1)"
  check "prints one ::error:: line" "$(is "$(error_count)" 1)"
  check "  naming each run it waited on, in turn, the oldest listed first" \
    "$(contains "$out" "^::error::.* runs $run_id, 48520149222, 48520251307, 48520315144 of $head_sha")"
  check "names each of the MOVES_MAX moves" \
    "$(is "$(grep -c "^the build job of worker-image.yaml run .*cancelled.* waiting instead on" <<<"$out" || true)" 3)"
  check "reads the list at first and after each of the first three cancellations, not after the fourth" \
    "$(is "$(count list-calls)" 4)"
  check "reads each newer run once, and its jobs once" \
    "$(is "$(calls_of 48520315144 run)$(calls_of 48520315144 jobs)$(calls_of 48520251307 run)$(calls_of 48520251307 jobs)$(calls_of 48520149222 run)$(calls_of 48520149222 jobs)" 111111)"
  check "dispatches once, and makes no other call" "$(is "$(count dispatch-calls)|$(cat "$work/unexpected")" '1|')"

  # The list read again names no run to wait on at the first six reads after the cancellation (none,
  # or only the run it waited on), and a newer run of SHA in progress at the seventh, the last read
  # MOVE_READS allows.
  echo "case: the build job of the run it waits on is cancelled, and a newer run of SHA is listed only at the last read MOVE_READS allows"
  RUNS_LIST="runs-list-none.json runs-list-none.json runs-list-in-progress.json runs-list-none.json runs-list-in-progress.json runs-list-none.json runs-list-in-progress.json runs-list-newer-in-progress.hand-made.json" \
    JOBS="jobs-build-cancelled.hand-made.json jobs-47589722506.json" OTHER_JOBS="jobs-47589722506.json" \
    drive fixture-branch "$head_sha" accepted run-queued.json
  check "exits 0, on the success of the newer run's build job" "$(is "$status" 0)"
  check "prints no ::error:: line" "$(is "$(contains "$out" '^::error::')" false)"
  check "names both runs: the one whose build job was cancelled, and the one it waits on instead" \
    "$(contains "$out" "^the build job of worker-image.yaml run $run_id .*cancelled.* worker-image.yaml run $newer_run_id")"
  check "reads the list at first and seven times after the cancellation" "$(is "$(count list-calls)" 8)"
  check "  with six pauses of WAIT_SECONDS between those seven reads, and no other pause" \
    "$(is "$(tr '\n' ' ' < "$work/sleeps")" '0 0 0 0 0 0 ')"
  check "  printing each read's runs: none at the first" \
    "$(contains "$out" "^worker-image.yaml's dispatched runs of $head_sha (read 1 of 7 after the cancellation), newest first: none\$")"
  check "  only the run it waited on at the second" \
    "$(contains "$out" "^worker-image.yaml's dispatched runs of $head_sha (read 2 of 7 after the cancellation), newest first: $run_id (in_progress, null)\$")"
  check "  and the newer run and that one at the seventh" \
    "$(contains "$out" "^worker-image.yaml's dispatched runs of $head_sha (read 7 of 7 after the cancellation), newest first: $newer_run_id (in_progress, null), $run_id (in_progress, null)\$")"
  check "reads the newer run and its jobs once each, the cancelled run's jobs no more, and dispatches once" \
    "$(is "$(calls_of "$newer_run_id" run)|$(calls_of "$newer_run_id" jobs)|$(count jobs-calls)|$(count dispatch-calls)" '1|1|1|1')"
  check "makes no other call" "$(is "$(cat "$work/unexpected")" "")"

  # After a cancellation the list can hold the run that holds the commit's group, in progress, and a
  # newer one pending behind it, queued, which a still newer run can cancel in turn: the script waits
  # on the older one.
  echo "case: the list read again after a cancellation holds an older run in progress and a newer one queued"
  RUNS_LIST="runs-list-none.json runs-list-queued-in-progress.hand-made.json" \
    JOBS="jobs-build-cancelled.hand-made.json" OTHER_JOBS="jobs-47589722506.json" \
    drive fixture-branch "$head_sha" accepted run-queued.json
  check "exits 0, on the success of the older run's build job" "$(is "$status" 0)"
  check "waits instead on 48520251307, the older run, in progress" \
    "$(contains "$out" "^the build job of worker-image.yaml run $run_id .*cancelled.* waiting instead on worker-image.yaml run 48520251307")"
  check "reads that run and its jobs once each, and neither of 48520315144, the newer one, queued" \
    "$(is "$(calls_of 48520251307 run)|$(calls_of 48520251307 jobs)|$(calls_of 48520315144 run)|$(calls_of 48520315144 jobs)" '1|1|0|0')"
  check "makes no other call" "$(is "$(cat "$work/unexpected")" "")"

  # A successful run of SHA built or kept its image: the script ends the wait at it, and waits on
  # neither the older run in progress nor the newer one queued, whose build jobs fail here.
  echo "case: the list read again after a cancellation holds a success, an older run in progress and a newer one queued"
  RUNS_LIST="runs-list-none.json runs-list-queued-success-in-progress.hand-made.json" \
    JOBS="jobs-build-cancelled.hand-made.json" OTHER_JOBS="jobs-46778929729.json" \
    drive fixture-branch "$head_sha" accepted run-queued.json
  check "exits 0" "$(is "$status" 0)"
  check "names 48520251307 as a successful build of SHA in another run" \
    "$(contains "$out" "^worker-image.yaml run 48520251307 is a successful build of $head_sha in another run")"
  check "prints no ::error:: line" "$(is "$(contains "$out" '^::error::')" false)"
  check "reads the list twice, and no other run or its jobs" "$(is "$(count list-calls)|$(cat "$work/other-calls")" '2|')"
  check "makes no other call" "$(is "$(cat "$work/unexpected")" "")"
}
