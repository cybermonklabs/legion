#!/usr/bin/env bash
set -euo pipefail

[ "$#" -eq 0 ] || {
  echo "::error::dispatch-browser-visual-suite.sh takes no argument. It was given: $*"
  exit 1
}
: "${DISPATCH_E2E_PG_CONNECTIONS:?run the target command, which starts with dispatch-browser-built-inputs.sh}"

if [ -n "${RUNNER_TEMP:-}" ]; then
  work=$RUNNER_TEMP
else
  work=$(mktemp -d /tmp/dispatch-e2e.XXXXXX)
fi
export TMPDIR="$work"
trap '[ -n "${RUNNER_TEMP:-}" ] || rm -rf -- "$work"' EXIT
export DISPATCH_E2E_PG_IMAGE=ghcr.io/cybermonklabs/legion/ci@sha256:6f31c588b6e2967c443496f3f42d1dbdf62404963e0749e0bf52a12afc88b8c6
status=0
e2e/visual-run.sh --output e2e/test-results/e2e_visual || status=$?
if [ -z "${RUNNER_TEMP:-}" ] && [ -n "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ]; then
  for log in "$work"/dispatch-e2e-run-*/worker-*/log/*.log; do
    [ -f "$log" ] || continue
    worker=$(basename "$(dirname "$(dirname "$log")")")
    mkdir -p "$TEST_UNDECLARED_OUTPUTS_DIR/logs/$worker"
    cp "$log" "$TEST_UNDECLARED_OUTPUTS_DIR/logs/$worker/" || true
  done
fi
exit "$status"
