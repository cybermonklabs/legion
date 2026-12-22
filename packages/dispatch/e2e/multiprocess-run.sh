#!/usr/bin/env bash
# Each e2e_multiprocess suite member runs one Playwright invocation with its own PostgreSQL
# and two Dispatch processes. Only two-builds reads the pinned release from runfiles.
# Each member writes traces to its own undeclared outputs and scratch files to TEST_TMPDIR.
set -euo pipefail

usage() {
  echo 'usage: multiprocess-run.sh {two-builds --project=chromium <previous-release>|dashboard --project=chromium --shard=N/M|sign-in --project=chromium}' >&2
  exit 2
}

[[ ${2:-} == --project=chromium ]] || usage
phase=$1
project=$2
shift 2

: "${TEST_TMPDIR:?e2e/multiprocess-run.sh keeps its retention pair and stall directory under TEST_TMPDIR, which Bazel sets}"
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
output=${TEST_UNDECLARED_OUTPUTS_DIR:+$TEST_UNDECLARED_OUTPUTS_DIR/test-results}
output=${output:-e2e/test-results/e2e_multiprocess}

case $phase in
  dashboard)
    [[ $# == 1 && $1 =~ ^--shard=([1-9][0-9]*)/[1-9][0-9]*$ ]] || usage
    export DISPATCH_E2E_PG_STALL_DIR="$TEST_TMPDIR/pg-stall"
    exec bun run e2e:multiprocess:run -- --output "$output/two-processes-${BASH_REMATCH[1]}" "$project" "$1"
    ;;
  sign-in)
    [[ $# == 0 ]] || usage
    DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_SIGNIN=oidc \
      NODE_OPTIONS="${NODE_OPTIONS:+$NODE_OPTIONS }--require \"$PWD/e2e/tools/module-timing-preload.cjs\"" \
      exec bunx playwright test --config e2e/playwright.config.ts --output "$output/sign-in" \
      "$project" e2e/signin.multiprocess.e2e.ts
    ;;
  two-builds) [[ $# == 1 ]] || usage ;;
  *) usage ;;
esac

case $1 in
  /*) previous=$1 ;;
  *)
    runfiles=${TEST_SRCDIR:-${RUNFILES_DIR:-}}
    [[ -n "$runfiles" ]] || { echo "e2e/multiprocess-run.sh: $1 is a runfiles path, and neither TEST_SRCDIR nor RUNFILES_DIR names the runfiles" >&2; exit 2; }
    previous=$runfiles/$1
    ;;
esac
[[ -d "$previous/web" && -f "$previous/COMMIT" ]] ||
  { echo "e2e/multiprocess-run.sh: $previous holds no web/ beside a COMMIT, so it is no build of build-dispatch-build.sh" >&2; exit 2; }

report=$TEST_TMPDIR/retention-pair.txt
set +o pipefail
bun e2e/tools/retention-pair.ts --a "${DISPATCH_E2E_WEB_DIST:-web/dist}" --b "$previous/web" \
  --out "$TEST_TMPDIR/dispatch-retention" | tee "$report"
status=${PIPESTATUS[0]}
set -o pipefail
if [[ "$status" -ne 0 ]]; then
  echo "e2e/multiprocess-run.sh: retention-pair.ts exited $status: could not pair the pinned previous release $(cat "$previous/COMMIT") with this tree's dashboard; see the report above" >&2
  exit "$status"
fi
DISPATCH_E2E_RETENTION_BUILD=$(tail -n 1 "$report")
export DISPATCH_E2E_RETENTION_BUILD

exec env -u DISPATCH_E2E_PG_STALL_DIR DISPATCH_E2E_WEB_DIST_B="$previous/web" \
  bun run e2e:multiprocess:run -- --output "$output/two-builds" "$project" two-builds.multiprocess
