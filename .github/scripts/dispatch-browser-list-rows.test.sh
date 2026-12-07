#!/usr/bin/env bash
# Tests for .github/scripts/dispatch-browser-list-rows.sh, the row check of each Playwright run of
# the embedder, multiprocess and visual legs, over what real Playwright 1.64.1 printed: the list
# reporter's output of runs of one three-row selection, and that selection's `--list`
# (testdata/browser-list-rows/README.md says how each was made).
#
# Run from anywhere: .github/scripts/dispatch-browser-list-rows.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
fixtures="$script_dir/testdata/browser-list-rows"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

source "$script_dir/test-lib.sh"

# compare <run> <log> <listing> [<listing status>]: the check, the listing's status 0 where the
# call gives three arguments, with its output in $out and its exit in $status.
compare() {
  [ "$#" -ne 3 ] || set -- "$@" 0
  set +e
  out=$("$script_dir/dispatch-browser-list-rows.sh" "$@" 2>&1)
  status=$?
  set -e
}

echo "case: a run whose second row skipped itself while it ran"
compare embedder "$fixtures/skip.txt" "$fixtures/list.txt"
check "passes: the row that skipped itself was run" "$(is "$status" 0)"
check "prints both numbers and both files on one line" \
  "$(is "$out" "rows: embedder: the list reporter gave 3 rows a final result in $fixtures/skip.txt (2 passed, 0 flaky, 1 skipped, 0 failed); $fixtures/list.txt counts 3 in the selection")"

echo "case: a run whose every row failed on its first try and passed on its retry"
compare dashboard "$fixtures/flaky.txt" "$fixtures/list.txt"
check "passes: a retried row is one row, and a flaky row meets the floor" "$(is "$status" 0)"
check "counts the three rows flaky" "$(contains "$out" "^rows: dashboard: the list reporter gave 3 rows a final result in .* (0 passed, 3 flaky, 0 skipped, 0 failed);")"

echo "case: a run with a row that failed on both tries"
compare two-builds "$fixtures/failed.txt" "$fixtures/list.txt"
check "passes: the failed row is a row, and the run's own status is the suite's to keep" "$(is "$status" 0)"
check "counts it failed" "$(contains "$out" "(1 passed, 0 flaky, 1 skipped, 1 failed)")"

echo "case: a run whose command carried a filter the selection does not"
compare embedder "$fixtures/filtered.txt" "$fixtures/list.txt"
check "fails" "$(is "$status" 1)"
check "names both numbers and both files" \
  "$(is "$out" "::error::rows: embedder: the list reporter gave 2 rows a final result in $fixtures/filtered.txt (1 passed, 0 flaky, 1 skipped, 0 failed); $fixtures/list.txt counts 3 in the selection; they differ")"

echo "case: the same filter in the selection the leg declares, which its listing takes too"
compare embedder "$fixtures/filtered.txt" "$fixtures/list-filtered.txt"
check "passes" "$(is "$status" 0)"

echo "case: a run in which every row skipped itself, as the visual rows do with no seed"
compare visual "$fixtures/none.txt" "$fixtures/list.txt"
check "fails, though every row of the selection has a final result" "$(is "$status" 1)"
check "says no row passed or was flaky" \
  "$(is "$out" "::error::rows: visual: the list reporter gave 3 rows a final result in $fixtures/none.txt (0 passed, 0 flaky, 3 skipped, 0 failed); $fixtures/list.txt counts 3 in the selection; no row passed or was flaky")"

echo "case: a run printed in colour"
compare embedder "$fixtures/skip-colour.txt" "$fixtures/list.txt"
check "passes, its summary read through the colour" "$(is "$status" 0)"
check "counts as the plain run does" "$(contains "$out" "(2 passed, 0 flaky, 1 skipped, 0 failed)")"

echo "case: a listing that holds no count"
compare embedder "$fixtures/skip.txt" "$fixtures/skip.txt"
check "fails" "$(is "$status" 1)"
check "names the listing" "$(contains "$out" "^::error::rows: embedder: .*; $fixtures/skip.txt holds no 'Total: N tests' line")"
compare embedder "$fixtures/skip.txt" "$work/no-such-listing.txt"
check "and a listing that is not there fails by the same line" \
  "$(contains "$out" "^::error::rows: embedder: .*; $work/no-such-listing.txt holds no 'Total: N tests' line")"

echo "case: a listing that printed the selection's count and then failed"
compare embedder "$fixtures/skip.txt" "$fixtures/list.txt" 1
check "fails, though the count it printed matches the run's rows" "$(is "$status" 1)"
check "names the listing and its status" "$(contains "$out" "^::error::rows: embedder: .*; the --list that wrote $fixtures/list.txt exited 1")"

echo "case: a run that printed no summary"
: > "$work/empty.txt"
compare sign-in "$work/empty.txt" "$fixtures/list.txt"
check "fails" "$(is "$status" 1)"
check "counts no row" "$(contains "$out" "gave 0 rows a final result .*; they differ$")"

echo "case: two arguments, or a listing status that is no number"
compare embedder "$fixtures/skip.txt"
check "two are refused" "$(is "$status" 2)"
compare embedder "$fixtures/skip.txt" "$fixtures/list.txt" x
check "a status that is no number is refused" "$(is "$status" 2)"

summary "dispatch-browser-list-rows.sh"
