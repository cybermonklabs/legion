#!/usr/bin/env python3
"""The statements a shared seed helper sends, read from the Go source at this commit, for
measure/read.py. Never merged.

Usage: measure/seed_sql.py <repository root> <json out>

The shared seed helper is packages/envoy/internal/dispatch/legion/legiontest (Seed, Write,
SeedOneTree, WriteOneTreeCases), with the store code it calls to write: workflowstore's PutPlan and
PutStep, and legion's QueueLockObservations. Each SQL string literal of legiontest's files is a
helper statement, and so is each literal of those three functions and of the functions of their
own package that they call, transitively. For each package that imports legiontest, a helper statement is ambiguous when the
same statement is a literal of that package's own code too: its .go files, or the non-test files of
a package it imports directly, other than legiontest. A normalized statement is lower case, with
comments removed, whitespace collapsed to one space, and no trailing semicolon.
"""
import json
import pathlib
import re
import sys
import warnings

warnings.filterwarnings("ignore", category=DeprecationWarning)

HELPER = "packages/envoy/internal/dispatch/legion/legiontest"
HELPER_CALLEES = {"packages/envoy/internal/dispatch/workflowstore": ["PutPlan", "PutStep"],
                  "packages/envoy/internal/dispatch/legion": ["QueueLockObservations"]}
FUNC = re.compile(r"^func (?:\([^)]*\) )?([A-Za-z_][A-Za-z0-9_]*)[\[(]", re.M)
LITERAL = re.compile(r'`([^`]*)`|"((?:[^"\\\n]|\\.)*)"')
SQL_START = re.compile(r"^(select|insert|update|delete|with|copy|lock|alter|create|drop|truncate|merge|call)\b")
IMPORT = re.compile(r'"(github\.com/sjawhar/(?:envoy|legion/daemon)/[^"]+)"')
MODULES = [("github.com/sjawhar/legion/daemon/", "packages/daemon/"), ("github.com/sjawhar/envoy/", "packages/envoy/")]


def normalize(sql):
    sql = re.sub(r"--[^\n]*", " ", sql)
    sql = re.sub(r"\s+", " ", sql).strip().lower()
    return sql.rstrip(";").rstrip()


def text_literals(source):
    found = set()
    for m in LITERAL.finditer(source):
        text = m.group(1) if m.group(1) is not None else m.group(2).encode().decode("unicode_escape", errors="replace")
        norm = normalize(text)
        if SQL_START.match(norm) and len(norm) > 12:
            found.add(norm)
    return found


def literals(paths):
    found = set()
    for path in paths:
        found |= text_literals(path.read_text(encoding="utf-8", errors="replace"))
    return found


def called_literals(paths, roots):
    """The literals of the functions roots and of the functions of the same package they call,
    transitively. A function's body runs from its `func` line to the next top-level `func`."""
    bodies = {}
    for path in paths:
        source = path.read_text(encoding="utf-8", errors="replace")
        heads = list(FUNC.finditer(source))
        for i, m in enumerate(heads):
            bodies.setdefault(m.group(1), "")
            bodies[m.group(1)] += source[m.start():heads[i + 1].start() if i + 1 < len(heads) else len(source)]
    seen, todo = set(), list(roots)
    while todo:
        name = todo.pop()
        if name in seen or name not in bodies:
            continue
        seen.add(name)
        todo += [n for n in re.findall(r"\b([A-Za-z_][A-Za-z0-9_]*)\(", bodies[name]) if n in bodies and n not in seen]
    found = set()
    for name in seen:
        found |= text_literals(bodies[name])
    return found


def go_files(root, rel, tests):
    path = root / rel
    if path.is_file():
        return [path]
    if not path.is_dir():
        return []
    return [p for p in sorted(path.glob("*.go")) if tests or not p.name.endswith("_test.go")]


def directory_of(import_path):
    for prefix, directory in MODULES:
        if import_path.startswith(prefix):
            return directory + import_path[len(prefix):]
    return None


def main():
    root, out = pathlib.Path(sys.argv[1]), pathlib.Path(sys.argv[2])
    helper = literals(go_files(root, HELPER, False))
    for callee, roots in HELPER_CALLEES.items():
        helper |= called_literals(go_files(root, callee, False), roots)
    packages = {}
    for path in sorted(root.glob("packages/**/*.go")):
        if "legiontest\"" not in path.read_text(encoding="utf-8", errors="replace"):
            continue
        rel = str(path.parent.relative_to(root))
        if rel == HELPER or rel in packages:
            continue
        own_files = go_files(root, rel, True)
        imports = set()
        for f in own_files:
            imports |= {directory_of(i) for i in IMPORT.findall(f.read_text(encoding="utf-8", errors="replace"))}
        imports.discard(None)
        imports.discard(HELPER)
        imports.discard(rel)
        own = literals(own_files)
        for directory in sorted(imports):
            own |= literals(go_files(root, directory, False))
        packages[rel] = {"ambiguous": sorted(helper & own), "imports": sorted(imports)}
    out.write_text(json.dumps({"helper": sorted(helper), "packages": packages}, indent=1) + "\n")
    print(f"{len(helper)} helper statements; packages that call the helper: {len(packages)}")
    for rel, p in packages.items():
        print(rel, "ambiguous", len(p["ambiguous"]))


if __name__ == "__main__":
    main()
