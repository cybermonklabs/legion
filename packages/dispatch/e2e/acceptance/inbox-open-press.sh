#!/usr/bin/env bash
# The driver of the check c-open: records the Inbox open press of each kind of row
# (e2e/inbox-open-press.multiprocess.e2e.ts) over the seed of e2e/inbox-open-press-seed.ts and
# judges it (e2e/acceptance/inbox-open-press-report.ts); or, with MODE=production, reads
# production's Inbox open presses through the expert-path reader
# (scripts/expert-path/expert-path-timing.ts) for the repair that INBOX_REPAIR's manifest names.
#
# Run from packages/dispatch, after `bun install` at the repository root, where Go, Bun,
# Playwright's Chromium and PostgreSQL 18 are installed: it runs in a build Job, never in an issue
# pod.
# e2e/acceptance/inbox-open-press.md says how to run it, what each mode records and what the report
# judges.
#
#   OUT=<directory> [MODE=gate|profile] [PROBE=off|insertion] [SAMPLES=20] [KINDS=<kind>,<kind>]
#     [LAYOUTS=desktop,intermediate,phone] [SEED=production|small] [PG_DIAG=1] [REPORT=on|off]
#     [RUNNER_CLASS=<class>] [RUNNER_IMAGE=<image>] bash e2e/acceptance/inbox-open-press.sh
#   OUT=<directory> MODE=production INBOX_REPAIR=<manifest> \
#     bash e2e/acceptance/inbox-open-press.sh -- <reader arguments>
#
# gate and profile build the web app, run the spec on one worker in Chromium against a stack of two
# Dispatch processes of its own, with the stack's output in $OUT/server.log, and write
# $OUT/report.md and $OUT/report.json, which name beside the verdict the node the run ran on and
# the node's and the run's own disk and processor pressure over the timed presses. In a Job that
# timing-job-launch.sh launched, run.json and report.md's first line also hold the Job's placement
# (timing-placement.sh): its node, CPU request, machine type, processor model, timing label, side
# and built commit. Exit 0 when every gate passed, 1 when a gate or the spec failed, 2 when the
# build failed, 3 when no gate failed but a percentile gate was not decided (the small seed, or
# fewer presses than the check counts), which is never a pass. PG_DIAG=1 also keeps
# the stack's Postgres log, with its lock waits, its statements of 100 ms or more, its autovacuums
# and its checkpoints, and its activity sampled every 20 ms, in $OUT/postgres
# (DISPATCH_E2E_PG_DIAG, e2e/harness-postgres.ts), whatever the run's outcome; no gate reads them.
# PROBE=insertion, in either mode, adds the recorder's insertion probe and nothing else, and the
# report then takes each press's time from it (the base's gates and the eligibility control);
# the candidate's gates run with it off, the default. It tags the elements of the build that
# TIMING_SIDE names (candidate or base), which timing-job-launch.sh exports, and refuses to run
# without it.
#
# REPORT=off records the presses and writes no report: the run exits 0 only when the spec passed
# and every press of SAMPLES x two sequences x KINDS x LAYOUTS wrote its record, and 1 otherwise.
# It is the default where TIMING_SIDE is base, since the judge is the head's code for both builds
# and a base build's tree does not carry it: the head's report, run from the head's tree, judges
# the base run's out directory afterwards.
#
# production runs the reader with `--inbox-repair "$INBOX_REPAIR"` and the arguments after `--`,
# as packages/dispatch/README.md ("Expert-path timing report") runs it, keeps its record in
# $OUT/production.md, and prints its two cohort verdicts, its speed condition and its Inbox open
# rows. Exit 0 when the speed condition passed, 1 when it missed, 3 when it is unknown or pending,
# and 2 when the reader refused its input or its reads.
set -uo pipefail
out=${OUT:?OUT names the directory the run writes}
mode=${MODE:-gate}
mkdir -p "$out"
out=$(cd "$out" && pwd)

if [[ "$mode" == production ]]; then
  repair=${INBOX_REPAIR:?INBOX_REPAIR names the repair manifest the reader judges}
  [[ "${1:-}" == -- ]] && shift
  if ! bun scripts/expert-path/expert-path-timing.ts --inbox-repair "$repair" "$@" \
    >"$out/production.md" 2>"$out/production.err"; then
    tail -c 3000 "$out/production.err"
    exit 2
  fi
  grep -E '^Inbox open (configured|all) verdict:|^Inbox open speed condition:' "$out/production.md"
  awk -F'|' '/^\| Step \|/ || /^\| --- \|/ { if (!shown[$0]++) print; next } $2 == " Inbox open row " { print }' \
    "$out/production.md"
  case "$(grep -m1 -oE '^Inbox open speed condition: [a-z]+\.$' "$out/production.md")" in
    "Inbox open speed condition: pass.") exit 0 ;;
    "Inbox open speed condition: miss.") exit 1 ;;
    *) exit 3 ;;
  esac
