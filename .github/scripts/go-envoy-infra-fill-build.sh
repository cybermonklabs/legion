#!/usr/bin/env bash
# ci-caches.yaml's envoy-infra fill, step "Build what envoy-infra-build and envoy-infra-go build",
# run from packages/envoy/infra: the step's body, moved here unchanged. `set -e` is the shell
# GitHub ran it in.
set -e

flags=$(python3 ../../../.github/scripts/go_build_tags.py . darwin arm64)
go vet -tags pulumilive,natslive ./...
while IFS= read -r flag; do
  GOOS=darwin GOARCH=arm64 go vet "$flag" ./...
done <<< "$flags"
if [ "$RUNNER_ARCH" = X64 ]; then
  go test -c -o /dev/null ./...
fi
