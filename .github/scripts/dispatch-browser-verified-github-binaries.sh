#!/usr/bin/env bash
# Builds what the verified GitHub rows of the dispatch browser suite run beside
# //packages/envoy:dispatch_e2e_binaries, which gives them the server, the issuer and natsd: the
# webhook listener at $DISPATCH_E2E_LISTENER_BIN, fixturebuckets beside it, and cmd/dispatch's test
# binary, the test-only signed-IAP server, at $DISPATCH_E2E_IAP_SERVER_BIN. No listener creates a
# key-value bucket it copies, so e2e/run-github-listener.sh provisions the stack's bus with the
# fixturebuckets beside the listener before it starts it
# (.github/ci-notes/dispatch-browser.md#verified-github-binaries).
#
# Who runs it: the step "Build the verified GitHub listener, its fixturebuckets and the IAP
# fixture" of the verified-github job of .github/workflows/dispatch-browser.yaml, and the
# verified-binaries step of scripts/e2e/dispatch-github-verified.sh, both from packages/envoy. It
# takes no argument. It reads DISPATCH_E2E_LISTENER_BIN and DISPATCH_E2E_IAP_SERVER_BIN from its
# environment, and fails by name, before any build starts, when either is unset or empty.
#
# Run from packages/envoy: ../../.github/scripts/dispatch-browser-verified-github-binaries.sh
set -euo pipefail

for name in DISPATCH_E2E_LISTENER_BIN DISPATCH_E2E_IAP_SERVER_BIN; do
  [[ -n "${!name:-}" ]] || { echo "::error::$name is unset or empty; the verified-github job's env and the verified-binaries step of the verified GitHub driver set it"; exit 1; }
done

listener_dir=$(dirname "$DISPATCH_E2E_LISTENER_BIN")
mkdir -p "$listener_dir" "$(dirname "$DISPATCH_E2E_IAP_SERVER_BIN")"
go build -o "$DISPATCH_E2E_LISTENER_BIN" ./cmd/listener
go build -o "$listener_dir/fixturebuckets" ./internal/testnats/cmd/fixturebuckets
go test -c -o "$DISPATCH_E2E_IAP_SERVER_BIN" ./cmd/dispatch
