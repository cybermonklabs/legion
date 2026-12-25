#!/usr/bin/env python3
"""The build-tag sets a module's derived vets run under, read off its Go files' build constraints.

bazel/go/go_build_tags.py derives the same sets with `go list` as its oracle, which needs the Go
toolchain and a minute of listings, so a vet cannot ask it while Bazel loads its packages. This
reads the constraints as text instead: every set it prints is a choice of the tags the module's
packages declare (`# gazelle:build_tags`), and between them the sets satisfy the constraint of
every file that any choice of those tags can satisfy. `<name>_tag_sets` then checks the sets it
printed against what go list compiles (go_build_tags.py --covers), so a set this misses is named
by a test rather than left to a vet that never reads the file.

A name the module declares is a variable here. Any other name a constraint uses (a platform, a Go
release, cgo, a tag of go_build_tags.py's NOT_TAGS) is unknown, and a formula holding one can be
true or false whatever the tags are: such a formula asks for no set of its own, and asks for none
to be dropped either (MAYBE below).

Usage: vet_tag_matrix.py <input.json>, whose object maps a module's directory to
{"tags": [declared tag], "files": [path of a Go file, relative to the workspace]}. It prints
{"<module>": ["<tag>,<tag>", ...]} on standard output.
"""

import itertools
import json
import sys
from pathlib import Path

TRUE, FALSE, MAYBE = True, False, None


def tokens(line: str) -> list:
    """`line`, a build-constraint expression, as a list of its names and its operators."""
    out, name = [], ""
    index = 0
    while index < len(line):
        two = line[index:index + 2]
        char = line[index]
        if two in ("&&", "||"):
            if name:
                out.append(name)
                name = ""
            out.append(two)
            index += 2
            continue
        if char.isspace() or char in "()!,":
            if name:
                out.append(name)
                name = ""
            if not char.isspace():
                out.append(char)
            index += 1
            continue
        name += char
        index += 1
    if name:
        out.append(name)
    return out


class Parser:
    """A build-constraint expression as go/build reads it, in three-valued logic.

    `//go:build` takes `!`, `&&`, `||` and parentheses. The older `// +build` line takes a space
    for or and a comma for and, which `old` turns into the same tree.
    """

    def __init__(self, words: list):
        self.words, self.at = words, 0

    def peek(self):
        return self.words[self.at] if self.at < len(self.words) else None

    def take(self):
        word = self.peek()
        self.at += 1
        return word

    def expression(self):
        value = self.conjunction()
        while self.peek() == "||":
            self.take()
            value = ("or", value, self.conjunction())
        return value

    def conjunction(self):
        value = self.unary()
        while self.peek() == "&&":
            self.take()
            value = ("and", value, self.unary())
        return value

    def unary(self):
        if self.peek() == "!":
            self.take()
            return ("not", self.unary())
        if self.peek() == "(":
            self.take()
            value = self.expression()
            if self.peek() == ")":
                self.take()
            return value
        word = self.take()
        return ("name", word) if word else ("const", MAYBE)


def parse(line: str):
    words = tokens(line)
    return Parser(words).expression() if words else ("const", TRUE)


def old(line: str):
    """A `// +build` line: its space-separated options are ored, each option's comma-separated
    terms anded."""
    options = []
    for option in line.split():
        terms = [("not", ("name", term[1:])) if term.startswith("!") else ("name", term)
                 for term in option.split(",") if term]
        if not terms:
            continue
        value = terms[0]
        for term in terms[1:]:
            value = ("and", value, term)
        options.append(value)
    if not options:
        return ("const", TRUE)
    value = options[0]
    for option in options[1:]:
        value = ("or", value, option)
    return value


def _not(value):
    return MAYBE if value is MAYBE else not value


def _and(left, right):
    if left is FALSE or right is FALSE:
        return FALSE
    return MAYBE if MAYBE in (left, right) else TRUE


def _or(left, right):
    if left is TRUE or right is TRUE:
        return TRUE
    return MAYBE if MAYBE in (left, right) else FALSE


