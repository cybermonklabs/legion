#!/usr/bin/env bash
# ci-caches.yaml's envoy-race fill, step "Build the race test binaries", run from packages/envoy:
# what the host go of ci.yaml's test-arm64 legs builds under -race. The race test binaries of the
# packages the envoy module's forced-order targets name to forced-order.sh (which builds them under
# -tags odatrace against a hooked copy of nats-server, so their odatrace files and every package
# that imports nats-server compile in each run; hooktest's tests are odatrace files alone, so it has
# no test binary here).
set -e
# shellcheck source=.github/scripts/ci-log-guard.sh
. "$(dirname "${BASH_SOURCE[0]}")/ci-log-guard.sh"

ci_log_guard env -u CI_LOG_STEP_TOKEN_FILE -u CI_LOG_STEP_SINK -u CI_LOG_STEP_WRITER go test -count=1 -race -run '^$' ./internal/bus/ ./consumernames/ ./cmd/listener/ ./internal/dispatch/legion/ ./internal/topology/
