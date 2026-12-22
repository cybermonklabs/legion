"""Write or check the lists of libraries and test twins in go_vet targets.

The inputs from bazel/tree-aggregates.sh are the mode, the query outputs for
packages, Go targets, visibility, binaries, race or tagged tests and Go
sources, and the directories whose BUILD.bazel files declare go_vet.
"""

import ast
import json
import os
import sys
from pathlib import Path
from typing import NamedTuple

def order(label):
    """buildifier's order of a list of labels: this package's first, then by package and name."""
    package, _, name = label.partition(":")
    return (0 if label.startswith(":") else 1, package, name)


def under(directory, names):
    return [p for p in names if directory == "" or p == directory or p.startswith(directory + "/")]


def items(labels):
    return "".join(f'        "{label}",\n' for label in sorted(labels, key=order))


def nested(directory, package):
    """Whether package, at or under directory, is in a Go module of its own below directory: a
    directory on the way down from directory to package, or package itself, holds a go.mod.
    directory itself is never nested, whatever go.mod it holds."""
    base = Path(directory)
    for part in Path(package).relative_to(directory).parts:
        base /= part
        if (base / "go.mod").is_file():
            return True
    return False


def module_packages(directory, packages):
    """Every package of packages under directory outside a Go module of its own below it."""
    return [p for p in under(directory, packages) if not nested(directory, p)]


def differs(want, have):
    """What the list lacks and what it holds beyond want, or None when it holds exactly want."""
    lacks, extra = sorted(want - have, key=order), sorted(have - want, key=order)
    if not lacks and not extra:
        return None
    return "; ".join(([f"it lacks {', '.join(lacks)}"] if lacks else []) +
                     ([f"it holds {', '.join(extra)}, which is none of them"] if extra else []))


def short_label(directory, package, name):
    """The label of name in package as written in directory's BUILD.bazel."""
    if package == directory:
        return f":{name}"
    if package.rsplit("/", 1)[-1] == name:
        return f"//{package}"
    return f"//{package}:{name}"


def scope_packages(directory, scope, packages):
    """(the packages of a go_vet's scope, the patterns of it that name none): "..." is every package
    under directory outside a Go module of its own below it, "<dir>/..." each of those under dir, and
    "<dir>" the package of that directory."""
    in_module = module_packages(directory, packages)
    chosen, empty = set(), []
    for pattern in scope:
        if pattern == "...":
            named = in_module
        elif pattern.endswith("/..."):
            base = f"{directory}/{pattern[:-4]}"
            named = [p for p in in_module if p == base or p.startswith(base + "/")]
        else:
            named = [p for p in in_module if p == f"{directory}/{pattern}"]
        if not named:
            empty.append(pattern)
        chosen.update(named)
    return chosen, empty


class VetCall(NamedTuple):
    name: str
    keywords: dict
    after_name: int


def vet_calls(text, path):
    """Each go_vet call of a BUILD.bazel's text, parsed as the Python its Starlark is: its name, its
    keyword arguments, and the 0-based line after its name argument, where a missing list goes."""
    calls = []
    for node in ast.walk(ast.parse(text, filename=str(path))):
        if isinstance(node, ast.Call) and isinstance(node.func, ast.Name) and node.func.id == "go_vet":
            keywords = {kw.arg: kw for kw in node.keywords}
            if "name" in keywords:
                calls.append(VetCall(ast.literal_eval(keywords["name"].value), keywords, keywords["name"].value.end_lineno))
            else:
                calls.append(VetCall(f"<the go_vet at line {node.lineno}>", keywords, node.lineno))
    return calls


