#!/usr/bin/env bash
set -euo pipefail

if [[ -n "${DISPATCH_E2E_PG_IMAGE:-}" && "${1:-}" != two-builds ]]; then
  echo "e2e/multiprocess-run.sh: DISPATCH_E2E_PG_IMAGE is only supported for two-builds; layout archives require DISPATCH_E2E_PG_BIN or the Bazel tool (PGBIN)" >&2
  exit 2
fi
if [[ -z "${DISPATCH_E2E_PG_IMAGE:-}" && -z "${DISPATCH_E2E_PG_BIN:-}" ]]; then
  if [[ -z "${PGBIN:-}" ]]; then
    echo "e2e/multiprocess-run.sh: set DISPATCH_E2E_PG_BIN or run with the Bazel tool (PGBIN); two-builds also accepts DISPATCH_E2E_PG_IMAGE" >&2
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
    [[ $# == 2 && $2 =~ $shard_pattern ]] || exit 2
    export DISPATCH_E2E_DASHBOARD_SHARD=1
    export DISPATCH_E2E_PG_TEMPLATE="${TEST_SRCDIR:?}/${BUN_RUNNER_RUNFILE_ONLY_PG_TEMPLATE:?the target must declare the prebuilt PostgreSQL cluster}"
    exec bun run e2e:multiprocess:run -- \
      --project=chromium --output "$output" "$2"
    ;;
  disk-stall)
    [[ $# == 1 ]] || exit 2
    export DISPATCH_E2E_PG_TEMPLATE="${TEST_SRCDIR:?}/${BUN_RUNNER_RUNFILE_ONLY_PG_TEMPLATE:?the target must declare the prebuilt PostgreSQL cluster}"
    export DISPATCH_E2E_PG_STALL_DIR="$TEST_TMPDIR/pg-stall"
    export DISPATCH_E2E_PG_STALL_LIBRARY="${TEST_SRCDIR:?}/${BUN_RUNNER_RUNFILE_ONLY_PG_STALL_LIBRARY:?the target must declare the fsync stall library}"
    exec bun run e2e:multiprocess:run -- \
      --project=chromium --output "$output" e2e/read-marker-disk-stall.multiprocess.e2e.ts
    ;;
  define-recovery-committed-answer|define-recovery-single-loss)
    [[ $# == 1 ]] || exit 2
    export DISPATCH_E2E_PG_TEMPLATE="${TEST_SRCDIR:?}/${BUN_RUNNER_RUNFILE_ONLY_PG_TEMPLATE:?the target must declare the prebuilt PostgreSQL cluster}"
    committed='Define ends \(g\): another process returns the committed definition after SIGKILL$'
    filter=(--grep-invert "$committed|Define ends after 3 model processes stop\$")
    if [[ $1 == define-recovery-committed-answer ]]; then filter=(--grep "$committed"); fi
    exec bun run e2e:multiprocess:run -- \
      --project=chromium --output "$output" "${filter[@]}" e2e/define-lost-answer.multiprocess.e2e.ts
    ;;
  define-repeated-recovery)
    [[ $# == 1 ]] || exit 2
    export DISPATCH_E2E_PG_TEMPLATE="${TEST_SRCDIR:?}/${BUN_RUNNER_RUNFILE_ONLY_PG_TEMPLATE:?the target must declare the prebuilt PostgreSQL cluster}"
    exec bun run e2e:multiprocess:run -- \
      --project=chromium --output "$output" --grep 'Define ends after 3 model processes stop$' \
      e2e/define-lost-answer.multiprocess.e2e.ts
    ;;
  sign-in)
    [[ $# == 1 ]] || exit 2
    export DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_SIGNIN=oidc
    export DISPATCH_E2E_PG_TEMPLATE="${TEST_SRCDIR:?}/${BUN_RUNNER_RUNFILE_ONLY_PG_TEMPLATE:?the target must declare the prebuilt PostgreSQL cluster}"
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
  verified-github-ui|verified-github-events)
    [[ $# -gt 2 && $2 =~ $shard_pattern ]] || exit 2
    export DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_SIGNIN=oidc
    if [[ $1 == verified-github-events ]]; then
      export DISPATCH_E2E_GITHUB_EVENTS=1 DISPATCH_TEST_DELIVERY_SHORT_HOLDS=1
    fi
    export DISPATCH_E2E_PG_TEMPLATE="${TEST_SRCDIR:?}/${BUN_RUNNER_RUNFILE_ONLY_PG_TEMPLATE:?the target must declare the prebuilt PostgreSQL cluster}"
    shard=${2#--shard=}
    export DISPATCH_E2E_LEG_NAME=$1-shard-${shard%/*}
    export DISPATCH_E2E_LEG_ROWS_DIR=$TEST_UNDECLARED_OUTPUTS_DIR/rows
    mkdir -p "$DISPATCH_E2E_LEG_ROWS_DIR"
    bunx playwright test --config e2e/playwright.config.ts \
      --project=chromium --output "$output" "${@:2}"
    if [[ ! -s "$DISPATCH_E2E_LEG_ROWS_DIR/$DISPATCH_E2E_LEG_NAME.ran.jsonl" ]]; then
      echo "::error::$DISPATCH_E2E_LEG_NAME passed no case" >&2
      exit 1
    fi
    ;;
  *)
    echo 'usage: multiprocess-run.sh <dashboard --shard=N/M|disk-stall|define-recovery-committed-answer|define-recovery-single-loss|define-repeated-recovery|sign-in|two-builds (--grep|--grep-invert) PATTERN|verified-github-ui|verified-github-events --shard=N/M <spec>...>' >&2
    exit 2
    ;;
esac
