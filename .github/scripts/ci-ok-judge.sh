#!/usr/bin/env bash
# ci-ok-judge.sh: the last step of ci.yaml's ci-ok job, its verdict over every job of the run.
#
# It fails when targets failed or was skipped, and when any job ci-ok needs but private-names did
# not succeed and was not skipped by its own if: while targets succeeded. A merge-bot staging
# dispatch also requires private-names' success, since the bot reads ci-ok alone.
#
# One failure does not fail it: on a merge group, a failed test-arm64, test-x86_64 or test-browser
# where the step before it, merge-bot-check untouched, said pass: every failed job of the run is a
# test leg whose verdict alone failed, its failed-target file is complete, and the group's change
# reaches none of its failed targets (mergebot.FindCause). The group did not cause that failure, so
# it does not hold the group (root spec INFRA-6469 R14, INFRA-7800 R11's verdict policy). The legs
# stay failed, so the run still concludes failure and counts as a failed run; the step before
# names each failed target in the job summary. A cancelled test job is never admitted. The merge
# bot's staging run gets the same verdict, but only a merge group lands on it: the bot still splits
# a staging group whose run concluded failure (dispatchFailed in mergebot/staging.go).
#
# Its inputs, from the step's env:
#   NEEDS              toJSON(needs) of the ci-ok job.
#   MERGE_BOT_STAGING  the dispatch's merge-bot-staging input, true or empty.
#   UNTOUCHED          the untouched step's verdict output: pass, fail or unknown; empty where that
#                      step did not run. Only pass admits anything.
#   GITHUB_EVENT_NAME  as Actions sets it.
#
# Its test is the Verdict class of ci-route.test.sh beside it.
set -euo pipefail

jq -r 'to_entries[] | "\(.key): \(.value.result)"' <<< "$NEEDS"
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
