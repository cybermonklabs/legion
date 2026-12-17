#!/usr/bin/env bash
# The five are the results of five of the seven jobs the merge job needs, in that order:
# `${{ needs.shard.result }}`, `${{ needs.alone.result }}`, `${{ needs.multiprocess.result }}`,
# `${{ needs.visual.result }}` and `${{ needs.verified-github.result }}`. The other two,
# embedder and multiprocess-witness, are not passed: neither uploads a blob report, a failure of
# either fails the nightly workflow that calls this one, and reading three names it. Each result
# is `success`, `skipped`, `failure` or `cancelled`, and `failure` and `cancelled` are what this
# script fails on, by job name. A lane whose jobs all skipped reaches no verdict: the merge job
# runs only where a shard or an alone leg ran, and reading one fails a leg that owed a blob report
# and uploaded none.
#
# They are arguments rather than keys of the step's `env:`, for the reason
# .github/ci-notes/dispatch-browser.md#the-shard-jobs-shell-rule-its-measured-steps-and-its-budget
# gives.
set -euo pipefail

usage() {
  echo "::error::dispatch-browser-verdict.sh takes the results of the five jobs it reports on:" \
    ".github/scripts/dispatch-browser-verdict.sh <shard> <alone>" \
    "<multiprocess> <visual> <verified-github>. It was given: $*"
  exit 1
}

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
    echo "::error::the merged report holds $unexpected failed rows;" \
      "reading three above says which legs they came from"
    failed=1
  fi
fi
exit "$failed"
