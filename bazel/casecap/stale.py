"""Check existing allowances against the source census of changed Go actions."""

import json
import os
import posixpath
import subprocess
from collections import defaultdict

from bazel_patterns import path_of
from casecap.go_census import go_request
from casecap.graph import DEFAULT, compact, route, transitive_readers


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


def base_go_names(root, base, label, files=()):
    """The base's case names in the label's package and in its own census test files.

    A test can compile test files that another package exports, so its own package can hold none.
    Those files are read by path: another target's test files can sit beside them. Each is named
    once, since every shard of a target repeats its files and git takes one command line.
    """
    package = label[2:].partition(":")[0]
    exported = {
        file for file in files if file.endswith("_test.go") and posixpath.dirname(file) != package
    }
    paths = [
        f":(top,glob){package}/*_test.go" if package else ":(top,glob)*_test.go",
        *(f":(top,literal){file}" for file in sorted(exported)),
    ]
    pattern = r"^func[[:space:]]+((Test|Fuzz|Example)[[:alnum:]_]*)[[:space:]]*\("
    result = subprocess.run(
        ["git", "grep", "-h", "-E", "-o", pattern, base, "--", *paths],
        cwd=root,
        capture_output=True,
        text=True,
        check=False,
    )
    if result.returncode != 0:
        return set()
    return {line.removesuffix("(").split()[1] for line in result.stdout.splitlines()}


def runs_go_wrapper(graph, chain):
    """Whether a rule of the chain runs //bazel/go:wrapper.sh. Custom shell and model rigs select their native
    test binary and flags at execution time, so a data binary is no complete census of them."""
    return any(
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
    )


def go_census_request(graph, root, label):
    chain = route(graph, label)
    if not runs_go_wrapper(graph, chain):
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


def check_go(graph, root, rows, changes, additional, owners, problems, warnings, *,
             base=None, before=None):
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
    files = {}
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
            files[owner] = [file for req in found for file in req["Files"]]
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
        answer = json.loads(line)
        by_action[owner].update(answer["Names"])
    base_names = {}
    for label, seen in by_action.items():
        for missing in sorted(expected[label] - seen):
            warnings.append(f"{label} go {compact([missing])}: stale row: remove it")
        if base is None:
            continue
        for name in sorted(expected[label] & seen):
            key = (label, "go", compact([name]))
            row = rows[key]
            if row.cap <= DEFAULT:
                continue
            source = key if key in before else row.source
            if source is None or source not in before:
                continue
            source_label, _, source_case = source
            if source_label not in base_names:
                base_names[source_label] = base_go_names(
                    root, base, source_label, files.get(source_label, ()),
                )
            if json.loads(source_case)[0] not in base_names[source_label]:
                problems.append(
                    f"{label} go {key[2]}: no case at the change base for cap {row.cap}; "
                    f"use at most {DEFAULT} seconds"
                )
