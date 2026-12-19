#!/usr/bin/env python3
"""The whole graph holds no test that puts a CI leg's per-run commit in its action key, and no
cacheable reader of the leg's change range.

bazel/sh/defs.bzl's change_range_error refuses both when a BUILD file loads, but only in the
macros that call it. A test that an upstream rule declares directly (rules_shell's sh_test,
rules_itest's service_test) skips them, so this check reads every test rule of the graph: the
one answer the graph checks share (bazel_patterns.RuleGraph; under graph-checks.sh, the file its
--rules names), or, run by itself, Bazel's. It fails:
  - for each test, a manual one too, whose env or env_inherit names a run value (RUN_VALUES): a
    value that changes on every CI run would change its action key on every run;
  - for each test not tagged manual that reads the change-range file (CHANGE_RANGE_FILE in its env
    or env_inherit, or in those of the service a timed_service_test runs, whose environment it
    takes) and is not tagged external: the file is no declared input, so neither the base nor the
    tested commit is in its key, and a cached result would be served across every base and range.
A manual test is the inner of a public one, which the second rule judges. A graph with no test
rule has not passed: the check says UNKNOWN and fails.

Usage: run_values.py [--rules FILE]. Exits 0 when no test breaks either rule, 1 otherwise.
"""

import sys
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[2]
sys.path[:0] = [str(REPO_ROOT / "bazel")]
import bazel_patterns  # noqa: E402

RUN_VALUES = ("GITHUB_SHA", "LEGION_BASE_SHA", "REGISTRY_BASE_SHA", "REGISTRY_HEAD_SHA")
CHANGE_RANGE_FILE = "LEGION_CHANGE_RANGE_FILE"


def environment(graph, label):
    """The names the rule's env and env_inherit give its environment."""
    attrs = graph.rules[label].attrs
    env = {entry.get("key") for entry in attrs.get("env", {}).get("stringDictValue", [])}
    return env | set(bazel_patterns.values(attrs.get("env_inherit")))


def problems(graph):
    """Each refusal, one line a test; None where the graph holds no test rule."""
    tests = graph.tests()
    if not tests:
        return None
    found = []
    for label in sorted(tests):
        own = environment(graph, label)
        named = [name for name in RUN_VALUES if name in own]
        if named:
            found.append(f"{label}: its environment names {', '.join(named)}, which change on every CI run, so its "
                         f"action key would too: it reads them from the file {CHANGE_RANGE_FILE} names when it runs "
                         f"(bazel/sh/checkout.sh)")
        tags = set(graph.values(label, "tags"))
        if "manual" in tags:
            continue
        reads = set(own)
        for service in graph.values(label, "service"):
            if service in graph.rules:
                reads |= environment(graph, service)
        if CHANGE_RANGE_FILE in reads and "external" not in tags:
            found.append(f"{label}: it reads the change range from the file {CHANGE_RANGE_FILE} names, which no target "
                         f"declares, and is not external: it stays external until it declares as data the base's bytes "
                         f"it compares and, where it judges a merged range commit by commit, that range's history")
    return found


def main():
    args = sys.argv[1:]
    if args and not (len(args) == 2 and args[0] == "--rules"):
        raise SystemExit("usage: run_values.py [--rules FILE]")
    try:
        graph = bazel_patterns.RuleGraph.load(args[1] if args else None)
    except bazel_patterns.QueryFailed as error:
        raise SystemExit(f"::error::run_values.py: {error}, so whether a test holds a run value is UNKNOWN") from None
    found = problems(graph)
    if found is None:
        print("::error::run_values.py: UNKNOWN: the graph holds no test rule, so it checked nothing")
        return 1
    for line in found:
        print(f"::error::{line}")
    if found:
        return 1
    print(f"run_values.py: {len(graph.tests())} tests: none names a run value in its environment, and every reader "
          f"of {CHANGE_RANGE_FILE} not tagged manual is external")
    return 0


if __name__ == "__main__":
    sys.exit(main())
