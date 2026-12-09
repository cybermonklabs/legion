#!/usr/bin/env bash
# The row check of one Playwright run of the embedder, ask-card, multiprocess or visual leg of
# the Dispatch browser suite: the rows the list reporter gave a final result, set against the count that
# `playwright test --list` prints for the selection the leg declares.
#
#   .github/scripts/dispatch-browser-list-rows.sh <run> <log> <listing> <listing status>
#
# dispatch-browser-package-suite.sh, dispatch-browser-multiprocess-suite.sh and
# dispatch-browser-visual-suite.sh run it after each Playwright run. <run> names the run in the
# line it prints. <log> is what the run printed, the list reporter among it. <listing> is what
# `--list --reporter=list` printed for the selection the leg declares, which the run took too, and
# never the run's own command line, so a filter on the run's command alone leaves rows the listing
# counts and the run does not report. <listing status> is the exit status of that `--list`.
#
# A row has a final result where the list reporter's summary counts it passed, flaky, skipped or
# failed: a row that skipped itself while it ran was run, and a retried row is one row. It ends 1
# where the listing exited other than 0, whatever count it printed before it failed, where those
# rows are not the listing's count, where the listing holds no count, or where no row passed or
# was flaky, which is a run whose every row skipped itself, as visual.e2e.ts's rows do with no
# DISPATCH_E2E_VISUAL_SEED, else 0. It prints one line with both numbers and both files, so the
# leg's test.log keeps the proof
# (.github/ci-notes/dispatch-browser.md#why-the-embedder-multiprocess-and-visual-legs-count-their-rows-against-their-listing).
set -euo pipefail

[ "$#" -eq 4 ] && [[ $4 =~ ^[0-9]+$ ]] || {
  echo "::error::dispatch-browser-list-rows.sh takes the run's name, its log, its listing and the" \
    "listing's exit status: .github/scripts/dispatch-browser-list-rows.sh <run> <log> <listing>" \
    "<listing status>. It was given: $*" >&2
  exit 2
}
run=$1
log=$2
listing=$3
listing_status=$4

# The summary's lines, `  2 passed (918ms)`, `  1 flaky`, `  1 skipped` and `  1 failed`, each
# printed once at the end of a run and only where its count is not 0; the last of each is the
# summary's, should a row print a line of that shape before it. Colour is taken off first, for a
# run that FORCE_COLOR colours.
read -r passed flaky skipped failed < <(sed 's/\x1b\[[0-9;]*m//g' "$log" | awk '
  /^  [0-9]+ (passed|flaky|skipped|failed)( \(.*\))?$/ { count[$2] = $1 }
  END { printf "%d %d %d %d\n", count["passed"], count["flaky"], count["skipped"], count["failed"] }')
reported=$((passed + flaky + skipped + failed))
listed=$(sed -n 's/^Total: \([0-9][0-9]*\) tests\? in .*/\1/p' "$listing" | tail -n 1) || listed=
results="the list reporter gave $reported rows a final result in $log ($passed passed, $flaky flaky, $skipped skipped, $failed failed)"
if [ "$listing_status" -ne 0 ]; then
  echo "::error::rows: $run: $results; the --list that wrote $listing exited $listing_status, so its count is no count of the selection"
  exit 1
fi
if [ -z "$listed" ]; then
  echo "::error::rows: $run: $results; $listing holds no 'Total: N tests' line, so the selection's count is unknown"
  exit 1
fi
if [ "$reported" -ne "$listed" ]; then
  echo "::error::rows: $run: $results; $listing counts $listed in the selection; they differ"
  exit 1
fi
if [ "$((passed + flaky))" -eq 0 ]; then
  echo "::error::rows: $run: $results; $listing counts $listed in the selection; no row passed or was flaky"
  exit 1
fi
echo "rows: $run: $results; $listing counts $listed in the selection"
