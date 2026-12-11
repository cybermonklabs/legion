#!/usr/bin/env bash
# The merge job's verdict, which its four readings do not give: they report, and this one fails
# the job, on a dashboard job that did not succeed, on any other upstream job whose result is
# neither success nor skipped, and on a merged report that holds a failed row.
#
# Who runs it, and what it takes:
#
#   .github/scripts/dispatch-browser-verdict.sh [--no-reading-three] <binaries> <dashboard>
#       <shard> <alone> <multiprocess> <visual> <stub-values>
#
# The seven are the results of seven of the nine jobs the merge job needs, in that order:
# `${{ needs.binaries.result }}`, `${{ needs.dashboard.result }}`, `${{ needs.shard.result }}`,
# `${{ needs.alone.result }}`, `${{ needs.multiprocess.result }}`, `${{ needs.visual.result }}`
# and `${{ needs.stub-values.result }}`. The other two, embedder and ask-card, are not passed:
# neither uploads a blob report, a failure of either fails the ci.yaml job that calls this
# workflow, whose result ci-ok reads, and reading three names it. Each result is `success`,
# `skipped`, `failure` or `cancelled`, and `failure` and `cancelled` are what this script fails
# on, by job name.
#
# The dashboard result is read apart, and `success` is the only one it admits, an empty argument
# included. The jobs that run rows serve what that job built, and its `if:` admits every unit
# whose job needs that build, so it runs in every call in which this script runs: a `skipped`
# there is a producer that did not run, which leaves every one of those jobs skipped as well,
# and the six results below read a lane that ran nothing exactly as they read a lane whose jobs
# the lane's own `if:` held back.
# The alone, two-process and visual jobs skip on the lanes that do not run them; modelled jobs
# also skip when their Bazel unit was not selected.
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
#   .github/scripts/dispatch-browser-verdict.sh success success success skipped skipped success success
# CI runs it in dispatch-browser.yaml's merge jobs; --no-reading-three omits a reference to
# reading three from a failed-row message when that reading did not run.
set -euo pipefail

usage() {
  echo "::error::dispatch-browser-verdict.sh takes the results of the seven jobs it reports on:" \
    ".github/scripts/dispatch-browser-verdict.sh [--no-reading-three] <binaries> <dashboard>" \
    "<shard> <alone> <multiprocess> <visual> <stub-values>. It was given: $*"
  exit 1
}

reading_three=true
if [ "${1:-}" = "--no-reading-three" ]; then
  reading_three=false
  shift
fi
[ "$#" -eq 7 ] || usage "$@"
failed=0
case "$2" in
  success) ;;
  *)
    echo "::error::the dashboard job's result is ${2:-<none>}, and every job that runs rows" \
      "serves what that job built: only success is a run of this workflow"
    failed=1
    ;;
esac
for pair in "binaries:$1" \
  "shard:$3" "alone:$4" \
  "multiprocess:$5" "visual:$6" \
  "stub-values:$7"; do
  case "${pair#*:}" in
    success | skipped) ;;
    *)
      echo "::error::the ${pair%%:*} job's result is ${pair#*:}, which is neither success nor skipped"
      failed=1
      ;;
  esac
done
report="$RUNNER_TEMP/report.json"
if [ -f "$report" ]; then
  unexpected=$(jq '.stats.unexpected' "$report")
  if [ "$unexpected" -gt 0 ]; then
    if [ "$reading_three" = true ]; then
      echo "::error::the merged report holds $unexpected failed rows;" \
        "reading three above says which legs they came from"
    else
      echo "::error::the merged report holds $unexpected failed rows"
    fi
    failed=1
  fi
fi
exit "$failed"
