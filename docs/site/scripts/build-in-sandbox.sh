#!/usr/bin/env bash
set -euo pipefail

export DOCS_REFERENCE_BINARIES="$TEST_SRCDIR/$BUN_RUNNER_RUNFILE_ONLY_DOCS_BINARIES"
export DOCS_BROKER_REFERENCE="$TEST_SRCDIR/$BUN_RUNNER_RUNFILE_ONLY_DOCS_BROKER"
export DISPATCH_E2E_SERVER_BIN="$DOCS_REFERENCE_BINARIES/envoy-dispatch"
export DISPATCH_E2E_WEB_DIST="$TEST_SRCDIR/$BUN_RUNNER_RUNFILE_ONLY_DOCS_WEB"

mkdir -p -- "$TEST_UNDECLARED_OUTPUTS_DIR"

retain_captures() {
  local path
  for path in public/media media/.work/{time-elements,failed-shots,harness}; do
    if [[ -d "$path" ]]; then
      cp -R --parents -- "$path" "$TEST_UNDECLARED_OUTPUTS_DIR/"
    fi
  done
}
trap retain_captures EXIT

bun media/shots.ts
bun run build
test -s dist/THIRD_PARTY_NOTICES.txt
mv -- dist "$TEST_UNDECLARED_OUTPUTS_DIR/"
