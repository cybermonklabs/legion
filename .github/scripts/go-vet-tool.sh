#!/usr/bin/env bash
set -euo pipefail
: "${GO_VET_TOOL:?go-vet-tool.sh: set GO_VET_TOOL to the vet go vet runs: \$(go env GOTOOLDIR)/vet, or a build of packages/envoy/cmd/code-rules}"
if [ "$#" -eq 1 ] && [ "$1" = -flags ]; then
  "$GO_VET_TOOL" -flags | python3 -c '
import json, sys
print(json.dumps([flag for flag in json.load(sys.stdin) if flag["Name"] != "tags"]))'
else
  exec "$GO_VET_TOOL" "$@"
fi
