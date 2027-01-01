#!/usr/bin/env bash
# The required selection reads Bazel's graph of the small tests of packages/dispatch and GRAPH_TESTS at its comparison
# base (dispatch_graph in .github/scripts/ci-required.py). .github/workflows/dispatch-graph.yaml keeps that graph for
# each commit of main, under the key of the commit's inputs of the graph. This step names the key of the base's inputs,
# so the next step restores a graph that main kept for the same inputs, and the selection reads it from
# LEGION_DISPATCH_GRAPH instead of asking Bazel. The restore takes the graph that main kept for the base itself, and
# else the newest graph whose key starts with this key, which serves the base when its repository reads match.
set -euo pipefail
if [[ ${LEGION_PACKAGE_TESTS:-} != required ]]; then
  exit 0
fi
# The selection runs the base's ci-required.py, in the base's checkout. A base from before the key has no graph-key
# command, and main keeps no graph for it.
if ! grep -qF "'graph-key'" "$GITHUB_WORKSPACE/.github/scripts/ci-required.py"; then
  exit 0
fi
key=$(cd "$GITHUB_WORKSPACE" && python3 -I .github/scripts/ci-required.py graph-key "$LEGION_BASE_SHA")
printf 'LEGION_GRAPH_KEY=dispatch-graph-%s-\nLEGION_DISPATCH_GRAPH=%s/dispatch-graph/graph.json\n' \
  "$key" "$RUNNER_TEMP" >> "$GITHUB_ENV"
