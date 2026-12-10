#!/usr/bin/env bash
# ci-caches.yaml's envoy-race fill, step "Build what the envoy race lane builds", run from
# packages/envoy: the step's body, moved here unchanged. `set -e` is the shell GitHub ran it in.
set -e

go test -count=1 -race -run '^$' ./internal/dispatch/delivery/... ./internal/dispatch/store/... ./internal/bus/ ./cmd/listener/ ./internal/store/ ./internal/session/ ./internal/kvwatch/... ./natscred/ ./internal/cipher/natscallout/ ./internal/oidc/ ./internal/testnats/ ./internal/dispatch/api/ ./internal/dispatch/docs/
go run ./internal/dispatch/store/cmd/connections
