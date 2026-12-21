#!/usr/bin/env bash
set -euo pipefail

binary="${TEST_SRCDIR:?}/${TEST_WORKSPACE:?}/${1:?missing replay binary}"
export LEGION_LEAN_EXPECTED=1 GO_TEST_RUN_FROM_BAZEL=1 GO_TEST_WRAP=0

run_replay() {
  local output=$1 selector=$2
  shift 2
  if ! "$binary" -test.v -test.run "$selector" >"$output" 2>&1; then
    cat "$output"
    return 1
  fi
  cat "$output"
  local log marker
  log=$(<"$output")
  for marker; do
    if [[ "$log" != *"--- PASS: $marker "* ]]; then
      printf 'Expected replay did not pass: %s\n' "$marker" >&2
      return 1
    fi
  done
}

if missed=$(run_replay "$TEST_TMPDIR/empty.log" '^NoS3bReplayRuns$' TestMergeReadObservationsAgreeWithLean 2>&1); then
  printf 'An empty Go test selection escaped the replay check\n' >&2
  exit 1
fi
printf '%s\n' "$missed"
[[ "$missed" == *'Expected replay did not pass: TestMergeReadObservationsAgreeWithLean'* ]]

run_replay "$TEST_TMPDIR/observations.log" '^TestMergeReadObservationsAgreeWithLean$' \
  TestMergeReadObservationsAgreeWithLean/opened \
  TestMergeReadObservationsAgreeWithLean/reopened \
  TestMergeReadObservationsAgreeWithLean/synchronized \
  TestMergeReadObservationsAgreeWithLean/same_head \
  TestMergeReadObservationsAgreeWithLean/unrecorded_settlement
run_replay "$TEST_TMPDIR/step.log" '^TestStepAgreesWithLean$/^(techread_defers_then_tells_once|same_head_becomes_ready|joined_review_lead_does_not_settle|technical_read_precedes_close_of_prior_round|clean_approval_expires_without_notice|passed_review_place_does_not_ask_read|running_review_place_asks_read)$' \
  TestStepAgreesWithLean/techread_defers_then_tells_once \
  TestStepAgreesWithLean/same_head_becomes_ready \
  TestStepAgreesWithLean/joined_review_lead_does_not_settle \
  TestStepAgreesWithLean/technical_read_precedes_close_of_prior_round \
  TestStepAgreesWithLean/clean_approval_expires_without_notice \
  TestStepAgreesWithLean/passed_review_place_does_not_ask_read \
  TestStepAgreesWithLean/running_review_place_asks_read
