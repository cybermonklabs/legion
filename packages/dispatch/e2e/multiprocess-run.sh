#!/usr/bin/env bash
set -euo pipefail

timeout_ledger() {
  case ${TEST_TARGET:-} in
    *//packages/dispatch:e2e_multiprocess_dashboard_5 | *//packages/dispatch:e2e_multiprocess_two_builds_3) ;;
    *) return 0 ;;
  esac
  local up rest line
  read -r up rest </proc/uptime || return 0
  printf -v line '{"up":"%s","wall":"%s","pid":%s,"phase":"multiprocess-run","event":"%s"}' \
    "$up" "${EPOCHREALTIME:-}" "$$" "$1"
  printf 'timeout-ledger %s\n' "$line" >&2 || :
  [ -z "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ] ||
    printf '%s\n' "$line" >>"$TEST_UNDECLARED_OUTPUTS_DIR/timeout-ledger.jsonl" || :
}

if [[ -z "${DISPATCH_E2E_PG_IMAGE:-}" && -z "${DISPATCH_E2E_PG_BIN:-}" ]]; then
  if [[ -z "${PGBIN:-}" ]]; then
    echo "e2e/multiprocess-run.sh: set DISPATCH_E2E_PG_IMAGE or DISPATCH_E2E_PG_BIN, or run with the Bazel tool (PGBIN)" >&2
    exit 2
  fi
  for program in initdb pg_ctl psql pg_dump pg_restore; do
    if [[ ! -f "$PGBIN/$program" || ! -x "$PGBIN/$program" ]]; then
      echo "e2e/multiprocess-run.sh: declared PostgreSQL executable is missing or not executable: $PGBIN/$program" >&2
      exit 2
    fi
  done
  export DISPATCH_E2E_PG_BIN=$PGBIN
fi

: "${TEST_TMPDIR:?Bazel must supply a scratch directory}"
: "${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must supply a test output directory}"
output=$TEST_UNDECLARED_OUTPUTS_DIR/test-results
shard_pattern='^--shard=[1-9][0-9]*/[1-9][0-9]*$'

case "${1:-}" in
  dashboard)
    [[ $# == 2 && $2 =~ $shard_pattern ]] || exit 2
    export DISPATCH_E2E_PG_STALL_DIR="$TEST_TMPDIR/pg-stall"
    export DISPATCH_E2E_DASHBOARD_SHARD=1
    timeout_ledger playwright-exec
    exec bun run e2e:multiprocess:run -- \
      --project=chromium --output "$output" "$2"
    ;;
  define-recovery|define-repeated-recovery)
    [[ $# == 1 ]] || exit 2
    filter=--grep-invert
    if [[ $1 == define-repeated-recovery ]]; then filter=--grep; fi
    exec bun run e2e:multiprocess:run -- \
      --project=chromium --output "$output" "$filter" 'Define ends after 3 model processes stop$' \
      e2e/define-lost-answer.multiprocess.e2e.ts
    ;;
  sign-in)
    [[ $# == 1 ]] || exit 2
    export DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_SIGNIN=oidc
    export NODE_OPTIONS="${NODE_OPTIONS:+$NODE_OPTIONS }--require \"$PWD/e2e/tools/module-timing-preload.cjs\""
    exec bunx playwright test --config e2e/playwright.config.ts \
      --project=chromium --output "$output" e2e/signin.multiprocess.e2e.ts
    ;;
  two-builds)
    [[ $# == 2 && $2 =~ $shard_pattern ]] || exit 2
    : "${TEST_SRCDIR:?}" "${BUN_RUNNER_RUNFILE_ONLY_PREVIOUS_RELEASE:?the target must declare the earlier Dispatch release}"
    previous="$TEST_SRCDIR/$BUN_RUNNER_RUNFILE_ONLY_PREVIOUS_RELEASE"
    [[ -d "$previous/web" && -f "$previous/COMMIT" ]] ||
      { echo "multiprocess-run: $previous holds no web directory beside a COMMIT file" >&2; exit 2; }
    timeout_ledger retention-start
    bun e2e/tools/retention-pair.ts --a "${DISPATCH_E2E_WEB_DIST:?}" --b "$previous/web" \
      --out "$TEST_TMPDIR/dispatch-retention" --declared-only
    timeout_ledger retention-end
    export DISPATCH_E2E_WEB_DIST_B="$previous/web"
    export DISPATCH_E2E_MODELS=fake
    timeout_ledger playwright-exec
    exec bun run e2e:multiprocess:run -- \
      --project=chromium --output "$output" "$2" e2e/two-builds.multiprocess.e2e.ts
    ;;
  *)
    echo 'usage: multiprocess-run.sh <dashboard --shard=N/M|define-recovery|define-repeated-recovery|sign-in|two-builds --shard=N/M>' >&2
    exit 2
    ;;
esac
