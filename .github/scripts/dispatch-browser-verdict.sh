#!/usr/bin/env bash
# The merge job's verdict, which its four readings do not give: they report, and this one fails
# the job on an upstream job whose result is neither success nor skipped, and on a merged report
# that holds a failed row.
#
# Who runs it, and what it takes:
#
#   .github/scripts/dispatch-browser-verdict.sh [--no-reading-three] <shard> <alone>
#       <multiprocess> <visual> <verified-github>
#
# The five are the results of five of the eight jobs the merge job needs, in that order:
# `${{ needs.shard.result }}`, `${{ needs.alone.result }}`, `${{ needs.multiprocess.result }}`,
# `${{ needs.visual.result }}` and `${{ needs.verified-github.result }}`. The other three,
# embedder, ask-card and multiprocess-witness, are not passed: none uploads a blob report, a
# failure of any fails the ci.yaml job that calls this workflow, whose result ci-ok reads, and
# reading three names it. Each result is `success`, `skipped`, `failure` or `cancelled`, and
# `failure` and `cancelled` are what this script fails on, by job name. A lane whose jobs all
# skipped reaches no verdict: the merge job runs only where a shard or an alone leg ran, and
# reading one fails a leg that owed a blob report and uploaded none.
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
#   .github/scripts/dispatch-browser-verdict.sh success skipped skipped success skipped
# CI runs it in dispatch-browser.yaml's merge job (and, with --no-reading-three, its
# merge-references job, which runs no reading three).
set -euo pipefail

usage() {
  echo "::error::dispatch-browser-verdict.sh takes the results of the five jobs it reports on:" \
    ".github/scripts/dispatch-browser-verdict.sh [--no-reading-three] <shard> <alone>" \
    "<multiprocess> <visual> <verified-github>. It was given: $*"
  exit 1
}

reading_three=true
if [ "${1:-}" = "--no-reading-three" ]; then
  reading_three=false
  shift
fi
[ "$#" -eq 5 ] || usage "$@"
failed=0
for pair in "shard:$1" "alone:$2" "multiprocess:$3" "visual:$4" "verified-github:$5"; do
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
