#!/usr/bin/env bash
# The own check of one shard or alone leg of the Dispatch browser suite: whether the leg's own
# output is whole. The leg's target runs it at its end, after its browser run, so each target
# decides its own verdict with it and no other job has to join the legs' reports before anything
# fails.
#
# Who runs it, and what it takes:
#
#   .github/scripts/dispatch-browser-own-check.sh <out> <leg>
#
# .github/scripts/dispatch-browser-shard-suite.sh, in the targets
# //packages/dispatch:e2e_full_shard_<n>, and .github/scripts/dispatch-browser-alone-suite.sh, in
# the targets //packages/dispatch:e2e_<project>, run it in the browser image after their other
# end-of-run checks and before their exit. <out> is the target's $TEST_UNDECLARED_OUTPUTS_DIR,
# which the suite wrote its reports into, and <leg> is the leg's name as its reports carry it:
# shard-<n> or alone-<project> (shard-3, alone-webkit-alone).
#
# It reads the leg's own outputs, the target's and nothing else, and fails where any of these
# holds, with one `::error::` line for each, naming each file:
# - the outputs lack this leg's blob report, <out>/blob-report/report-<leg>.zip;
# - a shard leg's outputs lack either of its row lists, <out>/rows/<leg>.selection.jsonl and
#   <out>/rows/<leg>.ran.jsonl, which packages/dispatch/e2e/shard-reporter.ts writes (an alone leg
#   is not sharded and writes no lists);
# - the count the leg's suite script wrote, <out>/rows/<leg>.txt, is absent or no whole number,
#   so the leg cannot read back what it printed;
# - the leg's blob report cannot be read;
# - the rows that blob holds differ from the count.
# Every fault is looked for whatever an earlier one found, so one run names them all. The blob's
# rows are read by `bunx playwright merge-reports --reporter=json`, run from packages/dispatch,
# whose Playwright is the one the leg ran, over a scratch directory that holds this leg's one zip
# and no other leg's: the sum of expected, unexpected, flaky and skipped in the JSON report's
# stats, which counts each row once whatever its outcome and its retries. It merges no report of
# another leg. Its exit is not read: a failed row is the browser run's to fail the leg on, and an
# unreadable blob shows as a JSON report that is not written or whose stats are not whole numbers.
# The JSON report goes to a scratch file through PLAYWRIGHT_JSON_OUTPUT_FILE, as
# dispatch-browser-report.sh names its own: in the target that variable names the leg's own
# playwright-report.json (dispatch-browser-target.sh), and Playwright's json reporter reads it
# before PLAYWRIGHT_JSON_OUTPUT_NAME, so a merge that left it as it was would write over the
# leg's report. It prints the file it read and both counts, and exits 1 on any fault, 0 otherwise.
#
# Beside its arguments it runs jq and bunx, which the browser image carries, and writes only under
# a scratch directory of mktemp's, the test's own $TEST_TMPDIR in a target.
#
# Run from anywhere: .github/scripts/dispatch-browser-own-check.sh <out> <leg>
# Its tests are .github/scripts/dispatch-browser-own-check.test.sh.
set -euo pipefail
shopt -s inherit_errexit

usage() {
  echo "::error::dispatch-browser-own-check.sh takes the target's undeclared outputs directory" \
    "and the leg's name: .github/scripts/dispatch-browser-own-check.sh <out> <leg>, where <leg>" \
    "is shard-<n> or alone-<project>. It was given: $*"
  exit 1
}

[ "$#" -eq 2 ] && [ -n "$1" ] || usage "$@"
[[ $2 =~ ^(shard-[1-9][0-9]*|alone-[a-z0-9][a-z0-9-]*)$ ]] || usage "$@"
out=$1
leg=$2
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)

scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
faults=0

blob_file="$out/blob-report/report-$leg.zip"
if [ ! -f "$blob_file" ]; then
  echo "::error::leg $leg is missing its blob report $blob_file"
  faults=$((faults + 1))
fi
if [[ $leg == shard-* ]]; then
  for list in "$out/rows/$leg.selection.jsonl" "$out/rows/$leg.ran.jsonl"; do
    if [ ! -f "$list" ]; then
      echo "::error::leg $leg is missing its row list $list"
      faults=$((faults + 1))
    fi
  done
fi

count_file="$out/rows/$leg.txt"
printed_rows=$(cat "$count_file" 2>/dev/null || true)
if ! [[ $printed_rows =~ ^[0-9]+$ ]]; then
  echo "::error::leg $leg cannot read its own count back from $count_file"
  printed_rows=""
  faults=$((faults + 1))
fi

blob_rows=""
if [ -f "$blob_file" ]; then
  mkdir "$scratch/blob"
  cp "$blob_file" "$scratch/blob/"
  (cd "$root/packages/dispatch" &&
    PLAYWRIGHT_JSON_OUTPUT_FILE="$scratch/report.json" \
      bunx playwright merge-reports --reporter=json "$scratch/blob") || true
  blob_rows=$(jq -r '.stats | [.expected, .unexpected, .flaky, .skipped]
    | if all(type == "number") then add else empty end' "$scratch/report.json" 2>/dev/null ||
    true)
  if ! [[ $blob_rows =~ ^[0-9]+$ ]]; then
    echo "::error::leg $leg cannot read its blob report $blob_file"
    blob_rows=""
    faults=$((faults + 1))
  fi
fi

if [ -n "$blob_rows" ] && [ -n "$printed_rows" ]; then
  echo "leg $leg: read $blob_file ($blob_rows rows) against $count_file ($printed_rows printed)"
  if [ "$blob_rows" -ne "$printed_rows" ]; then
    echo "::error::leg $leg blob report $blob_file holds $blob_rows rows, against" \
      "$printed_rows printed in $count_file"
    faults=$((faults + 1))
  fi
fi
[ "$faults" -eq 0 ] || exit 1
