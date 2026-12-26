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

: "${TEST_TMPDIR:?Bazel must supply a scratch directory}"
: "${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must supply a test output directory}"
output=$TEST_UNDECLARED_OUTPUTS_DIR/test-results
shard_pattern='^--shard=[1-9][0-9]*/[1-9][0-9]*$'

case "${1:-}" in
  dashboard)
    [[ $# == 2 && $2 =~ $shard_pattern ]] || exit 2
    export DISPATCH_E2E_PG_TEMPLATE="${TEST_SRCDIR:?}/${BUN_RUNNER_RUNFILE_ONLY_PG_TEMPLATE:?the target must declare the empty PostgreSQL cluster}"
    export DISPATCH_E2E_PG_STALL_DIR="$TEST_TMPDIR/pg-stall"
    export DISPATCH_E2E_DASHBOARD_SHARD=1
    run=(bun run e2e:multiprocess:run -- --project=chromium --output "$output" "$2")
    ;;
  define-recovery|define-committed-answer|define-repeated-recovery)
    [[ $# == 1 ]] || exit 2
    committed='Define ends \(g\): '
    repeated='Define ends after 3 model processes stop$'
    case "$1" in
      define-recovery) select=(--grep-invert "$committed|$repeated") ;;
      define-committed-answer) select=(--grep "$committed") ;;
      define-repeated-recovery) select=(--grep "$repeated") ;;
    esac
    run=(bun run e2e:multiprocess:run -- --project=chromium --output "$output" "${select[@]}"
      e2e/define-lost-answer.multiprocess.e2e.ts)
    ;;
  sign-in)
    [[ $# == 1 ]] || exit 2
    export DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_SIGNIN=oidc
    export NODE_OPTIONS="${NODE_OPTIONS:+$NODE_OPTIONS }--require \"$PWD/e2e/tools/module-timing-preload.cjs\""
    run=(bunx playwright test --config e2e/playwright.config.ts --project=chromium --output "$output"
      e2e/signin.multiprocess.e2e.ts)
    ;;
  two-builds)
    [[ $# == 2 && $2 =~ $shard_pattern ]] || exit 2
    : "${TEST_SRCDIR:?}" "${BUN_RUNNER_RUNFILE_ONLY_PREVIOUS_RELEASE:?the target must declare the earlier Dispatch release}"
    previous="$TEST_SRCDIR/$BUN_RUNNER_RUNFILE_ONLY_PREVIOUS_RELEASE"
    [[ -d "$previous/web" && -f "$previous/COMMIT" ]] ||
      { echo "multiprocess-run: $previous holds no web directory beside a COMMIT file" >&2; exit 2; }
    bun e2e/tools/retention-pair.ts --a "${DISPATCH_E2E_WEB_DIST:?}" --b "$previous/web" \
      --out "$TEST_TMPDIR/dispatch-retention" --declared-only
    export DISPATCH_E2E_WEB_DIST_B="$previous/web"
    export DISPATCH_E2E_MODELS=fake
    run=(bun run e2e:multiprocess:run -- --project=chromium --output "$output" "$2"
      e2e/two-builds.multiprocess.e2e.ts)
    ;;
  *)
    echo 'usage: multiprocess-run.sh <dashboard --shard=N/M|define-recovery|define-committed-answer|define-repeated-recovery|sign-in|two-builds --shard=N/M>' >&2
    exit 2
    ;;
esac

if [[ $(stat -f -c %T -- "${TMPDIR:?}") == tmpfs ]]; then
  echo "e2e/multiprocess-run.sh: this test's scratch files are in memory, in $TMPDIR"
  exec "${run[@]}"
fi
need_mib=1280
memory=$(bun -e "import { memoryRoot } from '@legion/test-fixtures/memory-root'; console.log(memoryRoot({ need: $need_mib * 2 ** 20 }))")
if [[ $memory == "$TMPDIR" ]]; then
  echo "e2e/multiprocess-run.sh: /dev/shm is no writable tmpfs with $need_mib MiB free here, so this test's scratch files stay in $TMPDIR, where a stalled disk can hold them" >&2
  exec "${run[@]}"
fi
scratch=$(mktemp -d "$memory/dispatch-e2e.XXXXXX")
echo "e2e/multiprocess-run.sh: this test's scratch files are in memory, in $scratch"
trap '' TERM INT HUP
status=0
TMPDIR=$scratch PWTEST_CACHE_DIR=$scratch/playwright-transform-cache \
  env --default-signal=TERM,INT,HUP "${run[@]}" || status=$?
for ((tenths = 0; tenths < 100; tenths++)); do
  compgen -G "$scratch/dispatch-e2e-reaper-*" >/dev/null || break
  sleep 0.1
done
rm -rf -- "$scratch"
exit "$status"
