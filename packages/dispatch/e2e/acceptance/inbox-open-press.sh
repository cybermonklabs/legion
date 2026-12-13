#!/usr/bin/env bash
# Records the Inbox open press of each kind of row (e2e/inbox-open-press.e2e.ts) over the seed of
# e2e/inbox-open-press-seed.ts and prints its report (e2e/acceptance/inbox-open-press-report.ts).
#
# Run from packages/dispatch, after `bun install` at the repository root, where Go, Bun,
# Playwright's Chromium and PostgreSQL 18 are installed: it runs in a build Job, never in an issue
# pod.
#
#   OUT=<directory> [SAMPLES=6] [KINDS=<kind>,<kind>] bash e2e/acceptance/inbox-open-press.sh
#
# It builds the web app, runs the spec on one worker in Chromium against a stack of its own, with
# the stack's access log in $OUT/server.log, and writes $OUT/report.md. Exit 0 when the spec ran,
# 1 when it failed, 2 when the build failed.
set -uo pipefail
out=${OUT:?OUT names the directory the run writes}
mkdir -p "$out"
out=$(cd "$out" && pwd)
{ bun run build:contracts && bun run build:web; } >"$out/build.log" 2>&1 || {
  tail -c 3000 "$out/build.log"
  exit 2
}
if [[ -z "${DISPATCH_E2E_PG_BIN:-}" && -d /usr/lib/postgresql/18/bin ]]; then
  export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
fi
export INBOX_OPEN_PRESS_OUT="$out" INBOX_OPEN_PRESS_SAMPLES="${SAMPLES:-6}"
export INBOX_OPEN_PRESS_KINDS="${KINDS:-}"
# One worker: the stack's own output, its access log among it, goes to this process's stderr.
bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 \
  --reporter=line e2e/inbox-open-press.e2e.ts >"$out/playwright.log" 2>"$out/server.log"
status=$?
tail -n 60 "$out/playwright.log"
if [[ -s "$out/seed.json" ]]; then
  bun e2e/acceptance/inbox-open-press-report.ts "$out" web/dist >"$out/report.md" 2>"$out/report.err" ||
    tail -c 3000 "$out/report.err"
  cat "$out/report.md"
fi
exit "$status"
