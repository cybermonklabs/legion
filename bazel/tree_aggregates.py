"""The program of bazel/tree-aggregates.sh, whose header says what each aggregate holds and why.

It runs from the repository's root, and takes the mode (write or check), the file of the packages
`bazel query --output=package //...` printed, the file of the go_library, go_binary and go_test
targets under the GO_TREES and VET_TREES directories as `bazel query --output=label_kind` printed
them, and then the TREES, the GO_TREES, the CONTEXT_TREES and the VET_TREES directories and the
VET_SUBSETS lines, each list ended by a -- but the last.
"""

import sys
from pathlib import Path
from typing import NamedTuple

HEADER = (
    "# The all_files of every package under this directory, for the tests that read the whole tree:\n"
    "# bazel/tree-aggregates.sh writes the list, and bazel/test-inventory.sh holds it to the packages\n"
    "# under this directory.\n"
    "# keep\n"
)
CONTEXT_HEADER = (
    "# The context_files of every package under this directory, for the image targets whose builds copy\n"
    "# it whole: bazel/tree-aggregates.sh writes the list, and bazel/test-inventory.sh holds it to the\n"
    "# packages under this directory.\n"
    "# keep\n"
)
GO_HEADER = (
    "# The go_files (bazel/go/defs.bzl) of every package under this directory outside a Go module of\n"
    "# its own below it, and go_tree_srcs, for the steps that read or type-check the directory's\n"
    "# packages: bazel/tree-aggregates.sh writes the list, and bazel/test-inventory.sh holds it to\n"
    "# those packages.\n"
    "# keep\n"
)
GO_SRCS_HEADER = (
    "# What go_tree's globs miss: the files the Go packages under this directory outside a Go module\n"
    "# of its own below it embed, and the sources of every package of this repository they import.\n"
    "# bazel/tree-aggregates.sh writes the list, and bazel/test-inventory.sh holds it to those\n"
    "# packages' go_library targets.\n"
    "# keep\n"
)
GO_SRCS_LOAD = 'load("//bazel/go:srcs.bzl", "go_srcs")  # keep\n'
VET_HEADER = (
    "# Every go_test, and the library or main binary, of each Go package under this directory outside a\n"
    "# Go module of its own below it, which the go_vet tests build under each tag set, so that nogo vets\n"
    "# each package (bazel/go/vet.bzl): bazel/tree-aggregates.sh writes the list, and\n"
    "# bazel/test-inventory.sh holds it to those targets.\n"
    "# keep\n"
)
VET_SUBSET_HEADER = (
    "# The part of go_vet_targets a go_vet test builds under a tag set of its own: the packages its\n"
    "# line of VET_SUBSETS in bazel/tree-aggregates.sh names. bazel/tree-aggregates.sh writes the list,\n"
    "# and bazel/test-inventory.sh holds it to those targets.\n"
    "# keep\n"
)
GO_ALL_HEADER = (
    "# The go_all_files (bazel/go/defs.bzl), every Go file and no other, of every package under this\n"
    "# directory outside a Go module of its own below it, for the steps that read only Go files:\n"
    "# bazel/tree-aggregates.sh writes the list, and bazel/test-inventory.sh holds it to those packages.\n"
    "# keep\n"
)


class Block(NamedTuple):
    """One aggregate of a BUILD.bazel: its rule and name, the labels it lists, the block as this
    program writes it, and what the labels are, for a message."""

    rule: str
    name: str
    labels: list[str]
    written: str
    what: str


def order(label):
    """buildifier's order of a list of labels: this package's first, then by package and name."""
    package, _, name = label.partition(":")
    return (0 if label.startswith(":") else 1, package, name)


def under(directory, names):
    return [p for p in names if directory == "" or p == directory or p.startswith(directory + "/")]


def items(labels):
    return "".join(f'        "{label}",\n' for label in sorted(labels, key=order))


def tree_labels(tree, names, files="all_files"):
    """The all_files, or the files named, of each package names lists that is under tree."""
    return [f":{files}" if p == tree else f"//{p}:{files}" for p in under(tree, names)]


def block(labels, header=HEADER, name="tree", testonly=False):
    return (header + f'filegroup(\n    name = "{name}",\n' + ("    testonly = True,\n" if testonly else "") +
            "    srcs = [\n" + items(labels) + "    ],\n"
            '    visibility = ["//visibility:public"],\n)\n')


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


