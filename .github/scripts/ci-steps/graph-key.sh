#!/usr/bin/env bash
set -euo pipefail
if [[ ${LEGION_PACKAGE_TESTS:-} != required ]]; then
  exit 0
fi
if ! grep -qF "'graph-key'" "$GITHUB_WORKSPACE/.github/scripts/ci-required.py"; then
  exit 0
fi
key=$(cd "$GITHUB_WORKSPACE" && python3 -I .github/scripts/ci-required.py graph-key "$LEGION_BASE_SHA")
printf 'LEGION_GRAPH_KEY=dispatch-graph-%s-\nLEGION_DISPATCH_GRAPH=%s/dispatch-graph/graph.json\n' \
  "$key" "$RUNNER_TEMP" >> "$GITHUB_ENV"