def evaluate(tree, on: set, known: set):
    """The value of `tree` where each name of `known` is a declared tag, true where `on` holds it,
    and every other name is unknown."""
    kind = tree[0]
    if kind == "const":
        return tree[1]
    if kind == "name":
        name = tree[1]
        return (name in on) if name in known else MAYBE
    if kind == "not":
        return _not(evaluate(tree[1], on, known))
    if kind == "and":
        return _and(evaluate(tree[1], on, known), evaluate(tree[2], on, known))
    return _or(evaluate(tree[1], on, known), evaluate(tree[2], on, known))


def constraint(path: Path):
    """The file's whole constraint, as go/build reads its header: its `//go:build` line where it
    has one, else its `// +build` lines anded, and no constraint at all where it has neither."""
    new, olds = None, []
    for raw in path.read_text(encoding="utf-8-sig", errors="replace").splitlines():
        line = raw.strip()
        if line.startswith("//go:build"):
            if new is None:
                new = line[len("//go:build"):].strip()
        elif line.startswith("//") and line[2:].strip().startswith("+build"):
            olds.append(line[2:].strip()[len("+build"):].strip())
        elif line and not line.startswith("//") and not line.startswith("/*"):
            break
    if new is not None:
        return parse(new)
    if not olds:
        return ("const", TRUE)
    value = old(olds[0])
    for line in olds[1:]:
        value = ("and", value, old(line))
    return value


def possible(tree, on: set, known: set) -> bool:
    return evaluate(tree, on, known) is not FALSE


def _off_choices(names: list):
    """Every subset of `names`, fewest off first, each sorted, so a set that drops less comes
    first and the choice is the same on every machine."""
    for size in range(len(names) + 1):
        for chosen in itertools.combinations(names, size):
            yield set(chosen)


def matrix(tags: list, files: list) -> list:
    """The tag sets covering `files`, each a list of the tags that are on.

    The first set holds every declared tag. A file no set so far can satisfy takes the fewest tags
    off that satisfy it: it extends a later set where that keeps every file that set was added for,
    and else becomes a set of its own. So a module whose files need one tag off and another on gets
    one set for each such file, and a module whose off tags never meet gets one set for them all.
    """
    known = set(tags)
    first = set(tags)
    sets, held = [], []
    trees = [constraint(Path(path)) for path in files]
    for tree in trees:
        if evaluate(tree, first, known) is not FALSE:
            continue
        names = sorted(name for name in _names(tree) if name in known)
        if not any(possible(tree, first - off, known) for off in _off_choices(names)):
            continue
        taken = False
        for index, chosen in enumerate(sets):
            if possible(tree, chosen, known):
                held[index].append(tree)
                taken = True
                break
        if taken:
            continue
        for index, chosen in enumerate(sets):
            for off in _off_choices(sorted(name for name in names if name in chosen)):
                if not off or not possible(tree, chosen - off, known):
                    continue
                if all(possible(other, chosen - off, known) for other in held[index]):
                    sets[index] = chosen - off
                    held[index].append(tree)
                    taken = True
                    break
            if taken:
                break
        if taken:
            continue
        for off in _off_choices(names):
            if off and possible(tree, first - off, known):
                sets.append(first - off)
                held.append([tree])
                break
    return [sorted(first)] + [sorted(chosen) for chosen in sets]


def _names(tree) -> set:
    if tree[0] == "name":
        return {tree[1]}
    if tree[0] == "const":
        return set()
    return set().union(*[_names(part) for part in tree[1:]])


def main() -> None:
    if len(sys.argv) != 2:
        raise SystemExit("usage: vet_tag_matrix.py <input.json>")
    request = json.loads(Path(sys.argv[1]).read_text())
    out = {}
    for module, entry in request.items():
        tags = sorted(entry["tags"])
        out[module] = [",".join(chosen) for chosen in matrix(tags, sorted(entry["files"]))]
    json.dump(out, sys.stdout, sort_keys=True)


if __name__ == "__main__":
    main()
