#!/usr/bin/env python3
"""The build-tag sets a module's derived vets run under, read off its Go files' build constraints.

bazel/go/go_build_tags.py derives the same sets with `go list` as its oracle, which needs the Go
toolchain and a minute of listings, so a vet cannot ask it while Bazel loads its packages. This
reads the constraints as text instead, for the platforms the vets actually check (the goos/goarch
pairs the request names): every set it prints is a choice of the tags the module's packages
declare (`# gazelle:build_tags`), and between them the sets build, on each platform that builds
it, every file some choice of those tags builds there. `<name>_tag_sets` then checks the sets it
printed against what `go list` compiles (go_build_tags.py --covers), so a set this misses is
named by a test rather than left to a vet that never reads the file.

One rule holds the reading: it decides the tags the build settles, and refuses any constraint
that names a built-in it cannot decide, by the words of the constraint.

So each name is read as the go command reads it for that build: a declared tag is on only in a
set that holds it; a platform name (a GOOS, a GOARCH, `unix`) is decided by the platform; `gc` is
on and the sanitizer tags off; `cgo` is on where a C toolchain is registered, which the
darwin_arm64 variants have none of; a `go1.<n>` is on for go1.1 up to the release go.work pins,
so `go1.0` and a later release are off; an architecture feature tag (`amd64.v1`, `arm64.v8.0`)
takes the toolchain's default, since nothing here sets GOAMD64 or GOARM64; and a tag no package
declares is off, so a file under one asks for no set and `go_build_tags.py --covers` is what
names it. A file's own name suffix (`_linux`, `_amd64`, `_linux_amd64`) is read too.

The directive itself is matched as go/build matches it: the comment whose text is exactly
`go:build` followed by a space or the end of the line. So `//go:buildable` and `// go:build x`
are ordinary comments, which neither become a directive nor hide the real one below them, and a
directive-looking line inside a `/* ... */` block is no directive either.

Anything else the go command supplies itself, such as a `goexperiment.<name>` or an architecture
feature this does not model, stops the read (Unmodelled, refuse_undecidable). The refusal reads
the whole expression, not the part an evaluation would reach: `linux || goexperiment.<name>` is
true on Linux by its first term, and a reading that stopped there would pass on the branch that
writes it and refuse only once another change made the second term matter. So such a file fails
the branch that adds it, never a later merge.

Usage: vet_tag_matrix.py <input.json>, whose object maps a module's directory to
{"tags": [declared tag], "files": [path of a Go file, relative to the workspace],
"platforms": [[goos, goarch], ...], "release": <the go1.<n> go.work pins>}. It prints
{"<module>": ["<tag>,<tag>", ...]} on standard output. bazel/go/vet-tag-matrix.test.sh holds its
cases.
"""

import itertools
import json
import sys
from pathlib import Path

