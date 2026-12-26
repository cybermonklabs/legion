#!/usr/bin/env bash
# ci-ok-judge.sh: ci-ok's verdict, the last step of its job. Its test is the Verdict class of
# ci-route.test.sh.
#
# A failed test job is admitted only where the untouched step said pass: the group's change
# reaches none of its failed targets, so the group did not cause the failure (INFRA-6469 R14). The
# legs stay failed, so the run still counts as failed. Only a merge group lands on that pass: the
# merge bot still splits a staging group whose run concluded failure (mergebot/staging.go).
# private-names is judged as every other job, wherever it ran, since main's ruleset requires ci-ok
# and not the scan's own check run. The merge bot's staging push (a push of
# refs/heads/automation/merge-bot/) also requires that it ran and succeeded, since the bot reads
# ci-ok alone.
#
# On a pull request the gate's decision comes first (gate.py, dispatch://INFRA-7964/spec#b-r-ci-gate).
# A run the gate decided `check` runs the cheap checks, and its plain ci-ok judges every one: gate,
# targets, pr-title with its lint, build and each test job's legs over the reached fast tests. Once
# targets succeeded, none of build, test-arm64, test-x86_64 and test-browser may be skipped there,
# since on that decision each one's own if: then starts it; where targets did not succeed (a
# planning fault), the verdict names targets and the jobs it kept from starting, as off a pull
# request. A run of any other decision starts no build and no test, and posts a plain ci-ok only to
# fail it, where the gate names the check ci-ok: for an older head, and for a hold over a head whose
# ci-ok passed or could still pass, so that pass does not admit the head to the queue while held;
# the failure's title and line give why. Every other such run posts its verdict under the gate's
# name of its own for it (CHECK, such as `ci-ok (not tested: a draft)`), which passes and says why:
# the head then has no failed ci-ok for a check that never ran.
#
# On a merge group ci-ok runs on a run cancelled by hand too, under always(), so that main's queue
# reads a failure rather than waiting out its 180 minutes; a force-cancel ends it with no verdict.
# There each test job's own if: starts it once targets succeeded, unless the run was cancelled,
# and a class that selected nothing still takes one leg, so a test job skipped while targets
# succeeded was kept from running by a cancel: the verdict fails it. A later attempt's ci-ok whose
# needs keep that skip fails it the same way.
#
# Env: NEEDS (toJSON(needs)), UNTOUCHED (the untouched step's verdict, empty where it did not run),
# DECISION, CHECK and WHY (the gate's outputs, empty off a pull request), GITHUB_EVENT_NAME and
# GITHUB_REF. A NEEDS that is not one non-empty JSON object fails before anything is judged: an
# empty NEEDS or an empty object would judge no job and pass, and any other such NEEDS gets the
# same named error rather than a bare jq error.
set -euo pipefail

if ! jq -se 'length == 1 and (.[0] | type == "object" and length > 0)' <<< "${NEEDS:-}" > /dev/null 2>&1; then
  echo "::error::ci-ok fails: NEEDS, the results of the jobs ci-ok needs, is not a non-empty JSON object"
  exit 1
fi
jq -r 'to_entries[] | "\(.key): \(.value.result)"' <<< "$NEEDS"
summary() {
  if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then printf '**%s**: %s\n' "$1" "${WHY:-}" >> "$GITHUB_STEP_SUMMARY"; fi
}
case ${DECISION:-} in
  '' | check) ;;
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
if [ "$GITHUB_EVENT_NAME" = push ] && [[ ${GITHUB_REF:-} == refs/heads/automation/merge-bot/* ]]; then staging=true; fi
admitted='[]'
if [ "${UNTOUCHED:-}" = pass ]; then admitted='["test-arm64", "test-x86_64", "test-browser"]'; fi
failed=$(jq -r --argjson admitted "$admitted" '.targets.result as $targets | to_entries[]
  | select(.value.result != "success" and (.value.result != "skipped" or $targets != "success"))
  | select((.value.result == "failure" and (.key as $job | $admitted | index($job) != null)) | not)
  | .key' <<< "$NEEDS")
if [ "${GITHUB_EVENT_NAME:-}" = pull_request ] && [ "${DECISION:-}" = check ]; then
  skipped=$(jq -r 'select(.targets.result == "success") | to_entries[] | select((.key == "build" or (.key | startswith("test-"))) and .value.result == "skipped") | .key' <<< "$NEEDS")
  if [ -n "$skipped" ]; then
    echo "::error::ci-ok fails: $(echo "$skipped" | paste -sd, -) skipped on a pull request whose gate decided check, so its cheap checks did not run"
    exit 1
  fi
fi
if [ "${GITHUB_EVENT_NAME:-}" = merge_group ]; then
  skipped=$(jq -r 'select(.targets.result == "success") | to_entries[] | select((.key | startswith("test-")) and .value.result == "skipped") | .key' <<< "$NEEDS")
  if [ -n "$skipped" ]; then
    echo "::error::ci-ok fails: $(echo "$skipped" | paste -sd, -) skipped on a merge group whose targets succeeded, so a cancel kept it from running"
    exit 1
  fi
fi
if [ -n "$failed" ]; then
  echo "::error::ci-ok fails: $(echo "$failed" | paste -sd, -) did not succeed, and was not skipped by its own if: while targets succeeded"
  exit 1
fi
scan=$(jq -r '."private-names".result // "absent"' <<< "$NEEDS")
[ "$staging" = false ] || [ "$scan" = success ] || {
  echo "::error::ci-ok fails: private-names ended $scan; a merge-bot staging push requires its public scan"
  exit 1
}
admits=$(jq -r --argjson admitted "$admitted" 'to_entries[] | select(.value.result == "failure" and (.key as $job | $admitted | index($job) != null)) | .key' <<< "$NEEDS")
if [ -n "$admits" ]; then
  echo "::warning::ci-ok passes with $(echo "$admits" | paste -sd, -) failed: the group's change reaches none of their failed targets (the untouched step's summary names each); the run still counts as failed"
fi