def vet_libraries(directory, package, kinds, visible, embeds, problems):
    """The labels a go_vet of directory names for package's own compiles: each go_library visible to
    directory, and for one that is not, a main package's private library, the go_binary targets of
    the package visible to directory that embed it (but one with gotags of its own, which the query
    left out)."""
    labels = [short_label(directory, package, n) for n in kinds.get("go_library", []) if f"//{package}:{n}" in visible]
    for hidden in [n for n in kinds.get("go_library", []) if f"//{package}:{n}" not in visible]:
        binaries = [n for n in kinds.get("go_binary", [])
                    if f"//{package}:{n}" in visible and f"//{package}:{hidden}" in embeds.get(f"//{package}:{n}", set())]
        if not binaries:
            problems.append(f"//{package}:{hidden} is visible to no go_vet of //{directory}, and no go_binary of its "
                            f"package that //{directory} sees embeds it: make one of them visible to //{directory}")
        labels += [short_label(directory, package, n) for n in binaries if short_label(directory, package, n) not in labels]
    return labels


def race_or_tagged_twins(labels):
    """The twins of the go_test targets labels names, each a race or tagged build: a go_test macro's
    twin is `<its name>_vet`, and a wrapper's inner, `<its name>_inner`, carries its build."""
    twins = set()
    for label in labels:
        package, _, name = label.partition(":")
        twins.add(f"{package}:{name.removesuffix('_inner')}_vet")
    return twins


def vet_lists(directory, path, text, packages, vet_targets, visible, embeds, unplain):
    """(text with each go_vet's lists written, [(name, attribute, labels it must hold, labels it
    holds)], problems) for the go_vet calls of directory's BUILD.bazel."""
    lines = text.splitlines(keepends=True)
    lists, problems, replacements = [], [], []
    calls = vet_calls(text, path)
    if not calls:
        problems.append(f"{path} declares no go_vet: take //{directory} out of VET_TREES in bazel/tree-aggregates.sh")
    for call in calls:
        where = f"//{directory}:{call.name}"
        if "scope" not in call.keywords:
            problems.append(f"{where} names no scope")
            continue
        chosen, empty = scope_packages(directory, ast.literal_eval(call.keywords["scope"].value), packages)
        if empty:
            problems.append(f"{where}'s scope patterns {', '.join(empty)} name no Go package of its module")
        twins = ast.literal_eval(call.keywords["twins"].value) if "twins" in call.keywords else "every"
        if twins not in ("every", "race_or_tagged"):
            problems.append(f"{where}'s twins is {twins}, not every or race_or_tagged")
            continue
        wanted = {
            "data": [short_label(directory, p, n) for p in sorted(chosen) for n in vet_targets.get(p, {}).get("go_test", [])
                     if n.endswith("_vet") and (twins == "every" or f"//{p}:{n}" in unplain)],
            "libraries": [label for p in sorted(chosen)
                          for label in vet_libraries(directory, p, vet_targets.get(p, {}), visible, embeds, problems)],
        }
        for attr, labels in wanted.items():
            written = f"    {attr} = [\n" + items(labels) + "    ],\n"
            keyword = call.keywords.get(attr)
            if keyword is None:
                if labels:
                    lists.append((call.name, attr, labels, set()))
                    replacements.append(((call.after_name, call.after_name - 1), written))
                continue
            if not isinstance(keyword.value, ast.List):
                problems.append(f"{where}'s {attr} is no list of labels")
                continue
            have = {ast.literal_eval(element) for element in keyword.value.elts}
            lists.append((call.name, attr, labels, have))
            replacements.append(((keyword.lineno - 1, keyword.value.end_lineno - 1), written))
    for (first, last), new in sorted(replacements, reverse=True):
        lines[first:last + 1] = [new]
    return "".join(lines), lists, problems


def undeclared_go_files(vet_trees, sources):
    """The .go files under the VET_TREES directories, testdata, the directories go ignores (a name
    that starts with . or _) and each Go module of its own below a tree (a directory with a go.mod,
    which go's ./... from the tree does not reach; VET_TREES names such a module itself where nogo
    vets it) left out, that are no source of a Go target there: sources holds the labels of those
    targets' source files."""
    declared = {label[2:].replace(":", "/", 1) for label in sources}
    undeclared = set()
    for tree in vet_trees:
        for root, dirs, files in os.walk(tree):
            dirs[:] = [d for d in dirs if d != "testdata" and not d.startswith((".", "_"))
                       and not os.path.isfile(os.path.join(root, d, "go.mod"))]
            undeclared.update(f"{root}/{name}" for name in files if name.endswith(".go") and f"{root}/{name}" not in declared)
    return sorted(undeclared)


