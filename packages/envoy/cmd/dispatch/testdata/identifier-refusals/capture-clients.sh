#!/usr/bin/env bash
set -euo pipefail

root=$(git rev-parse --show-toplevel)
source_dir=$root/packages/envoy/cmd/dispatch/testdata/identifier-refusals
: "${CAPTURE_OUTPUT:?CAPTURE_OUTPUT names the run-owned output directory}"
mkdir -p "$CAPTURE_OUTPUT"

case ${1:-} in
  cli)
    : "${RT_SECOND_ROOT:?--second-ref must supply the warning source tree}"
    : "${DISPATCH_TEST_DATABASE_URL:?the remote Job supplies its own PostgreSQL server}"
    warning=6cece6d2631cdcae657df24b08c873a9acc6e08d
    test "$(git -C "$RT_SECOND_ROOT" rev-parse HEAD)" = "$warning"
    work=$(mktemp -d "${TMPDIR:?}/capture-clients.XXXXXXXX")
    capture_test=$root/packages/envoy/cmd/dispatch/capture_identifier_clients_test.go
    trap 'rm -f "$capture_test"' EXIT
    bun install --frozen-lockfile
    go -C "$RT_SECOND_ROOT/packages/envoy" build -o "$work/envoy-dispatch-warning" -ldflags "-X main.buildCommit=$warning" ./cmd/dispatch
    binary_sha=$(sha256sum "$work/envoy-dispatch-warning")
    jq -n --arg warning "$warning" --arg binary_sha256 "${binary_sha%% *}" \
      --arg command 'go -C "$RT_SECOND_ROOT/packages/envoy" build -o "$work/envoy-dispatch-warning" -ldflags "-X main.buildCommit=6cece6d2631cdcae657df24b08c873a9acc6e08d" ./cmd/dispatch' \
      '{warning_commit:$warning,binary_sha256:$binary_sha256,command:$command}' >"$CAPTURE_OUTPUT/cli-build.metadata.json"
    cp "$source_dir/capture-clients.go.txt" "$capture_test"
    CAPTURE_WARNING_BIN="$work/envoy-dispatch-warning" \
      go -C "$root/packages/envoy" test -tags e2e -count=1 -v -timeout 15m -run '^TestCaptureIdentifierClientsOnce$' ./cmd/dispatch
    ;;
  browser)
    capture_spec=$root/packages/dispatch/e2e/capture-clients.stub.e2e.ts
    trap 'rm -f "$capture_spec"' EXIT
    bun install --frozen-lockfile
    cp "$source_dir/capture-chromium.ts.txt" "$capture_spec"
    bun run --cwd "$root/packages/dispatch" build:contracts
    bun run --cwd "$root/packages/dispatch" build:web
    cd "$root/packages/dispatch"
    bunx playwright test --config e2e/playwright.config.ts --project=stub --workers=1 --retries=0 e2e/capture-clients.stub.e2e.ts
    ;;
  *)
    printf 'usage: capture-clients.sh cli|browser\n' >&2
    exit 2
    ;;
esac
