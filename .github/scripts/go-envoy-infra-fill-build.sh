#!/usr/bin/env bash
set -e

if [ "$RUNNER_ARCH" = X64 ]; then
  go vet -tags pulumilive,natslive,bazel ./...
  go test -c -o /dev/null ./...
else
  tool=$(go env GOTOOLDIR)/vet status=0
  flags=$(python3 ../../../.github/scripts/go_build_tags.py . darwin arm64)
  while IFS= read -r flag; do
    echo "Vetting for darwin/arm64 with $flag"
    GOOS=darwin GOARCH=arm64 GO_VET_TOOL="$tool" go vet -vettool=../../../.github/scripts/go-vet-tool.sh "$flag" ./... || status=1
  done <<< "$flags"
  exit "$status"
fi
