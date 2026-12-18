#!/usr/bin/env bash
# ci-ok-judge.sh: ci-ok's verdict, the last step of its job. Its test is the Verdict class of
# ci-route.test.sh.
#
# A failed test job is admitted only where the untouched step said pass: the group's change
# reaches none of its failed targets, so the group did not cause the failure (INFRA-6469 R14). The
# legs stay failed, so the run still counts as failed. Only a merge group lands on that pass: the
# merge bot still splits a staging group whose run concluded failure (dispatchFailed in
# mergebot/staging.go). A merge-bot staging dispatch also requires private-names, since the bot
# reads ci-ok alone.
#
# On a pull request the gate's decision comes first (gate.py, dispatch://INFRA-7964/spec#b-r-ci-gate).
# A run that tested nothing never passes a plain ci-ok. It posts one only to fail it, where the gate
# names the check ci-ok: for an older head, and for a hold over a head whose ci-ok passed, so that
# pass does not admit the head to the queue while held; the failure's title and line give why.
# Every other run that tested nothing posts its verdict under the gate's name of its own for it
# (CHECK, such as `ci-ok (not tested: needs an approving review at this head)`), which passes and
# says why: the head then has no failed ci-ok for a test that never ran, and no ci-ok at all until a
# run tests it, which the ruleset and the queue read as no pass. A run that tests, and a run that
# re-posts a pass of a run that tested the head, judge their jobs; a push run at a head whose test
# failed keeps that failure as the head's ci-ok, and fails under its own name
# (`ci-ok (run <id> tested this head)`).
#
# Env: NEEDS (toJSON(needs)), MERGE_BOT_STAGING, UNTOUCHED (the untouched step's verdict, empty
# where it did not run), DECISION, CHECK and WHY (the gate's outputs, empty off a pull request) and
# GITHUB_EVENT_NAME.
set -euo pipefail

jq -r 'to_entries[] | "\(.key): \(.value.result)"' <<< "$NEEDS"
summary() {
  if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then printf '**%s**: %s\n' "$1" "${WHY:-}" >> "$GITHUB_STEP_SUMMARY"; fi
}
case ${DECISION:-} in
  '' | test | testing-now) ;;
  tested-before)
    if [ "${CHECK:-ci-ok}" != ci-ok ]; then
      echo "::error title=$CHECK::$CHECK: ${WHY:-the gate gave no reason}"
      summary "$CHECK"
      exit 1
    fi
    echo "::notice::ci-ok judges this run's jobs: ${WHY:-}"
    ;;
  *)
    if [ "${CHECK:-ci-ok}" = ci-ok ]; then
      case $DECISION in
        held) title="Not tested: the merge window holds this pull request" ;;
        stale) title="Not tested: a newer head exists" ;;
        *) title="Not tested: the gate decided $DECISION" ;;
      esac
      # The title leads the message too: GitHub keeps a check run's output.title empty here and
      # shows the title only as an annotation's, while the job log carries the message alone.
      echo "::error title=$title::$title. ci-ok fails, gate decision $DECISION: ${WHY:-the gate gave no reason}"
      summary "$title"
      exit 1
    fi
    echo "::notice title=$CHECK::${WHY:-}"
    summary "$CHECK"
    exit 0
    ;;
esac
# Exact values only, as ci-route.sh compares them, where GitHub's expressions ignore case.
staging=false
if [ "$GITHUB_EVENT_NAME" = workflow_dispatch ] && [ "${MERGE_BOT_STAGING:-}" = true ]; then staging=true; fi
admitted='[]'
if [ "${UNTOUCHED:-}" = pass ]; then admitted='["test-arm64", "test-x86_64", "test-browser"]'; fi
failed=$(jq -r --argjson admitted "$admitted" '.targets.result as $targets | to_entries[] | select(.key != "private-names")
  | select(.value.result != "success" and (.value.result != "skipped" or $targets != "success"))
  | select((.value.result == "failure" and (.key as $job | $admitted | index($job) != null)) | not)
  | .key' <<< "$NEEDS")
if [ -n "$failed" ]; then
  echo "::error::ci-ok fails: $(echo "$failed" | paste -sd, -) did not succeed, and was not skipped by its own if: while targets succeeded"
  exit 1
fi
scan=$(jq -r '."private-names".result // "absent"' <<< "$NEEDS")
[ "$staging" = false ] || [ "$scan" = success ] || {
  echo "::error::ci-ok fails: private-names ended $scan; a merge-bot staging dispatch requires its public scan"
  exit 1
}
admits=$(jq -r --argjson admitted "$admitted" 'to_entries[] | select(.value.result == "failure" and (.key as $job | $admitted | index($job) != null)) | .key' <<< "$NEEDS")
if [ -n "$admits" ]; then
  echo "::warning::ci-ok passes with $(echo "$admits" | paste -sd, -) failed: the group's change reaches none of their failed targets (the untouched step's summary names each); the run still counts as failed"
fi