def main(argv):
    mode, packages_file, vet_targets_file, vet_visible_file, embeds_file, unplain_file, sources_file = argv[:7]
    vet_trees = argv[7:]
    packages = sorted({line.strip() for line in Path(packages_file).read_text().splitlines() if not line.startswith("@")})

    # `<kind> rule //<package>:<name>` for each go_library, go_test and go_binary under a VET_TREES
    # directory; `<directory> //<package>:<name>` for each go_library and go_binary visible to that
    # directory; each go_binary under them as Bazel's streamed_jsonproto query output gives it, for
    # its embed; and the label of each go_test under them whose own build is a race or tagged one.
    vet_targets = {}
    for line in Path(vet_targets_file).read_text().splitlines():
        kind, _, label = line.split(" ")
        package, _, name = label[2:].partition(":")
        vet_targets.setdefault(package, {}).setdefault(kind, []).append(name)
    vet_visible = {}
    for line in Path(vet_visible_file).read_text().splitlines():
        directory, label = line.split(" ")
        vet_visible.setdefault(directory, set()).add(label)
    embeds = {}
    for line in Path(embeds_file).read_text().splitlines():
        rule = json.loads(line)["rule"]
        embed = next((a.get("stringListValue", []) for a in rule.get("attribute", []) if a.get("name") == "embed"), [])
        embeds[rule["name"]] = {label.removeprefix("@@") for label in embed}
    binaries = sum(len(kinds.get("go_binary", [])) for kinds in vet_targets.values())
    if len(embeds) != binaries:
        print(f"::error::the query of the go_binary targets under {' '.join(vet_trees)} gave the embed of {len(embeds)} of "
              f"their {binaries}, so which library each embeds is unknown")
        return 1
    unplain = race_or_tagged_twins(Path(unplain_file).read_text().split())
    sources = Path(sources_file).read_text().split()
    if not sources:
        print(f"::error::the query of the sources of the Go targets under {' '.join(vet_trees)} gave none, so which .go file nothing vets is unknown")
        return 1

    failed = False
    for directory in vet_trees:
        path = Path(directory, "BUILD.bazel")
        if directory not in packages or not path.is_file():
            print(f"::error::{directory} is no Bazel package with a BUILD.bazel, so it declares no go_vet: take it out of VET_TREES in bazel/tree-aggregates.sh")
            failed = True
            continue
        text = path.read_text()
        wanted, lists, problems = vet_lists(directory, path, text, packages, vet_targets, vet_visible.get(directory, set()), embeds, unplain)
        for problem in problems:
            print(f"::error file={path}::{problem}")
            failed = True
        if wanted == text:
            continue
        if mode == "write":
            path.write_text(wanted)
            print(f"wrote the lists of the go_vet targets of //{directory}")
            continue
        for name, attr, labels, have in lists:
            difference = differs(set(labels), have)
            what = "the go_library targets" if attr == "libraries" else "the vet twins of the go_test targets"
            if difference is not None:
                print(f"::error file={path}:://{directory}:{name}'s {attr} is not {what} of its scope ({difference}): run bazel/tree-aggregates.sh")
        print(f"::error file={path}::the go_vet lists of {path} are not in the form bazel/tree-aggregates.sh writes them: run it")
        failed = True
    for file in undeclared_go_files(vet_trees, sources):
        print(f"::error file={file}::{file} is in no Go target's srcs, so nogo vets nothing of it: if its //go:build line "
              "needs a tag that no `# gazelle:build_tags` line of its package's BUILD.bazel or of one above it declares, "
              "add that line to its package's BUILD.bazel "
              "(docs/testing/a-go-change-commits-the-build-files-gazelle-writes.md) and run `bazel run //:gazelle`, then "
              "bazel/tree-aggregates.sh")
        failed = True
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
