#!/usr/bin/env bash
set -euo pipefail

report="$RUNNER_TEMP/report.json"
if [ ! -f "$report" ]; then
  echo "::warning::no merged report, so no flake rate; the step above says why"
  exit 0
fi
total=$(jq '.stats.expected + .stats.unexpected + .stats.flaky + .stats.skipped' "$report")
flaky=$(jq '.stats.flaky' "$report")
rate=$(awk -v f="$flaky" -v t="$total" 'BEGIN { printf "%.2f", t ? 100 * f / t : 0 }')
rows=$(jq -r '[.. | objects | select(has("specs")) | .specs[] as $spec | $spec.tests[]
  | select(.status == "flaky")
  | "\($spec.file):\($spec.line) [\(.projectName)] \($spec.title)"] | sort | .[]' "$report")
{
  echo "### The flake rate"
  echo
  echo "$flaky flaky rows of $total, which is $rate per cent."
  echo
  if [ -n "$rows" ]; then
    echo "$rows" | while IFS= read -r row; do echo "- $row"; done
  else
    echo "No row passed on a retry."
  fi
} >> "$GITHUB_STEP_SUMMARY"
echo "::notice title=dispatch-browser flake rate::$flaky flaky rows of $total, $rate per cent"
# One line per flaky row, so a log reader gets what the summary got. A row's trace is in
# its leg's dispatch-browser-test-results artifact, which is uploaded on a green run too.
[ -z "$rows" ] || echo "$rows" | while IFS= read -r row; do
  echo "::notice title=dispatch-browser flaky row::$row"
done
