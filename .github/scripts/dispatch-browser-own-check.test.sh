#!/usr/bin/env bash
# Tests for dispatch-browser-own-check.sh, the check each shard and alone target of the Dispatch
# browser suite makes of its own outputs at its end: its blob report, a shard target's two row
# lists, the count it printed, and the rows its blob report holds against that count.
#
# The blob reports are real ones, kept under .github/scripts/testdata/dispatch-browser-own-check/:
# report-shard-1.zip (3 rows: one passed, one flaky, one skipped), report-shard-1-short.zip (2 rows:
# the passed and the skipped one) and report-alone-webkit-alone.zip (3 rows, as report-shard-1.zip).
# They are Playwright 1.64.1 blob reports, written in a scratch directory holding only
# @playwright/test 1.64.1 (bun add @playwright/test@1.64.1) by
#   PLAYWRIGHT_BLOB_OUTPUT_DIR="$PWD/blob" PLAYWRIGHT_BLOB_OUTPUT_NAME=NAME.zip bunx playwright test --config three.config.ts --reporter=list,blob
# (two.config.ts for the short one), on 2026-12-04, for the leg check of #7184, and restored byte
# for byte from that change's .github/scripts/testdata/dispatch-browser-leg-check/ with
# `git show a91f29c4:.github/scripts/testdata/dispatch-browser-leg-check/NAME.zip`. One case reads
# a blob that the function unended below derives at run time from report-shard-1.zip: the blob of
# a leg whose last row never ended.
#
# Each case stages a target's undeclared outputs of its own, as the suite scripts leave them: the
# blob report, the row count, a shard target's two lists and the JSON report of its run, which the
# target names in PLAYWRIGHT_JSON_OUTPUT_FILE (dispatch-browser-target.sh); each case changes one
# of them. It runs the script under test in place, from a directory outside the checkout. A tree
# without the script under test still runs every case: the drive records a failed run and the
# case's checks fail by name.
#
# Run from anywhere: .github/scripts/dispatch-browser-own-check.test.sh
# CI runs it as //.github/scripts:dispatch_browser_own_check_test. It needs unzip, jq and python3,
# which writes the derived zip.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
data="$script_dir/testdata/dispatch-browser-own-check"
own_check="$script_dir/dispatch-browser-own-check.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

row() { printf '["chromium","e2e/file-%s.e2e.ts","row %s"]\n' "$1" "$1"; }

