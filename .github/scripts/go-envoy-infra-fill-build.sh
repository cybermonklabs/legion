#!/usr/bin/env bash
# ci-caches.yaml's envoy-infra fill, step "Build what this runner's host-go readers of the infra
# module build", run from packages/envoy/infra. On x86_64, release-envoy-infra.yaml's vet with the
# live-test tags and the test binaries of its go test, which host_pulumilive_test's build of the
# provider links too; on arm64, the darwin vet, which runs cmd/vet through go-vet-tool.sh, as
# //packages/envoy/infra:go_vet_darwin does (bazel/go/defs.bzl, go_vet_darwin).
set -e
# shellcheck source=.github/scripts/ci-log-guard.sh
. "$(dirname "${BASH_SOURCE[0]}")/ci-log-guard.sh"

if [ "$RUNNER_ARCH" = X64 ]; then
  ci_log_guard go vet -tags pulumilive,natslive ./...
  ci_log_guard go test -c -o /dev/null ./...
else
  tool=$(go env GOTOOLDIR)/vet status=0
  flags=$(ci_log_guard_stderr python3 ../../../.github/scripts/go_build_tags.py . darwin arm64)
  while IFS= read -r flag; do
    echo "Vetting for darwin/arm64 with $flag"
    GOOS=darwin GOARCH=arm64 GO_VET_TOOL="$tool" ci_log_guard go vet -vettool=../../../.github/scripts/go-vet-tool.sh "$flag" ./... || status=1
  done <<< "$flags"
  exit "$status"
fi
