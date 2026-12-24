#!/usr/bin/env python3
"""casecap_move.py BASE [OLD=NEW ...]

Run from the repository root of a tree whose change base is BASE, with bazel on PATH. For each
package the per-case cap check of bazel/test-case-exceptions.tsv reads (the packages of the Go
actions bazel/casecap/stale.py selects for the change from BASE), it takes each public Go test
action's census as stale.py takes it (bazel/casecap/census over go_request, amd64 and arm64) and
puts each Go row on the action whose census holds its case:

- a row whose action holds its case stays as it is;
- a row whose case another action of the package holds moves there, its cap unchanged, with from
  naming the row it had at BASE (a row already moved keeps the from it has, and a row moved back
  to its place at BASE takes none);
- a row of a case named OLD in an OLD=NEW argument moves the same way to the action that holds
  NEW, under the name NEW;
- a row of a case no action of the package holds is removed.

A row of an action whose census stale.py does not take (no wrapper.sh, a rig, a generated source)
stays as it is.

It rewrites bazel/test-case-exceptions.tsv and each changed fragment under
bazel/casecap/fragments, removes a fragment whose last row went, and prints each action that gains
its first row or loses its last, whose case_caps declaration then changes by hand. GRAPH=<file>
reuses or saves the bazel query answer."""

import collections
import json
import os
import re
import subprocess
import sys
from pathlib import Path

sys.path.insert(0, "bazel")
from bazel_patterns import RuleGraph  # noqa: E402
from casecap.graph import (  # noqa: E402
    EXCEPTIONS,
    FRAGMENTS,
    HEADER,
    Row,
    compact,
    fragment_text,
    read_rows,
    route,
)
from casecap.seed import go_request  # noqa: E402
from casecap.stale import changed_go_actions  # noqa: E402
from size_ratchet import public_tests  # noqa: E402

WRAPPER = "//bazel/go:wrapper.sh"


def runs_wrapper(graph, chain):
    for rule in chain:
        if WRAPPER in graph.values(rule, "srcs") or any(WRAPPER in arg for arg in graph.values(rule, "args")):
            return True
        for entry in graph.rules[rule].attrs.get("env", {}).get("stringDictValue", ()):
            if WRAPPER in entry["value"]:
                return True
    return False


def package_of(label):
    return label[2:].partition(":")[0]


def census(graph, root, labels):
    requests = []
    for label in sorted(labels):
        chain = route(graph, label)
        if not runs_wrapper(graph, chain):
            continue
        req = go_request(graph, label, chain, "amd64")
        if not req or not req["Files"] or any(not file or not (root / file).is_file() for file in req["Files"]):
            continue
        requests.extend((req, {**req, "Arch": "arm64"}))
    output = subprocess.check_output(
        ["go", "run", "./bazel/casecap/census/main.go"],
        input="".join(compact(req) + "\n" for req in requests),
        env={**os.environ, "GOWORK": "off", "GO111MODULE": "off"},
        cwd=root,
        text=True,
    )
    seen = {req["Label"]: set() for req in requests}
    for req, line in zip(requests, output.splitlines(), strict=True):
        seen[req["Label"]].update(compact([name]) for name in json.loads(line))
    return seen


def family(label):
    package, _, name = label[2:].partition(":")
    return package, re.sub(r"_shard_[0-9]+$", "", name)


def main():
    base = sys.argv[1]
    renames = {compact([old]): compact([new]) for old, new in (arg.split("=", 1) for arg in sys.argv[2:])}
    root = Path(".").resolve()
    words = subprocess.check_output(["git", "diff", "--name-status", "--no-renames", "-z", base, "HEAD", "--"], cwd=root).decode().rstrip("\0").split("\0")
    changes = dict(zip(words[1::2], words[::2], strict=True)) if words != [""] else {}
    graph = RuleGraph.load(os.environ.get("GRAPH"))
    head = read_rows((root / EXCEPTIONS).read_bytes(), EXCEPTIONS)
    before = read_rows(subprocess.check_output(["git", "show", f"{base}:{EXCEPTIONS}"], cwd=root), f"{base}:{EXCEPTIONS}")
    expected = collections.defaultdict(set)
    for label, runner, case in head:
        if runner == "go":
            expected[label].add(case)
    selected = changed_go_actions(graph, expected, changes)
    packages = {package_of(label) for label in selected}
    actions = {label for label in public_tests(graph) if package_of(label) in packages}
    seen = census(graph, root, actions)
    holders = collections.defaultdict(set)
    for label, cases in seen.items():
        for case in cases:
            holders[(package_of(label), case)].add(label)

    moved, removed, ambiguous, kept = [], [], [], 0
    result = {}
    for current, row in sorted(head.items()):
        label, runner, case = current
        if runner != "go" or label not in seen:
            result[current] = row
            continue
        if case in seen.get(label, ()):
            result[current] = row
            kept += 1
            continue
        wanted = renames.get(case, case)
        found = holders.get((package_of(label), wanted), set())
        if len(found) > 1:
            same = {other for other in found if family(other) == family(label)}
            found = same if len(same) == 1 else found
        if not found:
            removed.append(current)
            continue
        if len(found) > 1:
            ambiguous.append((current, sorted(found)))
            result[current] = row
            continue
        target = (next(iter(found)), runner, wanted)
        origin = row.source or current
        if origin not in before:
            raise SystemExit(f"{current}: no row at {base} to name as its from ({origin})")
        result[target] = Row(row.cap, None if target == origin else origin)
        moved.append((current, target))

    collisions = collections.Counter(key for key in result)
    if any(count > 1 for count in collisions.values()):
        raise SystemExit("two rows land on one action and case")

    lines = [HEADER]
    for (label, runner, case), row in sorted(result.items()):
        origin = "-" if row.source is None else compact([row.source[0], row.source[1], json.loads(row.source[2])])
        lines.append(f"{label}\t{runner}\t{case}\t{row.cap}\t{origin}")
    (root / EXCEPTIONS).write_text("\n".join(lines) + "\n")

    def by_label(rows):
        out = collections.defaultdict(dict)
        for (label, runner, case), row in rows.items():
            if runner == "go" and package_of(label) in packages:
                out[label][case] = row.cap
        return out

    old, new = by_label(head), by_label(result)
    declarations = []
    for label in sorted(old.keys() | new.keys()):
        if old.get(label) == new.get(label):
            continue
        package, _, name = label[2:].partition(":")
        fragment = root / FRAGMENTS / package / f"{name}.tsv"
        if new.get(label):
            fragment.parent.mkdir(parents=True, exist_ok=True)
            fragment.write_text(fragment_text(new[label]))
        else:
            fragment.unlink(missing_ok=True)
        if bool(old.get(label)) != bool(new.get(label)):
            declarations.append((label, "gains its first row" if new.get(label) else "loses its last row"))

    print(f"packages {len(packages)}, actions {len(actions)}, rows kept {kept}, moved {len(moved)}, removed {len(removed)}, ambiguous {len(ambiguous)}")
    for current, target in moved:
        if current[2] != target[2]:
            print("RENAMED", current, "->", target)
    for current in removed:
        print("REMOVED", current)
    for current, found in ambiguous:
        print("AMBIGUOUS", current, found)
    for label, what in declarations:
        print("DECLARATION", label, what)


if __name__ == "__main__":
    main()
