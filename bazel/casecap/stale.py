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
from casecap.prune_stale import COMMAND as PRUNE, Refused, census_cases, declared_go_cases, run_census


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


def base_copies(root, base, paths, temp):
    """Write the change base's copy of each of paths under temp; the paths that the base holds."""
    if any("\n" in path for path in paths):
        raise Refused("a test file name holds a line break")
    blobs = subprocess.run(
        ["git", "cat-file", "--batch"],
        input="".join(f"{base}:{path}\n" for path in paths).encode(),
        cwd=root,
        capture_output=True,
        check=False,
    )
    if blobs.returncode != 0:
        raise Refused(f"git cat-file exited {blobs.returncode}: {blobs.stderr.decode(errors='replace').strip()}")
    present, data, at = set(), blobs.stdout, 0
    for path in paths:
        end = data.index(b"\n", at)
        header = data[at:end].split()
        if header[-1:] == [b"missing"]:
            at = end + 1
            continue
        if len(header) != 3 or header[1] != b"blob":
            raise Refused(f"{base}:{path}: {data[at:end].decode(errors='replace')}")
        start = end + 1
        size = int(header[2])
        copy = Path(temp, path)
        copy.parent.mkdir(parents=True, exist_ok=True)
        copy.write_bytes(data[start:start + size])
        at = start + size + 1
        present.add(path)
    return present


def base_go_names(root, base, wanted, requests):
    """The cases at the change base of each label of wanted, a map of each label to its census files.

    A label with census requests here is read as those requests read it, over the base's copies of
    their files: the same build configuration, constraints and filters, so a case in another file of
    the package, or behind a constraint that the target does not build, is no case of it at the
    base. The check has no build graph of the base, so it reads the files that the target compiles
    here. A label with no request here, such as the source of a moved row whose target is gone, is
    read as each test file of its package at the base, taking a case as the pinned rules_go test
    main does.
    """
    fallback = {
        label: base_go_files(root, base, label, extra)
        for label, extra in wanted.items() if label not in requests
    }
    censused = [label for label in wanted if label in requests]
    paths = sorted(set().union(
        *fallback.values(), *(req["Files"] for label in censused for req in requests[label]),
    ))
    names = defaultdict(set)
    with tempfile.TemporaryDirectory() as temp:
        present = base_copies(root, base, paths, temp)
        order, lines = [], []
        for label in censused:
            unique = dict.fromkeys(
                compact({**req, "Files": [file for file in req["Files"] if file in present]})
                for req in requests[label]
            )
            order.extend([label] * len(unique))
            lines.extend(unique)
        if lines:
            output = run_census(root, [], "".join(line + "\n" for line in lines).encode(), cwd=temp)
            answers = output.decode().split("\n")
            if answers.pop():
                raise Refused("the base census output does not end with a line break")
            for label, answer in zip(order, answers, strict=True):
                names[label].update(json.loads(answer)["Names"])
        if fallback:
            cases = census_cases(
                root, sorted(str(Path(temp, path)) for path in set().union(*fallback.values())), go_test=False,
            )
            for label, label_files in fallback.items():
                names[label] = set().union(*(cases.get(str(Path(temp, path)), set()) for path in label_files))
    return names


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
    requests = {}
    blind = []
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
            requests[owner] = [request for req in found for request in (req, {**req, "Arch": "arm64"})]
        else:
            # A custom rig selects its cases when it runs, so no census says which cases it runs;
            # but a case that no tracked test file declares runs in none.
            blind.append(owner)
    by_action = defaultdict(set)
    if requests:
        order = [owner for owner, reqs in requests.items() for _ in reqs]
        output = subprocess.check_output(
            ["go", "run", "./bazel/casecap/census/main.go"],
            input="".join(compact(req) + "\n" for reqs in requests.values() for req in reqs),
            env={**os.environ, "GOWORK": "off", "GO111MODULE": "off"},
            cwd=root,
            text=True,
        )
        for owner, line in zip(order, output.splitlines(), strict=True):
            by_action[owner].update(json.loads(line)["Names"])
    missing = {label: sorted(expected[label] - seen) for label, seen in by_action.items()}
    missing.update({label: sorted(expected[label]) for label in blind})
    declared = None
    for label, names in missing.items():
        if names and declared is None:
            try:
                declared = declared_go_cases(root)
            except Refused as error:
                declared = error
        for name in names:
            where = f"{label} go {compact([name])}"
            if isinstance(declared, Refused):
                # A stale row can hide a later case of its name from the cap check: never pass blind.
                problems.append(f"{where}: stale row check failed: {declared}")
            elif name in declared:
                # A tracked test file still declares the case, so the prune command keeps its row.
                if label not in blind:
                    warnings.append(f"{where}: stale row: remove it")
            else:
                # The case is gone: a later case of its name would run under the row with no cap check.
                problems.append(
                    f"{where}: stale row: no tracked *_test.go declares {name}; remove it with `{PRUNE}`"
                )
    if base is None:
        return
    capped = []
    for label, seen in by_action.items():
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
        wanted.setdefault(
            source_label, [file for req in requests.get(source_label, ()) for file in req["Files"]],
        )
    try:
        base_names, failure = base_go_names(root, base, wanted, requests), ""
    except Refused as error:
        base_names, failure = {}, f" (the base census failed: {error})"
    for (label, _, case), cap, (source_label, _, source_case) in capped:
        if json.loads(source_case)[0] not in base_names.get(source_label, ()):
            problems.append(
                f"{label} go {case}: no case at the change base for cap {cap}; "
                f"use at most {DEFAULT} seconds{failure}"
            )
