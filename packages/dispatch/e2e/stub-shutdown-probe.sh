#!/usr/bin/env bash
# Proof only, not for merge: does the stub static server release its port when Playwright ends?
set -uo pipefail
cd "$(dirname "$0")/.."

probe=${1:-$(mktemp -d "${TMPDIR:-/tmp}/stub-shutdown.XXXXXX")}
mkdir -p "$probe"
spec=e2e/shell.stub.e2e.ts
export DISPATCH_E2E_STUB_ONLY=1

listening() {
  local port=$1
  curl -fsS --max-time 3 "http://127.0.0.1:$port/index.html" >/dev/null 2>&1
}

run_case() {
  local name=$1 signal=$2 target=$3
  local log=$probe/$name.log port= runner= shell= deadline
  : >"$log"
  setsid bash -c "exec bunx playwright test --config=e2e/playwright.config.ts --project=stub --workers=1 $spec >'$log' 2>&1" &
  shell=$!
  deadline=$((SECONDS + 120))
  while ((SECONDS < deadline)); do
    port=$(sed -n 's#.*stub static server: listening http://127\.0\.0\.1:\([0-9]*\)/.*#\1#p' "$log" | head -1)
    [ -n "$port" ] && break
    sleep 1
  done
  if [ -z "$port" ]; then
    printf 'PROBE %s: the server printed no address in 120 s\n' "$name"
    kill -KILL -- "-$shell" 2>/dev/null
    return
  fi
  runner=$(pgrep -s "$shell" -f 'playwright/lib/(cli|program)' | head -1)
  [ -n "$runner" ] || runner=$(pgrep -s "$shell" -f 'playwright' | head -1)
  listening "$port" || printf 'PROBE %s: port %s answered nothing before the signal\n' "$name" "$port"
  case $target in
    playwright) kill "-$signal" "$runner" 2>/dev/null ;;
    shell) kill "-$signal" "$shell" 2>/dev/null ;;
  esac
  sleep 3
  printf 'PROBE %s: signalled pid %s (%s), it is %s after SIG%s\n' "$name" "${runner:-$shell}" "$target" \
    "$(kill -0 "${runner:-$shell}" 2>/dev/null && echo alive || echo gone)" "$signal"
  if listening "$port"; then
    printf 'PROBE %s: SIG%s to the %s LEFT the server on %s serving\n' "$name" "$signal" "$target" "$port"
  else
    printf 'PROBE %s: SIG%s to the %s released port %s\n' "$name" "$signal" "$target" "$port"
  fi
  kill -KILL -- "-$shell" 2>/dev/null
  pkill -KILL -f 'stub/static-server.ts' 2>/dev/null
  sleep 1
}

run_case term-playwright TERM playwright
run_case kill-playwright KILL playwright
run_case kill-shell KILL shell
