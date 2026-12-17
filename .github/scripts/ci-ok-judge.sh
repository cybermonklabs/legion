#!/usr/bin/env bash
# ci-ok-judge.sh: ci-ok's verdict, the last step of its job. Its test is the Verdict class of
# ci-route.test.sh.
#
# A failed test job is admitted only where the untouched step said pass: the group's change
# reaches none of its failed targets, so the group did not cause the failure (INFRA-6469 R14). The
# legs stay failed, so the run still counts as failed. Only a merge group lands on that pass: the
# merge bot still splits a staging group whose run concluded failure (mergebot/staging.go). The
# verdict reads no private-names, on every route the merge bot's staging push included: its own
# check run is what main's ruleset requires.
#
# Env: NEEDS (toJSON(needs)), UNTOUCHED (the untouched step's verdict, empty where it did not run)
# and GITHUB_EVENT_NAME.
set -euo pipefail

jq -r 'to_entries[] | "\(.key): \(.value.result)"' <<< "$NEEDS"
# Exact values only, as ci-route.sh compares them, where GitHub's expressions ignore case.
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
admits=$(jq -r --argjson admitted "$admitted" 'to_entries[] | select(.value.result == "failure" and (.key as $job | $admitted | index($job) != null)) | .key' <<< "$NEEDS")
if [ -n "$admits" ]; then
  echo "::warning::ci-ok passes with $(echo "$admits" | paste -sd, -) failed: the group's change reaches none of their failed targets (the untouched step's summary names each); the run still counts as failed"
fi
