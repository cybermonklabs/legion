#!/usr/bin/env bash
# ci-caches.yaml's envoy-infra fill, step "Build what envoy-infra-build and envoy-infra-go build",
# run from packages/envoy/infra. The darwin vet runs cmd/vet through go-vet-tool.sh with
# CGO_ENABLED=0, as //packages/envoy/infra:go_vet_darwin does (bazel/go/defs.bzl, go_vet_darwin):
# install-llvm's Linux cgo environment must not reach that cross vet.
set -e

tool=$(go env GOTOOLDIR)/vet
flags=$(python3 ../../../.github/scripts/go_build_tags.py . darwin arm64)
go vet -tags pulumilive,natslive ./...
while IFS= read -r flag; do
  GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 GO_VET_TOOL="$tool" go vet -vettool=../../../.github/scripts/go-vet-tool.sh "$flag" ./...
done <<< "$flags"
if [ "$RUNNER_ARCH" = X64 ]; then
  go test -c -o /dev/null ./...
fi
