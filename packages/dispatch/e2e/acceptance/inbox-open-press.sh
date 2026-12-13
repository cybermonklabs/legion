#!/usr/bin/env bash
# The driver of the check c-open: records the Inbox open press of each kind of row
# (e2e/inbox-open-press.multiprocess.e2e.ts) over the seed of e2e/inbox-open-press-seed.ts and
# judges it (e2e/acceptance/inbox-open-press-report.ts); or, with MODE=production, reads
# production's Inbox open rows through the expert-path reader
# (scripts/expert-path/expert-path-timing.ts).
#
# Run from packages/dispatch, after `bun install` at the repository root, where Go, Bun,
# Playwright's Chromium and PostgreSQL 18 are installed: it runs in a build Job, never in an issue
# pod.
#
#   OUT=<directory> [MODE=gate|profile] [SAMPLES=20] [KINDS=<kind>,<kind>]
#     [LAYOUTS=desktop,intermediate,phone] [SEED=production|small]
#     [RUNNER_CLASS=<class>] [RUNNER_IMAGE=<image>] bash e2e/acceptance/inbox-open-press.sh
#   OUT=<directory> MODE=production bash e2e/acceptance/inbox-open-press.sh -- <reader arguments>
#
# gate and profile build the web app, run the spec on one worker in Chromium against a stack of two
# Dispatch processes of its own, with the stack's output in $OUT/server.log, and write
# $OUT/report.md and $OUT/report.json. Exit 0 when every gate passed, 1 when a gate or the spec
# failed, 2 when the build failed, 3 when no gate failed but a percentile gate was not decided (the
# small seed, or fewer presses than the check counts), which is never a pass.
#
# production runs the reader with the arguments after `--`, as packages/dispatch/README.md
# ("Expert-path timing report") runs it, keeps its record in $OUT/production.md, and prints its
# Inbox open rows. Exit 0 when the reader printed its record, 1 when it refused.
set -uo pipefail
out=${OUT:?OUT names the directory the run writes}
mode=${MODE:-gate}
mkdir -p "$out"
out=$(cd "$out" && pwd)

if [[ "$mode" == production ]]; then
  [[ "${1:-}" == -- ]] && shift
  if ! bun scripts/expert-path/expert-path-timing.ts "$@" >"$out/production.md" 2>"$out/production.err"; then
    tail -c 3000 "$out/production.err"
    exit 1
  fi
  awk -F'|' '/^\| Step \|/ || /^\| --- \|/ { if (!shown[$0]++) print; next } $2 == " Inbox open row " { print }' \
    "$out/production.md"
  exit 0
fi
if [[ "$mode" != gate && "$mode" != profile ]]; then
  echo "MODE $mode is not gate, profile or production" >&2
  exit 2
fi

commit=$(git rev-parse HEAD 2>/dev/null || echo unknown)
gvisor=false
grep -qi gvisor /proc/version 2>/dev/null && gvisor=true
printf '{"commit":"%s","runnerClass":%s,"image":%s,"gvisor":%s,"cpus":%s}\n' "$commit" \
  "$(if [[ -n "${RUNNER_CLASS:-}" ]]; then printf '"%s"' "$RUNNER_CLASS"; else echo null; fi)" \
  "$(if [[ -n "${RUNNER_IMAGE:-}" ]]; then printf '"%s"' "$RUNNER_IMAGE"; else echo null; fi)" \
  "$gvisor" "$(nproc)" >"$out/head.json"

{ bun run build:contracts && bun run build:web; } >"$out/build.log" 2>&1 || {
  tail -c 3000 "$out/build.log"
  exit 2
}
if [[ -z "${DISPATCH_E2E_PG_BIN:-}" && -d /usr/lib/postgresql/18/bin ]]; then
  export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
fi
export DISPATCH_E2E_PROCESSES=2
export INBOX_OPEN_PRESS_OUT="$out" INBOX_OPEN_PRESS_MODE="$mode"
export INBOX_OPEN_PRESS_SAMPLES="${SAMPLES:-20}" INBOX_OPEN_PRESS_SEED="${SEED:-production}"
export INBOX_OPEN_PRESS_KINDS="${KINDS:-}" INBOX_OPEN_PRESS_LAYOUTS="${LAYOUTS:-}"
# One worker: the stack's own output, its access log among it, goes to this process's stderr.
bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 \
  --reporter=line e2e/inbox-open-press.multiprocess.e2e.ts >"$out/playwright.log" 2>"$out/server.log"
status=$?
tail -n 60 "$out/playwright.log"
if [[ ! -s "$out/run.json" ]]; then
  echo "the spec wrote no run.json: it did not finish its presses" >&2
  exit 1
fi
bun e2e/acceptance/inbox-open-press-report.ts "$out" web/dist >"$out/report.md" 2>"$out/report.err"
verdict=$?
tail -c 3000 "$out/report.err"
cat "$out/report.md"
if [[ $status -ne 0 ]]; then
  exit 1
fi
exit "$verdict"