# outputs <leg> <count> <zip>: a fresh outputs directory for that leg, holding its count file (no
# file where <count> is `absent`), its blob report, a copy of the fixture <zip>, or of the zip at
# <zip> where that is a path (none where <zip> is `absent`), a shard leg's two row lists and the
# JSON report its run wrote. Sets $o to it.
outputs() {
  local leg=$1 count=$2 zip=$3
  o=$(mktemp -d "$work/out.XXXXXX")
  mkdir -p "$o/rows" "$o/blob-report"
  [ "$count" = absent ] || printf '%s\n' "$count" > "$o/rows/$leg.txt"
  [[ $zip == /* ]] || zip="$data/$zip"
  [ "$zip" = "$data/absent" ] || cp "$zip" "$o/blob-report/report-$leg.zip"
  if [[ $leg == shard-* ]]; then
    { row 1; row 2; row 3; row 4; row 5; row 6; } > "$o/rows/$leg.selection.jsonl"
    { row 1; row 2; row 3; } > "$o/rows/$leg.ran.jsonl"
  fi
  echo '{"suites": []}' > "$o/playwright-report.json"
}

# unended <fixture> <zip>: writes <zip>, a copy of the real blob report <fixture> in which the last
# row to end never ended: every event of that row's run is left out of report.jsonl (its
# onTestBegin, its steps and its onTestEnd), and the suite tree of the onProject events, which
# names every row the leg was given, is kept as it was, as the blob of a leg stopped before that
# row's end holds it.
unended() {
  local dir id
  dir=$(mktemp -d "$work/unended.XXXXXX")
  unzip -q "$data/$1" -d "$dir"
  id=$(jq -r 'select(.method == "onTestEnd") | .params.test.testId' "$dir/report.jsonl" | tail -n 1)
  jq -c --arg id "$id" 'select(.params.testId != $id and .params.test.testId != $id)' \
    "$dir/report.jsonl" > "$dir/kept.jsonl"
  mv "$dir/kept.jsonl" "$dir/report.jsonl"
  python3 - "$dir" "$2" <<'PY'
import os
import sys
import zipfile

source, target = sys.argv[1], sys.argv[2]
with zipfile.ZipFile(target, "w", zipfile.ZIP_DEFLATED) as archive:
    for base, _, files in os.walk(source):
        for name in sorted(files):
            path = os.path.join(base, name)
            archive.write(path, os.path.relpath(path, source))
PY
}

# drive <leg>: the script under test over $o, as a target runs it there.
drive() {
  set +e
  if [ -f "$own_check" ]; then
    mkdir -p "$work/tmp"
    out=$(cd "$work" && TMPDIR="$work/tmp" \
      PLAYWRIGHT_JSON_OUTPUT_FILE="$o/playwright-report.json" "$own_check" "$o" "$1" 2>&1)
    status=$?
  else
    out="dispatch-browser-own-check.test.sh: this tree holds no dispatch-browser-own-check.sh, so this drive ran nothing"
    status=127
  fi
  set -e
  if [ "$status" -ne 0 ] && [ "$status" -ne 1 ]; then echo "    (drive exited $status: ${out%%$'\n'*})"; fi
}

errors() { grep -c '^::error::' <<<"$out" || true; }
# A path as a basic regular expression that matches it alone.
re() { sed 's/[][\.*^$]/\\&/g' <<<"$1"; }
blob_file() { re "$o/blob-report/report-$1.zip"; }
count_file() { re "$o/rows/$1.txt"; }

echo "case: a complete shard target passes and prints both counts"
outputs shard-1 3 report-shard-1.zip
# Another leg's blob report beside this one's, so a check that merged the directory would read 6.
cp "$data/report-shard-1.zip" "$o/blob-report/report-shard-2.zip"
drive shard-1
check "exits 0" "$(is "$status" 0)"
check "prints the blob's rows against the printed count, its one zip alone" \
  "$(contains "$out" "^leg shard-1: read $(blob_file shard-1) (3 rows) against $(count_file shard-1) (3 printed)$")"
check "prints no ::error:: line" "$(is "$(errors)" 0)"
check "leaves the JSON report of the run as the run wrote it" \
  "$(is "$(cat "$o/playwright-report.json")" '{"suites": []}')"

echo "case: a complete alone target passes with no row lists"
outputs alone-webkit-alone 3 report-alone-webkit-alone.zip
drive alone-webkit-alone
check "exits 0" "$(is "$status" 0)"
check "prints the blob's rows against the printed count" \
  "$(contains "$out" "^leg alone-webkit-alone: read $(blob_file alone-webkit-alone) (3 rows) against $(count_file alone-webkit-alone) (3 printed)$")"
check "naming no row list" "$(is "$(contains "$out" 'row list')" false)"

echo "case: a shard target's blob report lacks one row it printed, while its lists are complete"
outputs shard-1 3 report-shard-1-short.zip
drive shard-1
check "fails" "$(is "$status" 1)"
check "names the blob, the printed count and both counts" \
  "$(contains "$out" "^::error::leg shard-1 blob report $(blob_file shard-1) holds 2 rows, against 3 printed in $(count_file shard-1)$")"
check "and no other fault" "$(is "$(errors)" 1)"

echo "case: a blob report holding more rows than the target printed"
outputs shard-1 2 report-shard-1.zip
drive shard-1
check "fails" "$(is "$status" 1)"
check "names both counts" \
  "$(contains "$out" "^::error::leg shard-1 blob report $(blob_file shard-1) holds 3 rows, against 2 printed in $(count_file shard-1)$")"

echo "case: a blob report whose last row never ended, while its suite tree names all three rows"
unended report-shard-1.zip "$work/report-shard-1-unended.zip"
outputs shard-1 3 "$work/report-shard-1-unended.zip"
drive shard-1
check "fails: a row with no result is no row, though Playwright's merged stats would count it skipped" \
  "$(is "$status" 1)"
check "names both counts" \
  "$(contains "$out" "^::error::leg shard-1 blob report $(blob_file shard-1) holds 2 rows, against 3 printed in $(count_file shard-1)$")"

echo "case: a target's outputs lack its blob report"
for leg in shard-1 alone-webkit-alone; do
  outputs "$leg" 3 absent
  drive "$leg"
  check "$leg: fails" "$(is "$status" 1)"
  check "$leg: names the blob report it lacks" \
    "$(contains "$out" "^::error::leg $leg is missing its blob report $(blob_file "$leg")$")"
  check "$leg: and no other fault" "$(is "$(errors)" 1)"
done

echo "case: a shard target's outputs lack its row lists"
outputs shard-1 3 report-shard-1.zip
rm "$o/rows/shard-1.selection.jsonl" "$o/rows/shard-1.ran.jsonl"
drive shard-1
check "fails" "$(is "$status" 1)"
check "names the selection it lacks" \
  "$(contains "$out" "^::error::leg shard-1 is missing its row list $(re "$o/rows/shard-1.selection.jsonl")$")"
check "and the rows it ran" \
  "$(contains "$out" "^::error::leg shard-1 is missing its row list $(re "$o/rows/shard-1.ran.jsonl")$")"
check "while its blob and its count agree" "$(contains "$out" '(3 rows) against .* (3 printed)$')"
outputs shard-1 3 report-shard-1.zip
rm "$o/rows/shard-1.ran.jsonl"
drive shard-1
check "one list absent: fails" "$(is "$status" 1)"
check "one list absent: names it alone" \
  "$(is "$(contains "$out" 'missing its row list .*shard-1.ran.jsonl$')$(errors)" true1)"

echo "case: a printed count that cannot be read: absent, empty or not a whole number"
for count in absent '' 3x; do
  outputs shard-1 "$count" report-shard-1.zip
  drive shard-1
  check "'$count': fails" "$(is "$status" 1)"
  check "'$count': cannot read its own count back" \
    "$(contains "$out" "^::error::leg shard-1 cannot read its own count back from $(count_file shard-1)$")"
  check "'$count': compares no counts" "$(is "$(contains "$out" 'printed')" false)"
done

echo "case: a blob report that is not a zip"
outputs shard-1 3 report-shard-1.zip
echo "not a zip" > "$o/blob-report/report-shard-1.zip"
drive shard-1
check "fails" "$(is "$status" 1)"
check "names the blob it cannot read" \
  "$(contains "$out" "^::error::leg shard-1 cannot read its blob report $(blob_file shard-1)$")"
check "and no other fault" "$(is "$(errors)" 1)"

echo "case: every fault is looked for: a shard target's outputs that hold nothing"
outputs shard-1 absent absent
rm "$o/rows/shard-1.selection.jsonl" "$o/rows/shard-1.ran.jsonl"
drive shard-1
check "fails" "$(is "$status" 1)"
check "names the blob report, the two lists and the count" "$(is "$(errors)" 4)"

echo "case: a leg name that is neither shard-<n> nor alone-<project>"
outputs shard-1 3 report-shard-1.zip
drive shard
check "fails" "$(is "$status" 1)"
check "says what it takes" "$(contains "$out" '^::error::dispatch-browser-own-check.sh takes .* <leg>')"

summary "dispatch-browser-own-check.sh"
