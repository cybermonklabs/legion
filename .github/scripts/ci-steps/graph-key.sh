#!/usr/bin/env bash
set -euo pipefail
if [[ ${LEGION_PACKAGE_TESTS:-} != required ]]; then
  exit 0
fi
if ! grep -qF "'graph-key'" "$GITHUB_WORKSPACE/.github/scripts/ci-required.py"; then
  exit 0
fi
key=$(cd "$GITHUB_WORKSPACE" && python3 -I .github/scripts/ci-required.py graph-key "$LEGION_BASE_SHA")
# The base's own graph is often not kept yet: then the newest graph of its inputs serves, or else the newest graph of
# main, from which ci-required.py makes the base's.
printf 'LEGION_GRAPH_KEY=%s\nLEGION_GRAPH_KEYS<<END\n%s\ndispatch-graph-\nEND\nLEGION_DISPATCH_GRAPH=%s/dispatch-graph/graph.json\n' \
  "dispatch-graph-$key-" "dispatch-graph-$key-" "$RUNNER_TEMP" >> "$GITHUB_ENV"
