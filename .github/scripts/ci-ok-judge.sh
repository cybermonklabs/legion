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
# A run that tested nothing never passes a plain ci-ok. It posts one only to fail it, where the gate
# names the check ci-ok: for an older head, and for a hold over a head whose ci-ok passed, so that
# pass does not admit the head to the queue while held; the failure's title and line give why.
# Every other run that tested nothing posts its verdict under the gate's name of its own for it
# (CHECK, such as `ci-ok (not tested: needs an approving review at this head)`), which passes and
# says why: the head then has no failed ci-ok for a test that never ran, and no ci-ok at all until a
# run tests it, which the ruleset and the queue read as no pass. A run that tests, and a label run
# that re-posts the head's standing pass, judge their jobs.
#
# Env: NEEDS (toJSON(needs)), UNTOUCHED (the untouched step's verdict, empty where it did not run),
# DECISION, CHECK and WHY (the gate's outputs, empty off a pull request), GITHUB_EVENT_NAME and
# GITHUB_REF. A NEEDS that is not one non-empty JSON object fails before anything is judged: an
# empty NEEDS or an empty object would judge no job and pass, and any other such NEEDS gets the
# same named error rather than a bare jq error.
. "$(dirname "${BASH_SOURCE[0]}")/ci-log-command.sh" || exit "$?"
set -euo pipefail
# shellcheck source=.github/scripts/ci-log-guard.sh
. "$(dirname "${BASH_SOURCE[0]}")/ci-log-guard.sh"

if ! jq -se 'length == 1 and (.[0] | type == "object" and length > 0)' <<< "${NEEDS:-}" > /dev/null 2>&1; then
  { printf '%s' "ci-ok fails: NEEDS, the results of the jobs ci-ok needs, is not a non-empty JSON object" | ci_log_command error || exit "$?"; }
  exit 1
fi
jq -r 'to_entries[] | "\(.key): \(.value.result)"' <<< "$NEEDS"
summary() {
  if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then printf '**%s**: %s\n' "$1" "${WHY:-}" >> "$GITHUB_STEP_SUMMARY"; fi
}
case ${DECISION:-} in
  '' | test) ;;
  tested-before) { printf '%s' "ci-ok judges this run's jobs: $(ci_log_first_line <<< "${WHY:-}")" | ci_log_command notice || exit "$?"; } ;;
  *)
    if [ "${CHECK:-ci-ok}" = ci-ok ]; then
      case $DECISION in
        held) title="Not tested: the merge window holds this pull request" ;;
        stale) title="Not tested: a newer head exists" ;;
        *) title="Not tested: the gate decided $DECISION" ;;
      esac
      # The title leads the message too: GitHub keeps a check run's output.title empty here and
      # shows the title only as an annotation's, while the job log carries the message alone.
      { printf '%s' "$title. ci-ok fails, gate decision $DECISION: $(ci_log_first_line <<< "${WHY:-the gate gave no reason}")" | ci_log_command error "title=$title" || exit "$?"; }
      summary "$title"
      exit 1
    fi
    { printf '%s' "$(ci_log_first_line <<< "${WHY:-}")" | ci_log_command notice "title=$CHECK" || exit "$?"; }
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
if [ -n "$failed" ]; then
  { printf '%s' "ci-ok fails: $(echo "$failed" | paste -sd, -) did not succeed, and was not skipped by its own if: while targets succeeded" | ci_log_command error || exit "$?"; }
  exit 1
fi
scan=$(jq -r '."private-names".result // "absent"' <<< "$NEEDS")
[ "$staging" = false ] || [ "$scan" = success ] || {
  { printf '%s' "ci-ok fails: private-names ended $scan; a merge-bot staging push requires its public scan" | ci_log_command error || exit "$?"; }
  exit 1
}
admits=$(jq -r --argjson admitted "$admitted" 'to_entries[] | select(.value.result == "failure" and (.key as $job | $admitted | index($job) != null)) | .key' <<< "$NEEDS")
if [ -n "$admits" ]; then
  { printf '%s' "ci-ok passes with $(echo "$admits" | paste -sd, -) failed: the group's change reaches none of their failed targets (the untouched step's summary names each); the run still counts as failed" | ci_log_command warning || exit "$?"; }
fi
