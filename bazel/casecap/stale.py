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
from casecap.graph import DEFAULT, case_owners, compact, route, transitive_readers

CENSUS = "bazel/casecap/census/main.go"


def changed_go_actions(graph, actions, changes):
    """A direct source edge, or its package if the latest graph has lost the edge.

    A changed Go file that is no _test.go file, such as a helper in a test's srcs, can hold a case
    too: each action whose census reads it is selected. A library the test only depends on is not
    read by the census, so it selects nothing.
    """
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
    compiled = {path for path in changes if path.endswith(".go") and not path.endswith("_test.go")}
    if compiled:
        for label in sorted(actions.keys() - selected):
            try:
                req = static_go_request(graph, label) if label in graph.rules else None
            except ValueError:
                # No census can run for it; the check reports that where it runs one.
                continue
            if req is not None and compiled & set(req["Files"]):
                selected.add(label)
    return selected


def shards_of(owners):
    shards = defaultdict(list)
    for shard, owner in owners.items():
        shards[owner].append(shard)
    return shards


def changed_requests(graph, base_graph, labels, owners):
    """Each label whose census request, or one of its shards', differs from the change base's.

    A BUILD file or a macro in another package can change the files a target compiles, its build
    tags or its arguments, and leave the target's own package as it was.
    """
    def requests(rules, shards, label):
        if label not in rules.rules:
            return None
        try:
            return [static_go_request(rules, target) for target in (label, *sorted(shards[label]))]
        except ValueError as error:
            return str(error)

    head, base = shards_of(owners), shards_of(case_owners(base_graph))
    return {
        label for label in labels
        if requests(graph, head, label) != requests(base_graph, base, label)
    }


def run_census(requests, cwd, root):
    """The case names of each request, as the census lists them from the files below cwd."""
    try:
        output = subprocess.check_output(
            ["go", "run", str((Path(root) / CENSUS).resolve())],
            input="".join(compact(req) + "\n" for req in requests),
            env={**os.environ, "GOWORK": "off", "GO111MODULE": "off"},
            cwd=cwd,
            text=True,
            stderr=subprocess.PIPE,
        )
    except subprocess.CalledProcessError as error:
        raise ValueError(
            f"the case census exited {error.returncode}: {(error.stderr or '').strip()}"
        ) from error
    listed = [json.loads(line) for line in output.splitlines()]
    if len(listed) != len(requests):
        raise ValueError(f"the census answered {len(listed)} of {len(requests)} requests")
    return listed


def write_base_files(root, base, files, into):
    """Write each file as the change base holds it below into; return the files it holds none of.

    A symbolic link inside the repository is read as its target, as the compiler reads it.
    """
    entries = [f"{base}^{{commit}}", *(f"{base}:{file}" for file in files)]
    result = subprocess.run(
        ["git", "cat-file", "--batch", "--follow-symlinks"],
        input="".join(entry + "\n" for entry in entries).encode(),
        cwd=root,
        capture_output=True,
        check=False,
    )
    if result.returncode:
        raise ValueError(f"cannot read the change base {base}: {result.stderr.decode().strip()}")
    output, offset, found = result.stdout, 0, []
    try:
        for _ in entries:
            end = output.index(b"\n", offset)
            header = output[offset:end].split()
            offset = end + 1
            if header[-1] in (b"missing", b"ambiguous"):
                found.append((None, None))
                continue
            # "<oid> <type> <size>" for an object, "<kind> <size>" for a link git cannot follow;
            # either is followed by that many bytes and a newline.
            size = int(header[-1])
            found.append((header[1] if len(header) == 3 else None, output[offset:offset + size]))
            offset += size + 1
    except (IndexError, ValueError) as error:
        raise ValueError(f"cannot parse git cat-file's answer for the change base {base}: {error}") from error
    if found[0][0] != b"commit":
        raise ValueError(f"the change base {base} is not a commit in this repository")
    absent = set()
    for file, (kind, content) in zip(files, found[1:], strict=True):
        if kind != b"blob":
            absent.add(file)
            continue
        (into / file).parent.mkdir(parents=True, exist_ok=True)
        (into / file).write_bytes(content)
    return absent