def go_label(directory, package, name):
    """The label of the target name of package, as a BUILD.bazel of directory writes it."""
    if package == directory:
        return f":{name}"
    if package.rsplit("/", 1)[-1] == name:
        return f"//{package}"
    return f"//{package}:{name}"


def go_srcs_labels(directory, names, go_targets):
    """The go_library of each Go package names lists, a main package's go_binary in place of its
    library."""
    labels = []
    for package in names:
        if package not in go_targets:
            continue
        kinds = go_targets[package]
        for name in sorted(kinds.get("go_binary") or kinds.get("go_library", [])):
            labels.append(go_label(directory, package, name))
    return labels


def matches(directory, package, patterns):
    """Whether package matches a pattern of patterns, each relative to directory: a package, or a
    directory/... for every package at or under that directory."""
    relative = package[len(directory) + 1:] if package != directory else ""
    return any(relative == pattern.removesuffix("/...") or
               (pattern.endswith("/...") and relative.startswith(pattern.removesuffix("...")))
               for pattern in patterns)


def go_vet_labels(directory, names, go_targets):
    """Every go_test of each package names lists, which the go_test macro makes visible to the
    list (bazel/go/vet.bzl, VET_VISIBILITY), and the package's own build: its go_library, or for a
    main package the go_binary named for its directory, which embeds its library (Gazelle makes a
    main package's go_library private), and each go_binary of the list's own package."""
    labels = []
    for package in names:
        kinds = go_targets.get(package, {})
        binaries = kinds.get("go_binary", [])
        base = package.rsplit("/", 1)[-1]
        if package == directory:
            builds = binaries + kinds.get("go_library", [])
        elif binaries:
            builds = [base] if base in binaries else []
            builds += [name for name in kinds.get("go_library", []) if not name.endswith("_lib")]
        else:
            builds = kinds.get("go_library", [])
        labels += [go_label(directory, package, name) for name in sorted(builds) + sorted(kinds.get("go_test", []))]
    return labels


def go_srcs_block(labels):
    return (GO_SRCS_HEADER + 'go_srcs(\n    name = "go_tree_srcs",\n'
            "    deps = [\n" + items(labels) + "    ],\n)\n")


def find(lines, rule, name):
    """(start, end) of the block of rule named name, its comment lines above included, or None."""
    for at in range(len(lines) - 1):
        if lines[at] == f"{rule}(\n" and lines[at + 1] == f'    name = "{name}",\n':
            start = at
            while start > 0 and lines[start - 1].startswith("#"):
                start -= 1
            end = next(i for i in range(at, len(lines)) if lines[i] == ")\n") + 1
            return start, end
    return None


def held(text, rule, name):
    """The quoted labels the block of rule named name holds now, or an empty set without one."""
    lines = text.splitlines(keepends=True)
    found = find(lines, rule, name)
    if found is None:
        return set()
    return {line.strip().strip(",").strip('"') for line in lines[found[0]:found[1]] if line.startswith('        "')}


def splice(text, new, rule, name):
    """text with its block of rule named name replaced by new, or new appended when it has none."""
    lines = text.splitlines(keepends=True)
    found = find(lines, rule, name)
    if found is not None:
        return "".join(lines[:found[0]]) + new + "".join(lines[found[1]:])
    return text.rstrip("\n") + "\n\n" + new


def with_load(text):
    """text with go_srcs loaded: after its last load line, or first when it has none."""
    lines = text.splitlines(keepends=True)
    if any(line.startswith("load(") and '"go_srcs"' in line for line in lines):
        return text
    loads = [i for i, line in enumerate(lines) if line.startswith("load(")]
    at = loads[-1] + 1 if loads else 0
    return "".join(lines[:at]) + GO_SRCS_LOAD + ("" if loads else "\n") + "".join(lines[at:])


def differs(want, have):
    """What the list lacks and what it holds beyond want, or None when it holds exactly want."""
    lacks, extra = sorted(want - have, key=order), sorted(have - want, key=order)
    if not lacks and not extra:
        return None
    return "; ".join(([f"it lacks {', '.join(lacks)}"] if lacks else []) +
                     ([f"it holds {', '.join(extra)}, which is none of them"] if extra else []))


