#!/usr/bin/env bash
# Run one Playwright command, keeping its exit status, blob and printed row count.
# Usage: bash dispatch-browser-record-blob.sh <parent-dir> <leg> <part-or-empty> <command> [args...]
# The parent directory holds leg-report/ for upload. Each run gets a separate blob output
# directory because Playwright empties it. Pass a nonempty part for a later run of the same leg.
set -euo pipefail

parent=$1
leg=$2
part=$3
shift 3

report="$parent/leg-report"
mkdir -p "$report/blob-report" "$report/rows"
scratch=$(mktemp -d "$parent/playwright-blob.XXXXXXXX")
trap 'rm -rf -- "$scratch"' EXIT
export PLAYWRIGHT_BLOB_OUTPUT_DIR="$scratch/blob-report"
export PLAYWRIGHT_BLOB_OUTPUT_NAME="report-$leg${part:+.$part}.zip"

# Keep reading the output after a red run, so the always-run upload can publish its report.
status=0
if "$@" 2>&1 | tee "$scratch/playwright.log"; then
  :
else
  codes=("${PIPESTATUS[@]}")
  status=${codes[0]}
  if [ "$status" -eq 0 ]; then status=${codes[1]}; fi
fi

blob="$PLAYWRIGHT_BLOB_OUTPUT_DIR/$PLAYWRIGHT_BLOB_OUTPUT_NAME"
if [ -f "$blob" ]; then
  mv -- "$blob" "$report/blob-report/"
fi

# One total per leg. If either run printed no count, leave the leg's count unreadable.
rows=$(awk '/^Running [0-9]+ tests? using / { total += $2; found = 1 } END { if (found) print total }' \
  "$scratch/playwright.log")
count="$report/rows/$leg.txt"
if [ -n "$part" ]; then
  prior=$(cat "$count" 2>/dev/null || true)
  if [ -n "$prior" ] && [ -n "$rows" ]; then
    rows=$((prior + rows))
  else
    rows=
  fi
fi
printf '%s\n' "$rows" > "$count"
exit "$status"