def base_go_cases(root, base, graph, labels):
    """The cases that each label, with its shards, ran at the change base.

    The census reads the base's own copy of the files that the base's rule graph says the label
    compiled, with the label's build tags, -test.run, -test.skip and shard there. A file beside
    the label, or one that only another target compiled, holds none of its cases, and a label the
    base's graph lacks ran none. Returns the cases of each label it could read, and why it could
    not read each other label.
    """
    if graph is None:
        return {}, dict.fromkeys(
            labels, "comparison UNKNOWN: no rule graph at the change base names its Go test files",
        )
    shards = shards_of(case_owners(graph))
    names, unknown, requests = {}, {}, []
    for label in labels:
        if label not in graph.rules:
            names[label] = set()
            continue
        try:
            found = [static_go_request(graph, target) for target in (label, *sorted(shards[label]))]
        except ValueError as error:
            unknown[label] = f"comparison UNKNOWN: at the change base, {error}"
            continue
        if not all(found):
            unknown[label] = f"comparison UNKNOWN: {label} has no static Go census at the change base"
            continue
        names[label] = set()
        requests.extend((label, request) for req in found for request in (req, {**req, "Arch": "arm64"}))
    if not requests:
        return names, unknown
    with tempfile.TemporaryDirectory() as scratch:
        try:
            absent = write_base_files(
                root, base, sorted({file for _, req in requests for file in req["Files"]}), Path(scratch),
            )
            for label, req in requests:
                for file in sorted(absent & set(req["Files"])):
                    # A generated source has no copy in the commit to read.
                    unknown.setdefault(
                        label,
                        f"comparison UNKNOWN: {label} compiled {file}, which is not a file at the change base",
                    )
            requests = [(label, req) for label, req in requests if label not in unknown]
            listed = run_census([req for _, req in requests], scratch, root) if requests else []
        except (OSError, ValueError, subprocess.CalledProcessError) as error:
            for label, _ in requests:
                unknown.setdefault(label, f"comparison UNKNOWN: no census of the change base: {error}")
            return names, unknown
    for (label, _), cases in zip(requests, listed, strict=True):
        names[label].update(cases)
    return names, unknown


def static_go_request(graph, label):
    """The census request of a Go test that the case cap wrapper runs, or None where it has none."""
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
    if not req or not req["Files"] or not all(req["Files"]):
        # A source of another repository has no path here, so its cases are not static proof.
        return None
    return req


def go_census_request(graph, root, label):
    req = static_go_request(graph, label)
    if req is None or any(not (root / file).is_file() for file in req["Files"]):
        # A generated source, like any input the tree does not hold, is not static proof.
        return None
    return req


def check_go(graph, root, rows, changes, additional, owners, problems, warnings, *,
             base=None, before=None, base_graph=None):
    expected = defaultdict(set)
    for label, runner, case in rows:
        if runner == "go":
            expected[label].add(json.loads(case)[0])
    if not expected:
        return
    selected = changed_go_actions(graph, expected, changes) | (
        {owners.get(label, label) for label in additional} & expected.keys()
    )
    if base is not None and base_graph is not None:
        selected |= changed_requests(graph, base_graph, expected.keys() - selected, owners)
    shards = shards_of(owners)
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
    by_action = defaultdict(set)
    for (owner, _), cases in zip(requests, run_census([req for _, req in requests], root, root), strict=True):
        by_action[owner].update(cases)
    pending = defaultdict(list)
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
            pending[source[0]].append((key, row.cap, json.loads(source[2])[0]))
    if not pending:
        return
    names, unknown = base_go_cases(root, base, base_graph, sorted(pending))
    for source_label, entries in sorted(pending.items()):
        for (label, _, case), cap, name in entries:
            if source_label in unknown:
                # An unknown base is a failure of its own, never a pass.
                problems.append(f"{label} go {case}: {unknown[source_label]}")
            elif name not in names[source_label]:
                problems.append(
                    f"{label} go {case}: no case at the change base for cap {cap}; "
                    f"use at most {DEFAULT} seconds"
                )
