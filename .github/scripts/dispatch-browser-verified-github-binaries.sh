#!/usr/bin/env bash
# Builds what the verified GitHub rows of the dispatch browser suite run on the runner: dispatch,
# listener, fixturebuckets, dev-oidc-issuer and natsd into $DISPATCH_E2E_BROKER_BIN_DIR, each named
# after its package (the job's DISPATCH_E2E_SERVER_BIN, DISPATCH_E2E_LISTENER_BIN and
# DISPATCH_E2E_ISSUER_BIN name three of them), and cmd/dispatch's test binary, the test-only
# signed-IAP server, as $DISPATCH_E2E_IAP_SERVER_BIN. No listener creates a key-value bucket it
# copies, so e2e/run-github-listener.sh provisions the stack's bus with the fixturebuckets beside
# the listener before it starts it. The binaries job's static builds hold no listener and no test
# binary, so this job builds its own (.github/ci-notes/dispatch-browser.md#verified-github-binaries).
#
# Who runs it: the step "Build the verified GitHub server, listener, issuer, bus and IAP fixture"
# of the verified-github job of .github/workflows/dispatch-browser.yaml, from packages/envoy. It
# takes no argument. It reads DISPATCH_E2E_BROKER_BIN_DIR and DISPATCH_E2E_IAP_SERVER_BIN from the
# job's env, and fails by name, before any build starts, when either is unset or empty.
#
# It is a script so that the workflow file stays under the byte limit
# .github/scripts/check-workflow-files.sh holds it to (.github/ci-notes/README.md).
#
# Run from packages/envoy: ../../.github/scripts/dispatch-browser-verified-github-binaries.sh
set -euo pipefail

for name in DISPATCH_E2E_BROKER_BIN_DIR DISPATCH_E2E_IAP_SERVER_BIN; do
  [[ -n "${!name:-}" ]] || { echo "::error::$name is unset or empty; the verified-github job's env sets it"; exit 1; }
done

mkdir -p "$DISPATCH_E2E_BROKER_BIN_DIR"
go build -o "$DISPATCH_E2E_BROKER_BIN_DIR/" ./cmd/dispatch ./cmd/listener ./internal/testnats/cmd/fixturebuckets ./cmd/dev-oidc-issuer ./internal/testnats/cmd/natsd
go test -c -o "$DISPATCH_E2E_IAP_SERVER_BIN" ./cmd/dispatch
