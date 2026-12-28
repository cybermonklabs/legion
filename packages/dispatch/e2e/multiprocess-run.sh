#!/usr/bin/env bash
set -euo pipefail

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
export DISPATCH_E2E_CHROMIUM_NETLINK="${TEST_SRCDIR:?}/${BUN_RUNNER_RUNFILE_ONLY_CHROMIUM_NETLINK:?the target must declare the library Chromium preloads}"

: "${TEST_TMPDIR:?Bazel must supply a scratch directory}"
: "${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must supply a test output directory}"
output=$TEST_UNDECLARED_OUTPUTS_DIR/test-results
shard_pattern='^--shard=[1-9][0-9]*/[1-9][0-9]*$'

case "${1:-}" in
  dashboard)
    [[ $# == 3 && $2 =~ $shard_pattern && -n $3 ]] || exit 2
    export DISPATCH_E2E_DASHBOARD_SHARD=1
    exec bun run e2e:multiprocess:run -- \
      --project=chromium --output "$output" "$2" --grep-invert "$3"
    ;;
  dashboard-case)
    [[ $# == 2 && -n $2 ]] || exit 2
    exec bun run e2e:multiprocess:run -- \
      --project=chromium --output "$output" --grep "$2" e2e/cross-build.multiprocess.e2e.ts
    ;;
  disk-stall)
    [[ $# == 1 ]] || exit 2
    export DISPATCH_E2E_PG_STALL_DIR="$TEST_TMPDIR/pg-stall"
    exec bun run e2e:multiprocess:run -- \
      --project=chromium --output "$output" e2e/read-marker-disk-stall.multiprocess.e2e.ts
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
    [[ $# == 3 && ($2 == --grep || $2 == --grep-invert) && -n $3 ]] || exit 2
    printf 'startup phase %s web release launcher entered\n' "$EPOCHREALTIME" >&2
    : "${TEST_SRCDIR:?}" "${BUN_RUNNER_RUNFILE_ONLY_PREVIOUS_RELEASE:?the target must declare the earlier Dispatch release}"
    previous="$TEST_SRCDIR/$BUN_RUNNER_RUNFILE_ONLY_PREVIOUS_RELEASE"
    [[ -d "$previous/web" && -f "$previous/COMMIT" ]] ||
      { echo "multiprocess-run: $previous holds no web directory beside a COMMIT file" >&2; exit 2; }
    bun e2e/tools/retention-pair.ts --a "${DISPATCH_E2E_WEB_DIST:?}" --b "$previous/web" \
      --out "$TEST_TMPDIR/dispatch-retention" --declared-only
    printf 'startup phase %s declared asset retention verified\n' "$EPOCHREALTIME" >&2
    export DISPATCH_E2E_WEB_DIST_B="$previous/web"
    source e2e/tools/dispatch-release-chromium.sh
    export DISPATCH_E2E_MODELS=fake
    export DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_EMBEDDER=1 DISPATCH_E2E_SUPERVISED_STACK=web
    export NODE_OPTIONS="${NODE_OPTIONS:+$NODE_OPTIONS }--require \"$PWD/e2e/tools/module-timing-preload.cjs\""
    exec bun e2e/cross-build-driver.ts --config e2e/playwright.config.ts \
      --project=chromium --output "$output" "$2" "$3" e2e/two-builds.multiprocess.e2e.ts
    ;;
  *)
    echo 'usage: multiprocess-run.sh <dashboard --shard=N/M EXCLUDED_PATTERN|dashboard-case PATTERN|disk-stall|define-recovery|define-repeated-recovery|sign-in|two-builds (--grep|--grep-invert) PATTERN>' >&2
    exit 2
    ;;
esac
