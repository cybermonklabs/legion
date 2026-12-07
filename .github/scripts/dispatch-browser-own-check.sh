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
# Every fault is looked for whatever an earlier one found, so one run names them all. A row of the
# blob is a test that has an `onTestEnd` event in the zip's report.jsonl, the event stream of
# Playwright 1.64.1's blob reporter, counted once by its testId: a retried row is one row, and a
# skipped or failed row is a row. A row the blob's suite tree names and that never ended is none:
# `playwright merge-reports`' JSON stats count every row of the tree, a row with no result among
# the skipped, so their sum would hold a row the leg never finished to the count it printed. A
# failed row is the browser run's to fail the leg on. It prints the file it read and both counts,
# and exits 1 on any fault, 0 otherwise
# (.github/ci-notes/dispatch-browser.md#why-a-shard-or-alone-leg-counts-the-rows-of-its-blob-report).
#
# Beside its arguments it runs unzip and jq, which the browser image carries, and writes nothing.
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
  blob_rows=$(unzip -p "$blob_file" report.jsonl 2>/dev/null |
    jq -n '[inputs | select(.method == "onTestEnd") | .params.test.testId] | unique | length' \
      2>/dev/null) || blob_rows=""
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
