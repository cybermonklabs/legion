"""GRAPH_TEST_ENV: the env_inherit of a test that reads the build graph.

A test leg whose part holds a test that inherits CI_SIZE_GRAPH writes the graph of its checkout
with .github/scripts/ci-graph.sh before its tests run, and sets the three variables that
`ci-graph.sh --env` prints (.github/ci-notes/ci-job-test-arm64.md, "The build graph for the tests
that read it"). Inherited, each value is in that test's cache key and in no other test's: the
graph's path, the digest of git's index of the checkout, which holds each file's mode that Bazel
keys no other way, and the digest of the graph's bytes. The test's harness calls staged_graph() of
bazel/staged_graph.py before it reads the graph; it refuses a graph or a digest that is not of
this checkout, so a cached result stands only for the tree and the graph it read.
"""

GRAPH_TEST_ENV = [
    "CI_SIZE_GRAPH",
    "CI_SIZE_INPUT_DIGEST",
    "CI_SIZE_TREE_DIGEST",
]
