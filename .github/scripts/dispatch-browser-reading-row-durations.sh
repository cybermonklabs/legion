#!/usr/bin/env bash
set -euo pipefail

report="$RUNNER_TEMP/report.json"
if [ ! -f "$report" ]; then
  echo "::warning::no merged report, so no durations; reading one above says why"
  exit 0
fi
jq -r '[.. | objects | select(has("specs")) | .specs[] | .tests[]] | .[]
  | (if (.projectName | startswith("stub")) then "stubbed" else "real-stack" end) as $class
  | .results[] | select(.status == "passed") | "\($class) \(.duration)"' "$report" \
  > "$RUNNER_TEMP/durations.txt"
{
  echo "### The row durations"
  echo
  echo "| class | rows | median ms | 95th percentile ms |"
  echo "| --- | ---: | ---: | ---: |"
} >> "$GITHUB_STEP_SUMMARY"
for class in stubbed real-stack; do
  stats=$(awk -v want="$class" '$1 == want { print $2 }' "$RUNNER_TEMP/durations.txt" |
    sort -n |
    awk '{ d[NR] = $1 } END { if (NR == 0) { print 0, 0, 0 } else {
      print NR, d[int((NR + 1) / 2)], d[NR < 2 ? 1 : int((NR * 95 + 99) / 100)] } }')
  # shellcheck disable=SC2086
  set -- $stats
  echo "| $class | $1 | $2 | $3 |" >> "$GITHUB_STEP_SUMMARY"
  echo "::notice title=dispatch-browser row durations::$class: $1 rows," \
    "median $2 ms, 95th percentile $3 ms"
done
