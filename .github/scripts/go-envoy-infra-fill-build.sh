#!/usr/bin/env bash
# ci-caches.yaml's envoy-infra fill, step "Build what this runner's host-go readers of the infra
# module build", run from packages/envoy/infra on ubuntu-24.04: release-envoy-infra.yaml's vet with
# the live-test tags and the test binaries of its go test, which host_pulumilive_test's build of the
# provider links too.
set -e

go vet -tags pulumilive,natslive ./...
go test -c -o /dev/null ./...
