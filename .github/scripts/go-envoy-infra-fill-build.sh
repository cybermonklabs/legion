#!/usr/bin/env bash
# ci-caches.yaml's envoy-infra fill, step "Build what the host-go readers of the infra module
# build", run from packages/envoy/infra on ubuntu-24.04: release-envoy-infra.yaml's vet with the
# live-test tags and the test binaries of its go test, whose Pulumi SDK compiles
# host_pulumilive_test's host-go build of an SDK consumer reuses.
set -e

go vet -tags pulumilive,natslive ./...
go test -c -o /dev/null ./...
