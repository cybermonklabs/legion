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
from casecap.prune_stale import COMMAND as PRUNE, Refused, declared_go_cases, run_census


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


def given_test_files(graph, labels):
    """The tracked *_test.go files that reach the labels through any rule. A custom rig can build
    no other test file, since its build reads only its inputs."""
    return sorted(
        path_of(label) for label in graph.sources(graph.deps(labels)) if label.endswith("_test.go")
    )


def declared_in(root, files):
    """The Go cases that each test file declares, as the census in root reads them; a path that is
    not absolute is under root."""
    cases = {file: set() for file in files}
    if not files:
        return cases
    if missing := [file for file in files if not (Path(root) / file).is_file()]:
        raise Refused(f"{missing[0]} is not in the working tree")
    output = run_census(root, ["-declared"], b"".join(os.fsencode(file) + b"\0" for file in files))
    for line in output.splitlines():
        file, _, name = line.decode().rpartition("\t")
        cases[file].add(name)
    return cases


def base_declared(root, base, directories, names):
    """Those of names that a tracked *_test.go at base declares, in the directories, or anywhere when
    directories is None. git grep finds the files that hold a name as a word, and the census reads them
    from base."""
    paths = (
        [":(top,glob)**/*_test.go"] if directories is None
        else [f":(top,glob){directory}/*_test.go" if directory else ":(top,glob)*_test.go"
              for directory in sorted(directories)]
    )
    found = subprocess.run(
        ["git", "grep", "-l", "-z", "-F", "-w", *(arg for name in sorted(names) for arg in ("-e", name)),
         base, "--", *paths],
        cwd=root, capture_output=True, check=False,
    )
    if found.returncode == 1:
        return set()
    if found.returncode != 0:
        raise Refused(f"git grep exited {found.returncode}: {found.stderr.decode(errors='replace').strip()}")
    files = [entry.decode().removeprefix(f"{base}:") for entry in found.stdout.split(b"\0") if entry]
    if any("\n" in file for file in files):
        raise Refused("a test file at the change base has a line break in its path")
    blobs = subprocess.run(
        ["git", "cat-file", "--batch"], cwd=root, capture_output=True, check=False,
        input="".join(f"{base}:{file}\n" for file in files).encode(),
    )
    if blobs.returncode != 0:
        raise Refused(f"git cat-file exited {blobs.returncode}: {blobs.stderr.decode(errors='replace').strip()}")
    with tempfile.TemporaryDirectory() as temp:
        rest = blobs.stdout
        for file in files:
            header, _, rest = rest.partition(b"\n")
            fields = header.split()
            if len(fields) != 3 or fields[1] != b"blob":
                raise Refused(f"git cat-file did not give {base}:{file}: {header.decode(errors='replace')}")
            size = int(fields[2])
            (Path(temp) / file).parent.mkdir(parents=True, exist_ok=True)
            (Path(temp) / file).write_bytes(rest[:size])
            rest = rest[size + 1:]
        return names & set().union(*declared_in(root, [str(Path(temp) / file) for file in files]).values())


def base_scope(graph, label):
    """The directories whose test files at the change base hold the cases that label could run: those
    of the test files it is given now, so a file renamed in its directory counts, or its package for a
    target the change deletes. None, meaning any directory, for a target given no test file."""
    if label not in graph.rules:
        return {label[2:].partition(":")[0]}
    return {posixpath.dirname(file) for file in given_test_files(graph, [label])} or None


def check_rig_caps(graph, root, rows, runs, base, before, problems):
    """A custom rig has no census, so a capped case that it may run now keeps its cap only where a
    test file that the row's source target is given declared the source case at the change base."""
    scopes = defaultdict(list)
    scope_of = {}
    for label, names in runs.items():
        for name in sorted(names):
            key = (label, "go", compact([name]))
            row = rows[key]
            if row.cap <= DEFAULT:
                continue
            source = key if key in before else row.source
            if source is None or source not in before:
                continue
            if source[0] not in scope_of:
                scope = base_scope(graph, source[0])
                scope_of[source[0]] = None if scope is None else frozenset(scope)
            scopes[scope_of[source[0]]].append((key, row.cap, json.loads(source[2])[0]))
    for scope, capped in scopes.items():
        try:
            found = base_declared(root, base, scope, {name for _, _, name in capped})
        except (OSError, Refused) as error:
            for (label, _, case), _, _ in capped:
                problems.append(f"{label} go {case}: the cases at the change base are not read: {error}")
            continue
        for (label, _, case), cap, name in capped:
            if name not in found:
                problems.append(
                    f"{label} go {case}: no case at the change base for cap {cap}; use at most {DEFAULT} seconds"
                )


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
    rigs = {}
    blind = []
    tests = set(graph.tests())
    for owner in sorted(selected & (tests | shards.keys())):
        labels = sorted({owner} & tests | {*shards[owner]})
        try:
            found = [go_census_request(graph, root, label) for label in labels]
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
        elif given := given_test_files(graph, labels):
            # A custom rig selects its cases when it runs, so no census says which cases it runs;
            # but it runs only cases that the test files it is given declare.
            rigs[owner] = given
        else:
            # A rig given no test file may run any case that a tracked test file declares.
            blind.append(owner)
    by_action = defaultdict(set)
    if requests:
        output = subprocess.check_output(
            ["go", "run", "./bazel/casecap/census/main.go"],
            input="".join(compact(req) + "\n" for _, req in requests),
            env={**os.environ, "GOWORK": "off", "GO111MODULE": "off"},
            cwd=root,
            text=True,
        )
        for (owner, _), line in zip(requests, output.splitlines(), strict=True):
            answer = json.loads(line)
            by_action[owner].update(answer["Names"])
    rig_runs = {}
    if rigs:
        try:
            cases = declared_in(root, sorted(set().union(*rigs.values())))
            rig_runs = {label: set().union(*(cases[file] for file in given)) for label, given in rigs.items()}
        except Refused as error:
            problems.extend(
                f"{label} go {compact([name])}: the cases of the custom rig are not read: {error}"
                for label in rigs for name in sorted(expected[label])
            )
    missing = {label: sorted(expected[label] - seen) for label, seen in [*by_action.items(), *rig_runs.items()]}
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
    # A row's cap is kept only for a case that ran at the change base.
    runs = {label: expected[label] & seen for label, seen in rig_runs.items()}
    if not isinstance(declared, Refused):
        runs.update({label: expected[label] & (declared or set()) for label in blind})
    check_rig_caps(graph, root, rows, runs, base, before, problems)
    base_names = {}
    for label, seen in by_action.items():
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
