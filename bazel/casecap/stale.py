"""Check existing allowances against the source census of changed Go actions."""

import json
import os
import posixpath
import subprocess
from collections import defaultdict

from bazel_patterns import path_of
from casecap.graph import compact, route, transitive_readers
from casecap.seed import go_request


def changed_go_actions(graph, actions, changes):
    """A direct source edge, or its package if the latest graph has lost the edge."""
    source_paths = {path for path in changes if path.endswith("_test.go")}
    packages = {
        posixpath.dirname(path)
        for path in source_paths
        | {
            path
            for path in changes
            if posixpath.basename(path) in ("BUILD", "BUILD.bazel")
        }
    }
    selected = {label for label in actions if label[2:].partition(":")[0] in packages}
    if source_paths:
        for source in graph.dependents:
            if path_of(source) in source_paths:
                selected.update(transitive_readers(graph, source) & actions.keys())
    return selected


def stale_names(expected, found):
    return sorted(expected - set(found))


def go_census_request(graph, root, label):
    chain = route(graph, label)
    # Custom shell and model rigs select their native test binary and flags at
    # execution time. Do not mistake a data binary for their complete census.
    if not any(
        any(
            label.endswith(":wrapper.sh") and label == "//bazel/go:wrapper.sh"
            for label in graph.values(rule, "srcs")
        )
        or any("//bazel/go:wrapper.sh" in arg for arg in graph.values(rule, "args"))
        or any(
            "//bazel/go:wrapper.sh" in entry["value"]
            for entry in graph.rules[rule]
            .attrs.get("env", {})
            .get("stringDictValue", ())
        )
        for rule in chain
    ):
        return None
    req = go_request(graph, label, chain, "amd64")
    if (
        not req
        or not req["Files"]
        or any(not file or not (root / file).is_file() for file in req["Files"])
    ):
        # Generated sources and unavailable launch inputs are not static proof.
        return None
    return req


def check_go(graph, root, rows, changes, additional, owners, problems):
    expected = defaultdict(set)
    for label, runner, case in rows:
        if runner == "go":
            expected[label].add(json.loads(case)[0])
    if not expected:
        return
    selected = changed_go_actions(graph, expected, changes) | (
        {owners.get(label, label) for label in additional} & expected.keys()
    )
    shards = defaultdict(list)
    for label, owner in owners.items():
        shards[owner].append(label)
    requests = []
    for owner in sorted(selected & graph.rules.keys()):
        try:
            found = [
                go_census_request(graph, root, label)
                for label in (owner, *sorted(shards[owner]))
            ]
        except ValueError as error:
            problems.append(str(error))
            continue
        if all(found):
            requests.extend(
                (owner, request)
                for req in found
                for request in (req, {**req, "Arch": "arm64"})
            )
    if not requests:
        return
    output = subprocess.check_output(
        ["go", "run", "./bazel/casecap/census/main.go"],
        input="".join(compact(req) + "\n" for _, req in requests),
        env={**os.environ, "GOWORK": "off", "GO111MODULE": "off"},
        cwd=root,
        text=True,
    )
    by_action = defaultdict(set)
    for (owner, _), line in zip(requests, output.splitlines(), strict=True):
        by_action[owner].update(json.loads(line))
    for label, seen in by_action.items():
        for missing in stale_names(expected[label], seen):
            problems.append(f"{label} go {compact([missing])}: stale row: remove it")
