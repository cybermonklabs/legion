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
# On a pull request the gate's decision comes first (targets.py gate). A run that tested nothing
# because the merge window holds the pull request, or because its head is no longer the pull
# request's, fails with the gate's reason as its title and line (dispatch://INFRA-7964/spec#b-r-ci-gate).
# A run that tested nothing because no approving review stands, and one whose head another run
# tests now, are named apart from ci-ok in ci.yaml, so neither posts a ci-ok: their verdict passes
# and says why, and the head has no ci-ok until a run tests it, which the ruleset and the queue
# read as no pass. A not-tested head is no failed head, so it is not posted as one: Dispatch would
# derive a fail for every check that names ci-ok. A label run whose head another run tested and
# passed judges its jobs as any run does; a decision this does not know fails.
#
# Env: NEEDS (toJSON(needs)), MERGE_BOT_STAGING, UNTOUCHED (the untouched step's verdict, empty
# where it did not run), DECISION and WHY (targets' gate outputs, empty off a pull request) and
# GITHUB_EVENT_NAME.
set -euo pipefail

jq -r 'to_entries[] | "\(.key): \(.value.result)"' <<< "$NEEDS"
summary() {
  if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then printf '**%s**: %s\n' "$1" "${WHY:-}" >> "$GITHUB_STEP_SUMMARY"; fi
}
untested() {
  echo "::error title=$1::ci-ok fails, gate decision ${DECISION:-none}: ${WHY:-the gate gave no reason}"
  summary "$1"
  exit 1
}
case ${DECISION:-} in
  '' | test) ;;
  held) untested "Not tested: the merge window holds this pull request" ;;
  stale) untested "Not tested: a newer head exists" ;;
  unapproved)
    echo "::notice title=Not tested: this head needs an approving review::${WHY:-}"
    summary "Not tested: this head needs an approving review"
    exit 0
    ;;
  tested-before) echo "::notice::ci-ok judges this run's jobs: ${WHY:-}" ;;
  testing-now)
    echo "::notice::${WHY:-}"
    exit 0
    ;;
  *) untested "ci-ok: targets decided '$DECISION', which this judge does not know" ;;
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
