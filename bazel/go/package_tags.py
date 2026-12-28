#!/usr/bin/env python3
"""The build tags that can change each Go package of this repository, read off the BUILD files.

A tag changes a package when a file of it names the tag in its build constraint, or when a package that it imports
names it. bazel/go/library.bzl and bazel/go/vet.bzl give the list to each go_library and vet twin, and
//bazel/patches:rules_go-own-tags.patch takes every other tag of ours out of the target's configuration. So one build
of the package serves every tag set that chooses the same files. Third-party packages have no list: no file of one
names a tag of ours, so rules_go builds them without all of them.

A package declares its own tags as `# gazelle:build_tags <tag>`. A tag that Gazelle and the vets' tag sets must not
take, because the package's files name it only after a `!`, is declared as `# reads_build_tags <tag>`. The files of the
package's go_library say which of those the library names, and `deps` and `embed` say what it imports.

A list may hold a tag too many: that costs a build and changes no result. A tag too few would leave a file out, so a
package that this cannot read gets no list and keeps every tag, as does each package that imports it, and
//bazel/go/internal/packagetags:packagetags_test compares the lists with the constraints and imports of the Go files.

Usage: package_tags.py <workspace> <packages.json>
packages.json lists [package, Go module] pairs. Prints {"library": {package: [tag]}, "test": {package: [tag]},
"own": [tag], "read": [file that decided a list]}.
"""

import ast
import json
import re
import sys
from pathlib import Path

import go_build_tags
import vet_tag_matrix

DIRECTIVE = re.compile(r"#\s*(?:gazelle:build_tags|reads_build_tags)\s+(\S.*)")


def declared_tags(text: str) -> set:
    names = {name.strip() for line in text.splitlines() if (found := DIRECTIVE.fullmatch(line.strip()))
             for name in found[1].split(",")}
    return {name for name in names - go_build_tags.NOT_TAGS - {""}
            if not go_build_tags.NOT_TAG_PATTERN.fullmatch(name)}


class Package:
    def __init__(self, workspace: Path, name: str):
        self.name, self.directory = name, workspace / name
        self.build = next(path for path in (self.directory / "BUILD.bazel", self.directory / "BUILD") if path.is_file())
        text = self.build.read_text()
        self.declared = declared_tags(text)
        self.tree = ast.parse(text)
        self.libraries, self.tests, self.aliases = [], [], []
        for call in ast.walk(self.tree):
            if not isinstance(call, ast.Call) or not isinstance(call.func, ast.Name):
                continue
            attributes = {keyword.arg: keyword.value for keyword in call.keywords}
            if call.func.id == "go_library":
                self.libraries.append(attributes)
            elif call.func.id == "alias":
                self.aliases.append(attributes)
            elif "deps" in attributes or "embed" in attributes:
                self.tests.append(attributes)

    def strings(self, value) -> set:
        """The strings an attribute's value can hold: where a name stands for some of them, every one of the file."""
        nodes = list(ast.walk(value))
        called = {node.func.id for node in nodes if isinstance(node, ast.Call) and isinstance(node.func, ast.Name)}
        if any(isinstance(node, ast.Name) and node.id not in called | {"True", "False", "None"} for node in nodes):
            nodes = list(ast.walk(self.tree))
        return {node.value for node in nodes if isinstance(node, ast.Constant) and isinstance(node.value, str)}

    def imports(self, targets: list, attributes: tuple) -> set:
        """The packages of this repository whose targets `attributes` of `targets` name."""
        found = set()
        for target in targets:
            for attribute in attributes:
                for label in self.strings(target[attribute]) if attribute in target else ():
                    label = re.sub(r"^@{0,2}//", "//", label)
                    if label.startswith("//") and label != "//conditions:default":
                        found.add(label[2:].partition(":")[0])
        return found - {self.name}

    def library_tags(self) -> tuple:
        """(the declared tags that a file of a go_library names, the files read)."""
        if not self.declared:
            return set(), []
        named, read = set(), []
        for library in self.libraries:
            for source in self.strings(library["srcs"]) if "srcs" in library else ():
                if not source.endswith(".go"):
                    continue
                path = self.directory / source.lstrip(":")
                if not path.is_file():
                    return self.declared, read
                read.append(str(path))
                named |= vet_tag_matrix._names(vet_tag_matrix.constraint(path))
        return named & self.declared, read


def closure(packages: dict, own: dict) -> dict:
    """The tags of each library and of the libraries it imports; no entry where one of them is unknown."""
    imports = {name: package.imports(package.libraries, ("deps", "embed")) | package.imports(package.aliases, ("actual",))
               for name, package in packages.items()}
    known = {name for name, package in packages.items() if package.libraries or package.aliases}
    while True:
        unknown = {name for name in known if not imports[name] <= known}
        if not unknown:
            break
        known -= unknown
    tags = {name: set(own[name]) for name in known}
    changed = True
    while changed:
        changed = False
        for name in known:
            more = set().union(*(tags[dep] for dep in imports[name])) - tags[name]
            if more:
                tags[name] |= more
                changed = True
    return tags


def tags(workspace: Path, names: list) -> dict:
    packages = {name: Package(workspace, name) for name in names}
    own, read = {}, [str(package.build) for package in packages.values()]
    for name, package in packages.items():
        own[name], files = package.library_tags()
        read += files
    library = closure(packages, own)
    test = {}
    for name, package in packages.items():
        imports = package.imports(package.tests, ("deps", "embed"))
        if package.tests and imports <= library.keys() and (name in library or not package.libraries):
            test[name] = package.declared.union(library.get(name, ()), *(library[dep] for dep in imports))
    return {
        "library": {name: sorted(found) for name, found in sorted(library.items()) if packages[name].libraries},
        "test": {name: sorted(found) for name, found in sorted(test.items())},
        "own": sorted(set().union(*(package.declared for package in packages.values()))),
        "read": sorted(read),
    }


def main() -> None:
    listing = json.loads(Path(sys.argv[2]).read_text())
    json.dump(tags(Path(sys.argv[1]), [name for name, module in listing if module]), sys.stdout)


if __name__ == "__main__":
    main()
