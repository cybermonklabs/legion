#!/usr/bin/env bash
set -euo pipefail

printf 'startup phase %s cross-build launcher entered\n' "$EPOCHREALTIME" >&2

: "${TEST_SRCDIR:?}" "${BUN_RUNNER_RUNFILE_ONLY_PREVIOUS_RELEASE:?the target must declare the supported Dispatch B release}"
: "${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must supply a test output directory}"
: "${PGBIN:?the postgresql_server tool must supply PGBIN}"
if [[ ${DISPATCH_E2E_REUSE_SERVERS:-} == 1 || ${DISPATCH_E2E_LAYOUT_SHARD:-} == 1 ]]; then
  echo "cross-build-run: the previous Dispatch PostgreSQL archive requires starting a private stack" >&2
  exit 1
fi
dir="$TEST_SRCDIR/$BUN_RUNNER_RUNFILE_ONLY_PREVIOUS_RELEASE"
commit=$(<"$dir/COMMIT")
if [[ "$commit" != "${DISPATCH_E2E_EXPECTED_PREVIOUS_RELEASE:?the target must name its supported release commit}" ]]; then
  echo "cross-build-run: Dispatch B is $commit, expected $DISPATCH_E2E_EXPECTED_PREVIOUS_RELEASE" >&2
  exit 1
fi
export DISPATCH_PREVIOUS_BUILD="$dir"
export DISPATCH_E2E_PG_BIN="$PGBIN"
export DISPATCH_E2E_BINARY_B="$dir/envoy-dispatch"
export DISPATCH_E2E_WEB_DIST_B="$dir/web"
if [[ -n ${BUN_RUNNER_RUNFILE_ONLY_PAGE_V44:-}${BUN_RUNNER_RUNFILE_ONLY_PAGE_F0:-} ]]; then
  page="${DISPATCH_E2E_SELECTED_PAGE:-${DISPATCH_E2E_DEFAULT_PAGE:-v44}}"
  case "$page" in
    v44)
      page_input=${BUN_RUNNER_RUNFILE_ONLY_PAGE_V44:?the target must declare the v44 page}
      page_commit=${DISPATCH_E2E_PAGE_V44_COMMIT:?the target must name the v44 page commit}
      ;;
    f0)
      page_input=${BUN_RUNNER_RUNFILE_ONLY_PAGE_F0:?the target must declare the F0 page}
      page_commit=${DISPATCH_E2E_PAGE_F0_COMMIT:?the target must name the F0 page commit}
      ;;
    *) echo "cross-build-run: unknown earlier page $page" >&2; exit 1 ;;
  esac
  page_dir="$TEST_SRCDIR/$page_input"
  if [[ ! -s $page_dir/COMMIT || $(<"$page_dir/COMMIT") != "$page_commit" ||
    ! -s $page_dir/blocks.json || ! -s $page_dir/web/index.html ]]; then
    echo "cross-build-run: incomplete or incorrect $page page runfile" >&2
    exit 1
  fi
  export DISPATCH_E2E_WEB_DIST_B="$page_dir/web"
  printf 'cross-build-run: page %s from %s, Dispatch B server %s\n' "$page" "$page_commit" "$commit"
else
  printf 'cross-build-run: Dispatch B server and page %s\n' "$commit"
fi
sha256sum "$DISPATCH_E2E_BINARY_B" "$DISPATCH_E2E_WEB_DIST_B/index.html"
source e2e/tools/dispatch-release-chromium.sh
export DISPATCH_E2E_PREVIOUS_PG_TEMPLATE="$TEST_SRCDIR/${BUN_RUNNER_RUNFILE_ONLY_PREVIOUS_PG_TEMPLATE:?the target must declare its previous PostgreSQL archive}"
export DISPATCH_E2E_PREVIOUS_PG_KEY="$TEST_SRCDIR/${BUN_RUNNER_RUNFILE_ONLY_PREVIOUS_PG_KEY:?the target must declare its previous PostgreSQL key}"
export DISPATCH_E2E_PREVIOUS_PG_DIGEST="$TEST_SRCDIR/${BUN_RUNNER_RUNFILE_ONLY_PREVIOUS_PG_DIGEST:?the target must declare its previous PostgreSQL digest}"
if [[ -n ${BUN_RUNNER_RUNFILE_ONLY_ROLLBACK_MIGRATION_DELTA:-} ]]; then
  export DISPATCH_E2E_ROLLBACK_MIGRATION_DELTA="$TEST_SRCDIR/$BUN_RUNNER_RUNFILE_ONLY_ROLLBACK_MIGRATION_DELTA"
fi
if [[ -n ${BUN_RUNNER_RUNFILE_ONLY_S1_MERGE_CONTROL:-} ]]; then
  export DISPATCH_E2E_VERSIONS_BINARY="$TEST_SRCDIR/$BUN_RUNNER_RUNFILE_ONLY_S1_MERGE_CONTROL/envoy-dispatch"
else
  unset DISPATCH_E2E_VERSIONS_BINARY
fi
export DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_EMBEDDER=1 DISPATCH_E2E_SUPERVISED_STACK=binary
export NODE_OPTIONS="${NODE_OPTIONS:+$NODE_OPTIONS }--require \"$PWD/e2e/tools/module-timing-preload.cjs\""
exec env -u DISPATCH_CHECK_BEARER -u DISPATCH_TOKEN -u DISPATCH_TOKEN_FILE \
  -u DISPATCH_CHECK_REGISTRY_DATABASE_URL -u DISPATCH_CHECK_DATABASE_URL -u DATABASE_URL \
  bun e2e/cross-build-driver.ts --config e2e/playwright.config.ts \
  --project=chromium --output "$TEST_UNDECLARED_OUTPUTS_DIR/test-results" "$@"
