#!/usr/bin/env bash
set -euo pipefail

usage() {
  echo "::error::dispatch-browser-verdict.sh takes the results of the six jobs it reports on:" \
    ".github/scripts/dispatch-browser-verdict.sh <shard> <alone>" \
    "<multiprocess> <visual> <verified-github> <layout>. It was given: $*"
  exit 1
}

[ "$#" -eq 6 ] || usage "$@"
failed=0
for pair in "shard:$1" "alone:$2" "multiprocess:$3" "visual:$4" "verified-github:$5" "layout:$6"; do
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
