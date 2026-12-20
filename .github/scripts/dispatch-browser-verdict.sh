#!/usr/bin/env bash
# The merge job's verdict, which its four readings do not give: they report, and this one fails
# the job on an upstream job whose result is neither success nor skipped, on a merged report that
# holds a failed row, and on one whose count of failed rows is no whole number of at most 18 digits.
#
# Who runs it, and what it takes:
#
#   .github/scripts/dispatch-browser-verdict.sh <shard> <alone>
#       <multiprocess> <visual> <verified-github> <layout>
#
# The six are the results of six of the eight jobs the merge job needs, in that order:
# `${{ needs.shard.result }}`, `${{ needs.alone.result }}`, `${{ needs.multiprocess.result }}`,
# `${{ needs.visual.result }}`, `${{ needs.verified-github.result }}` and
# `${{ needs.layout.result }}`. The other two, embedder and multiprocess-witness, are not passed:
# neither uploads a blob report, a failure of either fails the nightly workflow that calls this
# one, and reading three names it. Each result is `success`, `skipped`, `failure` or
# `cancelled`, and `failure` and `cancelled` are what this script fails on, by job name. A lane
# whose jobs all skipped reaches no verdict: the merge job runs only where a shard, an alone leg or
# the layout job ran, and reading one fails a leg that owed a blob report and uploaded none.
#
# They are arguments rather than keys of the step's `env:`, for the reason
# .github/ci-notes/dispatch-browser.md#the-shard-jobs-shell-rule-its-measured-steps-and-its-budget
# gives.
#
# It reads $RUNNER_TEMP/report.json, the report the merge step wrote, for the failed rows of the
# run. The third of the job's failures, a leg that owed a blob report and uploaded none, is
# reading one's, where it is found.
# The runner sets $RUNNER_TEMP for every step.
#
# Run from anywhere, with $RUNNER_TEMP set:
#   .github/scripts/dispatch-browser-verdict.sh success skipped skipped success skipped success
# CI runs it in dispatch-browser.yaml's merge job.
set -euo pipefail
# shellcheck source=.github/scripts/ci-log-command.sh
. "$(dirname "${BASH_SOURCE[0]}")/ci-log-command.sh"

usage() {
  printf '%s' "dispatch-browser-verdict.sh takes the results of the six jobs it reports on: .github/scripts/dispatch-browser-verdict.sh <shard> <alone> <multiprocess> <visual> <verified-github> <layout>. It was given: $*" |
    ci_log_command error || exit "$?"
  exit 1
}

[ "$#" -eq 6 ] || usage "$@"
failed=0
for pair in "shard:$1" "alone:$2" "multiprocess:$3" "visual:$4" "verified-github:$5" "layout:$6"; do
  case "${pair#*:}" in
    success | skipped) ;;
    *)
      printf "the %s job's result is %s, which is neither success nor skipped" "${pair%%:*}" "${pair#*:}" |
        ci_log_command error || exit "$?"
      failed=1
      ;;
  esac
done
report="$RUNNER_TEMP/report.json"
if [ -f "$report" ]; then
  unexpected=$(jq '.stats.unexpected' "$report")
  # The report is merged from the blob reports the legs uploaded, so the count is held to digits
  # before bash's test, whose error quotes it, or this job's own ::error:: prints it; and to 18 of
  # them, which bash's 64-bit integers always hold: past them `[ -gt ]` errors, and an `elif` that
  # errors takes no branch, so the job would pass.
  if [[ ! $unexpected =~ ^[0-9]{1,18}$ ]]; then
    printf '%s' "the merged report's stats.unexpected is no whole number of at most 18 digits, so its failed rows cannot be counted" |
      ci_log_command error || exit "$?"
    failed=1
  elif [ "$unexpected" -gt 0 ]; then
    printf 'the merged report holds %s failed rows; reading three above says which legs they came from' "$unexpected" |
      ci_log_command error || exit "$?"
    failed=1
  fi
fi
exit "$failed"
