"""Check existing allowances against the source census of changed Go actions."""

import json
import os
import posixpath
import subprocess
import tempfile
from collections import defaultdict
from pathlib import Path

from bazel_patterns import path_of
from casecap.go_census import go_request
from casecap.graph import DEFAULT, compact, route, transitive_readers
from casecap.prune_stale import COMMAND as PRUNE, Refused, census_cases, declared_go_cases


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


def base_go_files(root, base, label, files=()):
    """The base's test files in the label's package and its own census test files.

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
    result = subprocess.run(
        ["git", "grep", "-l", "-z", "-F", "-e", "func", base, "--", *paths],
        cwd=root,
        capture_output=True,
        check=False,
    )
    if result.returncode == 1:
        return []
    if result.returncode != 0:
        raise Refused(
            f"git grep at the change base exited {result.returncode}: "
            f"{result.stderr.decode(errors='replace').strip()}"
        )
    prefix = f"{base}:".encode()
    return [os.fsdecode(name.removeprefix(prefix)) for name in result.stdout.split(b"\0") if name]


def base_go_names(root, base, wanted):
    """The cases that the change base declares in the test files of each label of wanted, a map of
    each label to its census files. The Go census reads them, as it reads the tree for a stale row,
    so a line of a string or a comment at the base is no case there either. Each label has a census
    request, so rules_go builds it: a func that only go test runs is no case of it at the base."""
    files = {label: base_go_files(root, base, label, extra) for label, extra in wanted.items()}
    paths = sorted(set().union(*files.values()))
    if any("\n" in path for path in paths):
        raise Refused("a test file name at the change base holds a line break")
    blobs = subprocess.run(
        ["git", "cat-file", "--batch"],
        input="".join(f"{base}:{path}\n" for path in paths).encode(),
        cwd=root,
        capture_output=True,
        check=False,
    )
    if blobs.returncode != 0:
        raise Refused(f"git cat-file exited {blobs.returncode}: {blobs.stderr.decode(errors='replace').strip()}")
    with tempfile.TemporaryDirectory() as temp:
        data, at = blobs.stdout, 0
        for path in paths:
            end = data.index(b"\n", at)
            header = data[at:end].split()
            if len(header) != 3 or header[1] != b"blob":
                raise Refused(f"{base}:{path}: {data[at:end].decode(errors='replace')}")
            start = end + 1
            size = int(header[2])
            copy = Path(temp, path)
            copy.parent.mkdir(parents=True, exist_ok=True)
            copy.write_bytes(data[start:start + size])
            at = start + size + 1
        cases = census_cases(root, [str(Path(temp, path)) for path in paths], go_test=False)
        return {
            label: set().union(*(cases.get(str(Path(temp, path)), set()) for path in label_files))
            for label, label_files in files.items()
        }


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
    tests = set(graph.tests())
    for owner in sorted(selected & (tests | shards.keys())):
        try:
            found = [
                go_census_request(graph, root, label)
                for label in sorted({owner} & tests | {*shards[owner]})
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
    declared = None
    capped = []
    for label, seen in by_action.items():
        missing = sorted(expected[label] - seen)
        if missing and declared is None:
            try:
                declared = declared_go_cases(root)
            except Refused as error:
                declared = error
        for name in missing:
            where = f"{label} go {compact([name])}"
            if isinstance(declared, Refused):
                # A stale row can hide a later case of its name from the cap check: never pass blind.
                problems.append(f"{where}: stale row check failed: {declared}")
            elif name in declared:
                # A tracked test file still declares the case, so the prune command keeps its row.
                warnings.append(f"{where}: stale row: remove it")
            else:
                # The case is gone: a later case of its name would run under the row with no cap check.
                problems.append(
                    f"{where}: stale row: no tracked *_test.go declares {name}; remove it with `{PRUNE}`"
                )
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
            capped.append((key, row.cap, source))
    if not capped:
        return
    wanted = {}
    for _, _, (source_label, _, _) in capped:
        wanted.setdefault(source_label, files.get(source_label, ()))
    try:
        base_names, failure = base_go_names(root, base, wanted), ""
    except Refused as error:
        base_names, failure = {}, f" (the base census failed: {error})"
    for (label, _, case), cap, (source_label, _, source_case) in capped:
        if json.loads(source_case)[0] not in base_names.get(source_label, ()):
            problems.append(
                f"{label} go {case}: no case at the change base for cap {cap}; "
                f"use at most {DEFAULT} seconds{failure}"
            )