def main(argv):
    mode, packages_file, go_targets_file = argv[:3]
    rest = argv[3:]
    split = rest.index("--")
    trees, rest = rest[:split], rest[split + 1:]
    split = rest.index("--")
    go_trees, rest = rest[:split], rest[split + 1:]
    split = rest.index("--")
    context_trees, rest = rest[:split], rest[split + 1:]
    split = rest.index("--")
    vet_trees, vet_subsets = rest[:split], [spec.split() for spec in rest[split + 1:]]
    packages = sorted({line.strip() for line in Path(packages_file).read_text().splitlines() if not line.startswith("@")})

    # `<kind> rule //<package>:<name>` for each go_library, go_binary and go_test under a GO_TREES or
    # VET_TREES directory.
    go_targets = {}
    for line in Path(go_targets_file).read_text().splitlines():
        kind, _, label = line.split(" ")
        if kind in ("go_library", "go_binary", "go_test"):
            package, _, name = label[2:].partition(":")
            go_targets.setdefault(package, {}).setdefault(kind, []).append(name)

    failed = False
    for kind, names, directories in (("tree", "TREES", trees), ("context_tree", "CONTEXT_TREES", context_trees),
                                     ("go_tree", "GO_TREES", go_trees), ("go_vet", "VET_TREES", vet_trees)):
        for directory in directories:
            if directory not in packages:
                print(f"::error::{directory or '//'} is no Bazel package, so it holds no {kind}: give it a BUILD.bazel, or take it out of {names} in bazel/tree-aggregates.sh")
                failed = True
                continue
            path = Path(directory, "BUILD.bazel") if directory else Path("BUILD.bazel")
            text = path.read_text()
            where = directory or "the repository"
            if kind == "tree":
                labels = tree_labels(directory, packages)
                blocks = [Block("filegroup", kind, labels, block(labels), f"the all_files of every package under {where}")]
            elif kind == "context_tree":
                labels = tree_labels(directory, packages, "context_files")
                blocks = [Block("filegroup", kind, labels, block(labels, CONTEXT_HEADER, kind),
                                f"the context_files of every package under {where}")]
            elif kind == "go_vet":
                outside = f"under {where} outside a Go module of its own below it"
                in_module = module_packages(directory, packages)
                labels = go_vet_labels(directory, in_module, go_targets)
                blocks = [Block("filegroup", "go_vet_targets", labels, block(labels, VET_HEADER, "go_vet_targets", testonly=True),
                                f"the go_test targets and the library or binary of every Go package {outside}")]
                for _, name, *patterns in (spec for spec in vet_subsets if spec[0] == directory):
                    part = go_vet_labels(directory, [p for p in in_module if matches(directory, p, patterns)], go_targets)
                    blocks.append(Block("filegroup", name, part, block(part, VET_SUBSET_HEADER, name, testonly=True),
                                        f"the go_test targets and the library or binary of each Go package of {' '.join(patterns)}"))
            else:
                outside = f"under {where} outside a Go module of its own below it"
                in_module = module_packages(directory, packages)
                srcs = go_srcs_labels(directory, in_module, go_targets)
                files = [":go_tree_srcs"] + tree_labels(directory, in_module, "go_files")
                go_all = tree_labels(directory, in_module, "go_all_files")
                blocks = [Block("go_srcs", "go_tree_srcs", srcs, go_srcs_block(srcs),
                                f"the go_library targets of every Go package {outside}"),
                          Block("filegroup", kind, files, block(files, GO_HEADER, kind),
                                f"go_tree_srcs and the go_files of every package {outside}"),
                          Block("filegroup", "go_all_tree", go_all, block(go_all, GO_ALL_HEADER, "go_all_tree"),
                                f"the go_all_files of every package {outside}")]
            wanted = text
            for each in blocks:
                wanted = splice(wanted, each.written, each.rule, each.name)
            if kind == "go_tree":
                wanted = with_load(wanted)
            if wanted == text:
                continue
            if mode == "write":
                path.write_text(wanted)
                print("wrote " + " and ".join(f"//{directory}:{each.name}" for each in blocks))
                continue
            for each in blocks:
                difference = differs(set(each.labels), held(text, each.rule, each.name))
                if difference is not None:
                    print(f"::error file={path}:://{directory}:{each.name} is not {each.what} ({difference}): run bazel/tree-aggregates.sh")
                elif splice(text, each.written, each.rule, each.name) != text:
                    print(f"::error file={path}:://{directory}:{each.name} holds {each.what}, "
                          f"but not in the form this script writes (its comment or its attributes): run bazel/tree-aggregates.sh")
            if kind == "go_tree" and with_load(text) != text:
                print(f"::error file={path}::{path} does not load go_srcs, the rule of //{directory}:go_tree_srcs: run bazel/tree-aggregates.sh")
            failed = True
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
