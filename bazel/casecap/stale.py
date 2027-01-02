"""Check existing allowances against the source census of changed Go actions."""

import json
import os
import posixpath
import subprocess
from collections import defaultdict

from bazel_patterns import path_of
from casecap.go_census import go_request
from casecap.graph import DEFAULT, case_owners, compact, route, transitive_readers
from casecap.prune_stale import COMMAND as PRUNE, Refused, declared_go_cases


def changed_go_actions(graph, actions, changes, owners=None):
    """A direct source edge, or its package if the latest graph has lost the edge; and a custom rig
    that reads a changed file, through a go_srcs or rig_binaries provider too."""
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
    changed = [source for source in graph.dependents if path_of(source) in changes]
    for source in changed:
        if path_of(source) in source_paths:
            selected.update(transitive_readers(graph, source) & actions.keys())
    readers = (transitive_readers(graph, *changed, providers=True) & actions.keys()) - selected
    if readers:
        selected |= custom_rigs(graph, readers, case_owners(graph) if owners is None else owners)
    return selected


def wrapped(graph, label):
    """Whether the Go wrapper runs the test binary of label, so that a census lists its cases."""
    return any(
        "//bazel/go:wrapper.sh" in graph.values(rule, "srcs")
        or any("//bazel/go:wrapper.sh" in arg for arg in graph.values(rule, "args"))
        or any(
            "//bazel/go:wrapper.sh" in entry["value"]
            for entry in graph.rules[rule]
            .attrs.get("env", {})
            .get("stringDictValue", ())
        )
        for rule in route(graph, label)
    )


def custom_rigs(graph, labels, owners):
    """Each of labels that no census covers: a part that it runs, itself if it is a test or one of
    its shards, runs its Go test binary without the Go wrapper, so it selects its cases when it runs."""
    tests = set(graph.tests())
    parts = defaultdict(set)
    for part, owner in owners.items():
        parts[owner].add(part)
    return {
        label
        for label in labels
        if (runs := ({label} | parts[label]) & tests)
        and not all(wrapped(graph, part) for part in runs)
    }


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


def go_census_request(graph, root, label):
    # Custom shell and model rigs select their native test binary and flags at
    # execution time. Do not mistake a data binary for their complete census.
    if not wrapped(graph, label):
        return None
    chain = route(graph, label)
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
    selected = changed_go_actions(graph, expected, changes, owners) | (
        {owners.get(label, label) for label in additional} & expected.keys()
    )
    if any(path.endswith("_test.go") for path in changes):
        capped = defaultdict(int)
        for (label, runner, _), row in rows.items():
            if runner == "go" and row.cap > DEFAULT:
                capped[label] += 1
        rigs = custom_rigs(graph, capped.keys(), owners)
        selected |= rigs
        print(
            "test case ratchet: a Go test file changed, so each custom rig with a capped Go row is "
            f"checked for stale rows: {len(rigs)} rigs, {sum(capped[label] for label in rigs)} capped rows"
        )
    shards = defaultdict(list)
    for label, owner in owners.items():
        shards[owner].append(label)
    requests = []
    files = {}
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
            files[owner] = [file for req in found for file in req["Files"]]
            requests.extend(
                (owner, request)
                for req in found
                for request in (req, {**req, "Arch": "arm64"})
            )
        else:
            # A custom rig selects its cases when it runs, so no census says which cases it runs;
            # but a case that no tracked test file declares runs in none.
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
    # A row's cap is kept only for a case that ran at the change base. A custom rig has no census of
    # the cases it runs, so its caps are not checked here.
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
