"""The check that a test which reads the build graph makes before it reads the graph.

Such a test names bazel/staged_graph.bzl's GRAPH_TEST_ENV in its env_inherit, and its harness calls
staged_graph() first. No program a CI step runs imports this module, so it counts in no size of the
CI code.
"""

import json
import os
import subprocess


class StagedGraphRefused(Exception):
    """The graph file that CI_SIZE_GRAPH names is no graph of this checkout that its digests key."""


def staged_graph():
    """The graph file that CI_SIZE_GRAPH names, which .github/scripts/ci-graph.sh wrote of this
    tree in the test's leg. The graph and the two digests reach the test through its env_inherit,
    so they are in its cache key, and Bazel keys no file outside the test's inputs, so
    CI_SIZE_TREE_DIGEST and CI_SIZE_INPUT_DIGEST must be what `ci-graph.sh --env` makes again of
    the checkout and that file, and the file's tree record must name the checkout's tree. A result
    is then cached only for the tree and the graph it read. Run from the repository root;
    StagedGraphRefused names what is missing or differs."""
    graph = os.environ.get("CI_SIZE_GRAPH", "")
    if not graph:
        raise StagedGraphRefused("CI_SIZE_GRAPH is not set: it names the graph file that ci-graph.sh wrote of this "
                                 "tree, and ci-graph.sh --env prints it")
    ci_graph = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", ".github", "scripts", "ci-graph.sh")
    made = subprocess.run([ci_graph, "--env", graph], capture_output=True, text=True)
    if made.returncode != 0:
        raise StagedGraphRefused(f"ci-graph.sh --env {graph} exited {made.returncode}: {made.stderr.strip()}")
    want = dict(line.split("=", 1) for line in made.stdout.splitlines() if "=" in line)
    for name in ("CI_SIZE_TREE_DIGEST", "CI_SIZE_INPUT_DIGEST"):
        given = os.environ.get(name, "")
        if not given:
            raise StagedGraphRefused(f"{name} is not set: ci-graph.sh --env prints it")
        if given != want.get(name):
            raise StagedGraphRefused(f"{name} is {given}, but ci-graph.sh --env gives {want.get(name)} for this "
                                     f"checkout and {graph}")
    try:
        with open(graph) as answer:
            record = json.loads(answer.readline() or "{}")
    except (OSError, ValueError):
        record = {}
    tree = record.get("tree") if isinstance(record, dict) and record.get("type") == "TREE" else None
    head = subprocess.run(["git", "rev-parse", "HEAD^{tree}"], capture_output=True, text=True).stdout.strip()
    if not tree or tree != head:
        raise StagedGraphRefused(f"{graph} is the graph of tree {tree or '(no tree record)'}, not of this checkout's "
                                 f"tree {head or '(none: git names no HEAD)'}")
    return graph
