#!/usr/bin/env bash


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
node=${NODE_NAME:-}
for field in name hostname; do
  [[ -n "$node" ]] && break
  node=$(curl -fsS --max-time 2 -H 'Metadata-Flavor: Google' \
    "http://metadata.google.internal/computeMetadata/v1/instance/$field" 2>/dev/null)
  node=${node%%.*}
done
pod=${PROOF_POD_NAME:-$(hostname 2>/dev/null)}
quoted() { if [[ -n "$1" ]]; then printf '"%s"' "$1"; else echo null; fi; }
printf '{"commit":"%s","runnerClass":%s,"image":%s,"gvisor":%s,"cpus":%s,"node":%s,"pod":%s}\n' \
  "$commit" "$(quoted "${RUNNER_CLASS:-}")" "$(quoted "${RUNNER_IMAGE:-}")" "$gvisor" "$(nproc)" \
  "$(quoted "$node")" "$(quoted "$pod")" >"$out/head.json"

if ! bash e2e/acceptance/browser-stack.sh "$out/browser-stack.env" >"$out/browser-stack.log" 2>&1; then
  tail -c 3000 "$out/browser-stack.log"
  exit 2
fi
# shellcheck disable=SC1091 # the file browser-stack.sh just wrote, under the run's own OUT
. "$out/browser-stack.env"

{ bun run build:contracts &&
  NODE_OPTIONS="${NODE_OPTIONS:+$NODE_OPTIONS }--max-old-space-size=6144" bun run build:web; } >"$out/build.log" 2>&1 || {
  tail -c 3000 "$out/build.log"
  exit 2
}
export DISPATCH_E2E_PROCESSES=2
export INBOX_OPEN_PRESS_OUT="$out" INBOX_OPEN_PRESS_MODE="$mode" INBOX_OPEN_PRESS_PROBE="${PROBE:-off}"
export INBOX_OPEN_PRESS_SAMPLES="${SAMPLES:-20}" INBOX_OPEN_PRESS_SEED="${SEED:-production}"
export INBOX_OPEN_PRESS_KINDS="${KINDS:-}" INBOX_OPEN_PRESS_LAYOUTS="${LAYOUTS:-}"
if [[ "${PG_DIAG:-}" == 1 ]]; then
  export DISPATCH_E2E_PG_DIAG="$out/postgres"
fi
bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 \
  --reporter=line e2e/inbox-open-press.multiprocess.e2e.ts >"$out/playwright.log" 2>"$out/server.log"
status=$?
tail -n 60 "$out/playwright.log"
if [[ ! -s "$out/run.json" ]]; then
  echo "the spec wrote no run.json: it did not finish its presses" >&2
  exit 1
fi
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
cat "$out/report.err"
cat "$out/report.md"
if [[ $status -ne 0 ]]; then
  exit 1
fi
exit "$verdict"
