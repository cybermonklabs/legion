#!/usr/bin/env bash
set -euo pipefail

usage() {
    cat <<'USAGE'
Usage: bash packages/envoy/agentloop/prove-live-gateway.sh {anthropic|responses|smoke}

anthropic and responses: set AGENTLOOP_LIVE_BASE_URL, AGENTLOOP_LIVE_KEY_FILE,
and AGENTLOOP_LIVE_MODEL to a gateway route and model that support the selected
API and its native tool changes. Each run checks the two-call inventory exchange
and that the real provider honors tool withdrawal and limits, with controls.

smoke: set LEGION_HARNESS_E2E_GATEWAY_URL, LEGION_HARNESS_E2E_GATEWAY_KEY_FILE,
and LEGION_HARNESS_E2E_GATEWAY_MODEL to an Anthropic Messages route and model.
Set LEGION_TEST_PG_DSN to a scratch Postgres server (never the sessions database).
This run checks that the real model calls bash through the harness and reports
its output. Use absolute paths for the key files.
USAGE
}

if [[ ${1:-} == --help && $# == 1 ]]; then
    usage
    exit 0
fi
if [[ $# != 1 ]]; then
    usage >&2
    exit 2
fi

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
case $1 in
    anthropic|responses)
        : "${AGENTLOOP_LIVE_BASE_URL:?set the gateway base URL}"
        : "${AGENTLOOP_LIVE_KEY_FILE:?set the path to the gateway key file}"
        : "${AGENTLOOP_LIVE_MODEL:?set the model for this API}"
        case $1 in
            anthropic) protocol=AnthropicMessages ;;
            responses) protocol=OpenAIResponses ;;
        esac
        cd -- "$script_dir/.."
        exec go test -count=1 -timeout 5m -tags modellive,harnesslive,testhooks ./agentloop/ -run "^TestLiveCall(ToolChange)?${protocol}$" -v
        ;;
    smoke)
        : "${LEGION_HARNESS_E2E_GATEWAY_URL:?set the Anthropic Messages gateway base URL}"
        : "${LEGION_HARNESS_E2E_GATEWAY_KEY_FILE:?set the path to the gateway key file}"
        : "${LEGION_HARNESS_E2E_GATEWAY_MODEL:?set the model for the smoke turn}"
        : "${LEGION_TEST_PG_DSN:?set a scratch Postgres data source name}"
        cd -- "$script_dir/../../daemon"
        exec go test -count=1 -timeout 8m -tags harnesslive ./internal/agentsession/e2e/ -run '^TestLiveHarnessSmokeTurn$' -v
        ;;
    *)
        usage >&2
        exit 2
        ;;
esac
