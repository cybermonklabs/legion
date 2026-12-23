#!/usr/bin/env bash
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
      echo "::error title=$title::$title. ci-ok fails, gate decision $DECISION: ${WHY:-the gate gave no reason}"
      summary "$title"
      exit 1
    fi
    echo "::notice title=$CHECK::${WHY:-}"
    summary "$CHECK"
    exit 0
    ;;
esac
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
