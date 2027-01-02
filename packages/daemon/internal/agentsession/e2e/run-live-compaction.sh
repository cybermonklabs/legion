#!/usr/bin/env bash
# The stand-in tests run in Bazel. This command checks actual provider behavior.
set -euo pipefail

: "${AGENTLOOP_LIVE_BASE_URL:?set the model gateway base URL}"
: "${AGENTLOOP_LIVE_KEY_FILE:?set the path to the gateway token file}"
: "${LEGION_LIVE_MODELS_FILE:?set the path to the live model table}"
: "${LEGION_LIVE_ANTHROPIC_MODEL:?set the vision-enabled Anthropic model}"
: "${LEGION_LIVE_OPENAI_MODEL:?set the vision-enabled OpenAI model}"
: "${LEGION_TEST_PG_DSN:?set the test PostgreSQL DSN}"

e2e_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
daemon_dir=$(cd -- "$e2e_dir/../../.." && pwd -P)
envoy_dir=$(cd -- "$daemon_dir/../envoy" && pwd -P)

AGENTLOOP_LIVE_MODEL=$LEGION_LIVE_ANTHROPIC_MODEL go -C "$envoy_dir" test -tags=modellive,harnesslive -count=1 -v ./agentloop -run '^TestLiveCompactionAnthropic$'
AGENTLOOP_LIVE_MODEL=$LEGION_LIVE_OPENAI_MODEL go -C "$envoy_dir" test -tags=modellive,harnesslive -count=1 -v ./agentloop -run '^TestLiveCompactionOpenAI$'
go -C "$daemon_dir" test -tags=harnesslive -count=1 -v ./internal/agentsession/compact -run '^TestSnapcompactReadBack$'
go -C "$daemon_dir" test -tags=harnesslive -count=1 -v ./internal/agentsession/e2e -run '^TestCompactionLive$'
