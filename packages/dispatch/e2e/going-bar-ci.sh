#!/usr/bin/env bash
set -euo pipefail

usage() {
  echo "going-bar-ci.sh: usage: --project=<project>... e2e/<spec>.e2e.ts..." >&2
  exit 2
}

projects=() specs=()
for word in "$@"; do
  case $word in
    --project=?*) projects+=("$word") ;;
    e2e/*.e2e.ts) specs+=("$word") ;;
    *) usage ;;
  esac
done
((${#projects[@]} > 0 && ${#specs[@]} > 0)) || usage

: "${PGBIN:?the postgresql_server tool must supply PGBIN}"
: "${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must supply a test output directory}"
export DISPATCH_E2E_PG_BIN="$PGBIN" TZ=UTC DISPATCH_E2E_GROUP_BROKER=0
export DISPATCH_E2E_PG_TEMPLATE="${TEST_SRCDIR:?}/${BUN_RUNNER_RUNFILE_ONLY_PG_TEMPLATE:?the target must declare the prebuilt PostgreSQL cluster}"

DISPATCH_E2E_MODELS=fake DISPATCH_E2E_DECISIONS=fake bun x playwright test \
  --config e2e/playwright.config.ts "${projects[@]}" --workers=1 \
  "${specs[@]}" --output "$TEST_UNDECLARED_OUTPUTS_DIR/test-results"