fi
if [[ "$mode" != gate && "$mode" != profile ]]; then
  echo "MODE $mode is not gate, profile or production" >&2
  exit 2
fi

commit=$(git rev-parse HEAD 2>/dev/null || echo unknown)
gvisor=false
grep -qi gvisor /proc/version 2>/dev/null && gvisor=true
# The node the run's pod runs on: NODE_NAME where the Job hands it down, else the instance the
# GCE metadata server names, whose name a GKE node takes, or the first label of its host name.
node=${NODE_NAME:-}
for field in name hostname; do
  [[ -n "$node" ]] && break
  node=$(curl -fsS --max-time 2 -H 'Metadata-Flavor: Google' \
    "http://metadata.google.internal/computeMetadata/v1/instance/$field" 2>/dev/null)
  node=${node%%.*}
done
# The pod's own name, its host name, which the remote-test runner's log places on a node.
pod=${PROOF_POD_NAME:-$(hostname 2>/dev/null)}
quoted() { if [[ -n "$1" ]]; then printf '"%s"' "$1"; else echo null; fi; }
printf '{"commit":"%s","runnerClass":%s,"image":%s,"gvisor":%s,"cpus":%s,"node":%s,"pod":%s}\n' \
  "$commit" "$(quoted "${RUNNER_CLASS:-}")" "$(quoted "${RUNNER_IMAGE:-}")" "$gvisor" "$(nproc)" \
  "$(quoted "$node")" "$(quoted "$pod")" >"$out/head.json"

# The web bundle's build runs out of node's default heap in a build Job; the larger heap is the
# build's alone, so no timed process runs with it.
{ bun run build:contracts &&
  NODE_OPTIONS="${NODE_OPTIONS:+$NODE_OPTIONS }--max-old-space-size=6144" bun run build:web; } >"$out/build.log" 2>&1 || {
  tail -c 3000 "$out/build.log"
  exit 2
}
if [[ -z "${DISPATCH_E2E_PG_BIN:-}" && -d /usr/lib/postgresql/18/bin ]]; then
  export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
fi
export DISPATCH_E2E_PROCESSES=2
export INBOX_OPEN_PRESS_OUT="$out" INBOX_OPEN_PRESS_MODE="$mode" INBOX_OPEN_PRESS_PROBE="${PROBE:-off}"
export INBOX_OPEN_PRESS_SAMPLES="${SAMPLES:-20}" INBOX_OPEN_PRESS_SEED="${SEED:-production}"
export INBOX_OPEN_PRESS_KINDS="${KINDS:-}" INBOX_OPEN_PRESS_LAYOUTS="${LAYOUTS:-}"
if [[ "${PG_DIAG:-}" == 1 ]]; then
  export DISPATCH_E2E_PG_DIAG="$out/postgres"
fi
# One worker: the stack's own output, its access log among it, goes to this process's stderr.
bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 \
  --reporter=line e2e/inbox-open-press.multiprocess.e2e.ts >"$out/playwright.log" 2>"$out/server.log"
status=$?
tail -n 60 "$out/playwright.log"
if [[ ! -s "$out/run.json" ]]; then
  echo "the spec wrote no run.json: it did not finish its presses" >&2
  exit 1
fi
# A Job that timing-job-launch.sh launched records its placement, its node and CPU request among
# it, in run.json and on report.md's first line.
placement=$(bash e2e/acceptance/timing-placement.sh end "$out/run.json") ||
  echo "the run's placement was not written into run.json" >&2
report=${REPORT:-$([[ ${TIMING_SIDE:-} == base ]] && echo off || echo on)}
if [[ $report == off ]]; then
  want=$(jq '.samples * 2 * (.kinds | length) * (.layouts | length)' "$out/run.json")
  got=$(find "$out" -mindepth 3 -maxdepth 3 -regextype posix-extended -regex '.*/(first|repeated)-[0-9]+\.json' | wc -l)
  echo "presses recorded: $got of $want (REPORT=off: the head's report judges this run)"
  [[ $status -eq 0 && $got -eq $want ]] && exit 0
  exit 1
fi
if [[ -n $placement ]]; then printf '%s\n\n' "$placement"; fi >"$out/report.md"
bun e2e/acceptance/inbox-open-press-report.ts "$out" web/dist >>"$out/report.md" 2>"$out/report.err"
verdict=$?
tail -c 3000 "$out/report.err"
cat "$out/report.md"
if [[ $status -ne 0 ]]; then
  exit 1
fi
exit "$verdict"