TRUE, FALSE = True, False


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
    """A build-constraint expression as go/build reads it, as a tree of and/or/not/name/const.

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
        return ("name", word) if word else ("const", TRUE)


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


GOOS = frozenset({
    "aix", "android", "darwin", "dragonfly", "freebsd", "hurd", "illumos", "ios", "js", "linux",
    "nacl", "netbsd", "openbsd", "plan9", "solaris", "wasip1", "windows", "zos",
})
GOARCH = frozenset({
    "386", "amd64", "amd64p32", "arm", "arm64", "arm64be", "armbe", "loong64", "mips", "mips64",
    "mips64le", "mips64p32", "mips64p32le", "mipsle", "ppc", "ppc64", "ppc64le", "riscv",
    "riscv64", "s390", "s390x", "sparc", "sparc64", "wasm",
})
UNIX = frozenset({
    "aix", "android", "darwin", "dragonfly", "freebsd", "hurd", "illumos", "ios", "linux",
    "netbsd", "openbsd", "solaris",
})
# What the build settles beyond the tags and the platform. The vets build with the Go rules'
# ordinary settings: the gc toolchain, no sanitizer, and cgo where a C toolchain is registered,
# which the darwin_arm64 variants have none of (bazel/go/vet.bzl). The go command's own
# architecture feature tags take the defaults the toolchain ships, since nothing in this
# repository sets GOAMD64, GOARM64 or their kin.
NOT_SET_BY_THE_BUILD = frozenset({"gccgo", "race", "msan", "asan", "ignore"})
ARCHITECTURE_FEATURES = {
    "amd64": {"v1": True, "v2": False, "v3": False, "v4": False},
    "arm64": {"v8.0": True, "v8.1": False, "v8.2": False, "v8.3": False, "v8.4": False,
              "v8.5": False, "v8.6": False, "v8.7": False, "v8.8": False, "v8.9": False,
              "v9.0": False, "v9.1": False, "v9.2": False, "v9.3": False, "v9.4": False,
              "v9.5": False},
}

class Unmodelled(Exception):
    """A build constraint names something this reading cannot decide."""


def decidable(name: str, tags: set) -> bool:
    """Whether this reading can give `name` a value for a build.

    A name the module's packages declare, a platform name, a name the build settles and a
    `go1.<n>` or architecture feature this models are decidable; anything else the go command
    supplies itself, such as a `goexperiment.<name>` or a feature this does not model, is not. A
    plain name no package declares is decidable: it is a tag the vet does not pass, so it is off.
    """
    if name in tags or name in GOOS or name in GOARCH:
        return True
    if name in ("unix", "gc", "cgo") or name in NOT_SET_BY_THE_BUILD:
        return True
    if name.startswith("go1."):
        return name[len("go1."):].isdigit()
    if "." not in name:
        return True
    architecture, _, feature = name.partition(".")
    return feature in ARCHITECTURE_FEATURES.get(architecture, {})


def refuse_undecidable(tree, tags: set) -> None:
    """Raise Unmodelled where the constraint names anything this reading cannot decide.

    The whole expression is read, not the part an evaluation would reach: `linux || <undecidable>`
    is true on Linux by its first term alone, and a reading that stopped there would pass on the
    branch that writes it and refuse only once another change made the second term matter.
    """
    for name in sorted(names_of(tree)):
        if not decidable(name, tags):
            raise Unmodelled(name)

def _name_value(name: str, on: set, goos: str, goarch: str, release: int):
    """Whether a build with the tags `on`, for goos/goarch, makes `name` true.

    A tag the vet does not pass is false, as it is for the go command, so a file under a name no
    package declares asks for no set here; `go_build_tags.py --covers` is what names such a file.
    A name the go command supplies itself and this reading cannot decide raises Unmodelled, so a
    file under it fails the branch that adds it rather than the merge that meets it.
    """
    if name in GOOS:
        return name == goos
    if name in GOARCH:
        return name == goarch
    if name == "unix":
        return goos in UNIX
    if name == "gc":
        return True
    if name == "cgo":
        return goos != "darwin"
    if name in NOT_SET_BY_THE_BUILD:
        return False
    if name.startswith("go1."):
        rest = name[len("go1."):]
        if not rest.isdigit():
            raise Unmodelled(name)
        # The go command's release tags run go1.1 .. go1.<release>, so go1.0 is no release and a
        # build satisfies none above the one go.work pins.
        return 1 <= int(rest) <= release
    if "." in name:
        architecture, _, feature = name.partition(".")
        features = ARCHITECTURE_FEATURES.get(architecture)
        if features is None and architecture not in GOARCH:
            raise Unmodelled(name)
        if architecture != goarch:
            return False
        if features is None or feature not in features:
            raise Unmodelled(name)
        return features[feature]
    return name in on

def evaluate(tree, on: set, goos: str, goarch: str, release: int) -> bool:
    """Whether a build of goos/goarch with the tags `on` compiles a file whose constraint is
    `tree`, as far as the constraint says: a file name's own platform suffix is `suffix_platform`,
    and nothing else here decides."""
    kind = tree[0]
    if kind == "const":
        return bool(tree[1])
    if kind == "name":
        return _name_value(tree[1], on, goos, goarch, release)
    if kind == "not":
        return not evaluate(tree[1], on, goos, goarch, release)
    if kind == "and":
        return (evaluate(tree[1], on, goos, goarch, release) and
                evaluate(tree[2], on, goos, goarch, release))
    return (evaluate(tree[1], on, goos, goarch, release) or
            evaluate(tree[2], on, goos, goarch, release))

def suffix_platform(path: Path, goos: str, goarch: str) -> bool:
    """Whether goos/goarch builds a file of this name: the go command reads `_<goos>`,
    `_<goarch>` and `_<goos>_<goarch>` before the extension, after any `_test`."""
    parts = path.name[:-len(".go")].split("_")
    if len(parts) > 1 and parts[-1] == "test":
        parts = parts[:-1]
    if len(parts) > 2 and parts[-2] in GOOS and parts[-1] in GOARCH:
        return parts[-2] == goos and parts[-1] == goarch
    if len(parts) > 1 and parts[-1] in GOOS:
        return parts[-1] == goos
    if len(parts) > 1 and parts[-1] in GOARCH:
        return parts[-1] == goarch
    return True


def source(path: Path) -> str:
    """The file's text, with no line ending translated.

    Python's text mode turns `\r\n` and a lone `\r` into `\n` as it reads, before any split of
    ours sees the bytes, and the go command does neither: a lone carriage return inside a comment
    stays in its line. So the bytes are read and decoded here, and a byte-order mark is dropped as
    go/build drops one."""
    try:
        text = path.read_bytes().decode("utf-8")
    except UnicodeDecodeError as broken:
        raise SystemExit("vet_tag_matrix.py: %s is no UTF-8 Go source (%s), so its build "
                         "constraint cannot be read; the go command refuses such a file too"
                         % (path, broken))
    return text[1:] if text.startswith("\ufeff") else text


def lines(text: str) -> list:
    """`text` as the Go scanner reads its lines: a line ends at a line feed, and a carriage
    return before that feed belongs to the line ending, not to the line. Python's splitlines()
    ends a line at more characters than that, U+2028, U+2029, U+0085, a form feed and a vertical
    tab among them, so a comment holding one of those would read here as two lines and in Go as
    one, and the part that looked like a header would end the header early."""
    return [line[:-1] if line.endswith("\r") else line for line in text.split("\n")]


def header_lines(text: str) -> list:
    """The lines of a Go file's header, as go/build's parseFileHeader reads it: blank lines, line
    comments and block comments, up to the first text that is no comment, which is the package
    clause. A `/* ... */` licence block is part of the header, so a `//go:build` line after one
    is still a build constraint, which a reader that stopped at the block's second line would
    miss."""
    out, in_block = [], False
    for raw in lines(text):
        line = raw.strip()
        if not in_block:
            if line.startswith("//"):
                out.append(line)
        rest = line
        while rest:
            if in_block:
                end = rest.find("*/")
                if end < 0:
                    rest = ""
                    break
                in_block, rest = False, rest[end + 2:].strip()
            elif rest.startswith("//"):
                rest = ""
            elif rest.startswith("/*"):
                in_block, rest = True, rest[2:].strip()
            else:
                return out
    return out


_DIRECTIVE = "//go:build"


def build_expression(line: str):
    """The expression of a `//go:build` directive on `line`, or None where the line carries none.

    go/build takes the comment whose text is exactly `go:build` followed by a space or the end of
    the line, so `//go:buildable` is an ordinary comment, and so is `// go:build x`, whose text
    starts with a space. A line that only looks like the directive must neither become one nor
    hide the real one below it.
    """
    if not line.startswith(_DIRECTIVE):
        return None
    rest = line[len(_DIRECTIVE):]
    if rest and rest[0] not in (" ", "\t"):
        return None
    return rest.strip()


def constraint(path: Path):
    """The file's whole constraint, as go/build reads its header: its `//go:build` line where it
    has one, else its `// +build` lines anded, and no constraint at all where it has neither."""
    new, olds = None, []
    for line in header_lines(source(path)):
        expression = build_expression(line)
        if expression is not None:
            if new is None:
                new = expression
        elif line[2:].strip().startswith("+build"):
            olds.append(line[2:].strip()[len("+build"):].strip())
    if new is not None:
        return parse(new)
    if not olds:
        return ("const", TRUE)
    value = old(olds[0])
    for line in olds[1:]:
        value = ("and", value, old(line))
    return value


def _off_choices(names: list):
    """Every subset of `names`, fewest off first, each sorted, so a set that drops less comes
    first and the choice is the same on every machine."""
    for size in range(len(names) + 1):
        for chosen in itertools.combinations(names, size):
            yield set(chosen)


def wanted(path: Path, tree, first: set, platforms: list, release: int) -> list:
    """The platforms of `platforms` that build `path` under some choice of the declared tags, so
    the sets must build it there. A file the platform never builds, and a file under a name no
    set can turn on, such as a tag no package declares, wants nothing."""
    names = sorted(names_of(tree))
    out = []
    for goos, goarch in platforms:
        if not suffix_platform(path, goos, goarch):
            continue
        if any(evaluate(tree, first - off, goos, goarch, release) for off in _off_choices(names)):
            out.append((goos, goarch))
    return out


def matrix(tags: list, files: list, platforms: list, release: int) -> list:
    """The tag sets covering `files` on each platform of `platforms`, each a list of tags that
    are on.

    The first set holds every declared tag. A file a platform builds and no set so far builds
    there takes the fewest tags off that build it: it extends a later set where that keeps every
    file that set was added for, on the platform it was added for, and else becomes a set of its
    own. So a module whose files disagree about which tag is off gets a set for each, and a
    module whose off tags never meet gets one set for them all.
    """
    first = set(tags)
    sets, held = [], []
    for path in files:
        tree = constraint(Path(path))
        refuse_undecidable(tree, first)
        names = sorted(name for name in names_of(tree) if name in first)
        for goos, goarch in wanted(Path(path), tree, first, platforms, release):
            if evaluate(tree, first, goos, goarch, release):
                continue
            taken = False
            for index, chosen in enumerate(sets):
                if evaluate(tree, chosen, goos, goarch, release):
                    held[index].append((tree, goos, goarch))
                    taken = True
                    break
            if taken:
                continue
            for index, chosen in enumerate(sets):
                for off in _off_choices(sorted(name for name in names if name in chosen)):
                    if not off or not evaluate(tree, chosen - off, goos, goarch, release):
                        continue
                    if all(evaluate(other, chosen - off, os_, arch, release) for other, os_, arch in held[index]):
                        sets[index] = chosen - off
                        held[index].append((tree, goos, goarch))
                        taken = True
                        break
                if taken:
                    break
            if taken:
                continue
            for off in _off_choices(names):
                if off and evaluate(tree, first - off, goos, goarch, release):
                    sets.append(first - off)
                    held.append([(tree, goos, goarch)])
                    break
    return [sorted(first)] + [sorted(chosen) for chosen in sets]


def names_of(tree) -> set:
    if tree[0] == "name":
        return {tree[1]}
    if tree[0] == "const":
        return set()
    return set().union(*[names_of(part) for part in tree[1:]])


def main() -> None:
    if len(sys.argv) != 2:
        raise SystemExit("usage: vet_tag_matrix.py <input.json>")
    request = json.loads(Path(sys.argv[1]).read_text())
    out = {}
    for module, entry in request.items():
        tags = sorted(entry["tags"])
        platforms = [tuple(pair) for pair in entry["platforms"]]
        release = int(entry["release"])
        try:
            out[module] = [",".join(chosen)
                           for chosen in matrix(tags, sorted(entry["files"]), platforms, release)]
        except Unmodelled as unmodelled:
            raise SystemExit(
                "vet_tag_matrix.py: a Go file of %s has a build constraint naming `%s`, which the "
                "go command settles and this reading does not model. Add it to bazel/go/"
                "vet_tag_matrix.py (ARCHITECTURE_FEATURES or _name_value) so a vet set can be "
                "derived for it." % (module, unmodelled))
    json.dump(out, sys.stdout, sort_keys=True)


if __name__ == "__main__":
    main()
