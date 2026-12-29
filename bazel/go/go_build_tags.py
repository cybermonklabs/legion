#!/usr/bin/env python3
"""The tag sets a vet of a Go module for a platform runs under, so that between them they
compile every file of the module that platform builds under some choice of tags.

A tag adds files to a package and a negated tag takes them out, so no one `-tags` list compiles
both a `//go:build feature` file and a `//go:build !feature` one, and a list kept by hand falls
behind the module the day a new tag lands: `go vet -tags A,B ./...` passes over a file outside
that list and stays green, since it never read the file. This prints the sets instead, read off
the module's own files, one per line, each as the whole go flag that selects it: `-tags=A,B`,
and `-tags=` for the set with no tag. No line is ever empty, since a shell's command
substitution drops trailing empty lines and with them a last set with no tag:

    (
        cd packages/envoy || exit
        flags=$(python3 ../../bazel/go/go_build_tags.py . darwin arm64) || exit
        rc=0
        while IFS= read -r flag; do
            GOOS=darwin GOARCH=arm64 go vet "$flag" ./... || rc=1
        done <<< "$flags"
        [ "$rc" -eq 0 ]
    )

The first set is every tag a build constraint of the module names, less each tag the module
names only as `!tag` whose absence still compiles every file the whole set compiles. Then, for
each file no set so far compiles whose constraint names a tag, every choice of that file's own
tags is tried over each later set in turn, and the first that compiles the file and every file
only that set compiled replaces that set; where none does, the choices are tried over the rest of
the first set, and the first one under which the file compiles is added as a set. A set past the
first compiles again every package whose files it changes and every package that imports one, so
the fewer sets there are, the fewer times a change's importers compile. Whether a file compiles
is never decided here: `go list -find`, run with the module's own toolchain for the target
platform and the set, says so, so Go's own constraint grammar, file-name suffixes and
toolchain names decide every answer. A directory is listed again only under a set that changes a
tag its files name (Listings). This script only reads which names a constraint uses
(constraint_names) and which of those are tags (is_tag). For each vet with derived tags,
bazel/go/vet.bzl adds a `<name>_tag_sets` test. It uses bazel/go/vet-tag-sets.sh to run this
script with `--covers`, which checks the sets bazel/go/vet_tags_repository.bzl derives from the
packages' declared tags and the files' build constraints against the files `go list -find`
selects. go_name_lists.py imports compiled_files, compiled, go and decode_stream.
"""

import itertools
import json
import os
import re
import subprocess
import sys
from pathlib import Path

# The names a constraint may use that no vet chooses, beyond the platform names and the
# patterns below: the toolchain sets each (gc, gccgo, the sanitizer modes the -race, -msan and
# -asan builds turn on, cgo, unix, boringcrypto, which Go reads as goexperiment.boringcrypto), or
# nothing ever does (ignore, for a file no build compiles, such as a generator `go run` starts),
# or only a build against a patched dependency does (odatrace: its files call hooks that only
# the copy of nats-server packages/envoy/scripts/forced-order.sh patches declares, so no vet
# against the module's own nats-server compiles them; that script's go test is where they are
# compiled), or only a build of an older revision does (the composed_*_writer tags: their
# files are harnesses scripts/e2e/composed-workflows.sh copies into an archive of an older
# revision and builds there, and they do not compile against the current tree).
# Passing one as a tag would make a constraint on it true where the toolchain makes it false.
NOT_TAGS = frozenset({"unix", "cgo", "gc", "gccgo", "race", "msan", "asan", "ignore", "boringcrypto", "odatrace", "leanlink",
                      "composed_review_hold_writer", "composed_v87_plan_writer", "composed_v87_preplan_writer",
                      "composed_v87_seal_writer"})
NOT_TAG_PATTERN = re.compile(r"go1\.\d+|goexperiment\..+")


EXTRA_OS = frozenset({"hurd", "nacl", "zos"})
EXTRA_ARCH = frozenset({"amd64p32", "armbe", "arm64be", "mips64p32", "mips64p32le", "ppc", "riscv",
                        "s390", "sparc", "sparc64"})


CONSTRAINT_LINE = re.compile(r"^//(?:go:build|\s*\+build)(?:\s(.*))?$")
NAME = re.compile(r"[^\s()!&|,]+")

MAX_FILE_TAGS = 6
LISTED = ("GoFiles", "CgoFiles", "TestGoFiles", "XTestGoFiles")


GO_VARIABLE = re.compile(
    r"GO[A-Z0-9_]*|CGO_\w+|AR|CC|CXX|FC|GCCGO|GCCGOTOOLDIR|GIT_ALLOW_PROTOCOL|PKG_CONFIG")

GO_LOCATIONS = frozenset({"GIT_ALLOW_PROTOCOL", "GOAUTH", "GOCACHE", "GOINSECURE", "GOMODCACHE",
                          "GONOPROXY", "GONOSUMDB", "GOPATH", "GOPRIVATE", "GOPROXY", "GOSUMDB",
                          "GOTMPDIR", "GOVCS"})


def go_environment() -> dict:
    """This process's environment less every variable GO_VARIABLE names but GO_LOCATIONS, so no
    toolchain, platform or flag of the caller's reaches a go command run under it, and with
    GOENV=off, since the go command reads the user's `go env -w` file where a variable is unset."""
    env = {name: value for name, value in os.environ.items()
           if name in GO_LOCATIONS or not GO_VARIABLE.fullmatch(name)}
    env["GOENV"] = "off"
    return env


def go(module: Path, args: list, **env) -> str:
    """The output of a go command run in the module, so with its own toolchain, under
    go_environment() with `env` added (GOOS and GOARCH, for a listing of another platform): a
    caller's GOTOOLCHAIN=local with an older go first on PATH, or a caller's GOFLAGS, then changes
    no set. go_environment() drops GOTOOLCHAIN=local too, so where go.work or go.mod
    asks for a newer go than the one installed, the first go command here downloads that
    toolchain. go's standard error therefore goes to this script's as go writes it, so a download
    that stalls is named while it waits; standard output is kept."""
    result = subprocess.run(["go", *args], cwd=module, env={**go_environment(), **env},
                            stdout=subprocess.PIPE, text=True)
    if result.returncode != 0:
        raise SystemExit(f"go_build_tags.py: in {module}, go {' '.join(args[:3])} ... exited "
                         f"{result.returncode}; its standard error is above")
    return result.stdout


_TOOLCHAINS: dict = {}


def toolchain_go(module: Path) -> str:
    """The go binary of the toolchain the module selects, resolved once per module.

    Resolve it with `go env GOROOT` under go_environment() and the machine's cache and proxy.
    A bootstrap go can then fetch the version go.work or go.mod names before a listing sets
    GOPROXY=off. Run that listing with the resolved binary under GOTOOLCHAIN=local, so it
    neither switches toolchain nor fetches one. If the root names no go binary, use PATH's go.
    """
    key = str(module.resolve())
    if key not in _TOOLCHAINS:
        root = go(module, ["env", "GOROOT"]).strip()
        exe = Path(root) / "bin" / "go" if root else None
        _TOOLCHAINS[key] = str(exe) if exe and exe.is_file() else "go"
    return _TOOLCHAINS[key]


def platforms(module: Path) -> tuple:
    """(every GOOS, every GOARCH) go/build knows: `go tool dist list`'s ports, with the module's
    own toolchain, and the extra names above."""
    pairs = [line.split("/") for line in go(module, ["tool", "dist", "list"]).split()]
    return frozenset(o for o, _ in pairs) | EXTRA_OS, frozenset(a for _, a in pairs) | EXTRA_ARCH


def constraint_lines(path: Path) -> list:
    """The build-constraint expressions in path's header, as go/build's parseFileHeader reads them:
    a byte-order mark aside, each line trimmed, line comments and block comments passed over, and
    the first text that is no comment ending the header."""
    lines, in_block = [], False
    # A line ends at a line feed, as the Go scanner ends one, with a carriage return before it
    # part of the ending; str.splitlines() would also break at U+2028, U+2029, U+0085, a form feed
    # and a vertical tab, which Go reads inside a line, so a comment holding one would read as two
    # lines here and one in Go.
    # The bytes are read and decoded here, not read in text mode: Python's text mode turns a
    # lone carriage return into a line feed before any split sees it, and the go command keeps one
    # inside its line. A byte-order mark is dropped, as go/build drops one.
    # The decode is strict, as the checker's is (bazel/go/vet_tag_matrix.py): the go command
    # refuses source that is not UTF-8, and a replacement character could change what this reads.
    try:
        text = path.read_bytes().decode("utf-8")
    except UnicodeDecodeError as broken:
        raise SystemExit(f"go_build_tags.py: {path} is no UTF-8 Go source ({broken}), so its "
                         f"build constraint cannot be read; the go command refuses such a file too")
    text = text[1:] if text.startswith("\ufeff") else text
    for raw in [line[:-1] if line.endswith("\r") else line for line in text.split("\n")]:
        line = raw.strip()
        if not in_block:
            found = CONSTRAINT_LINE.match(line)
            if found:
                lines.append(found.group(1) or "")
        while line:
            if in_block:
                end = line.find("*/")
                if end < 0:
                    break
                in_block, line = False, line[end + 2:].strip()
            elif line.startswith("//"):
                break
            elif line.startswith("/*"):
                in_block, line = True, line[2:].strip()
            else:
                return lines
    return lines


def constraint_names(path: Path) -> set:
    return {name for line in constraint_lines(path) for name in NAME.findall(line)}


def negated_only(paths: list) -> set:
    """The names the constraints of `paths` name only right after a `!`, such as cipher_no_aws in
    `//go:build !cipher_no_aws`. It reads the text alone, so a caller checks with go list what
    leaving such a tag out compiles (_first)."""
    plain, negated = set(), set()
    for path in paths:
        for line in constraint_lines(path):
            for match in NAME.finditer(line):
                (negated if line[:match.start()].rstrip().endswith("!") else plain).add(match.group())
    return negated - plain


def is_tag(name: str, known: tuple) -> bool:
    oses, arches = known
    return not (name in oses or name in arches or name in NOT_TAGS or NOT_TAG_PATTERN.fullmatch(name)
                or ("." in name and name.split(".", 1)[0] in arches))


def go_skips_dir(parent: Path, name: str) -> bool:
    """Whether the go command passes over a directory of a `<root>/...` pattern: testdata, a name
    starting with `.` or `_`, node_modules, and a nested module, the rule go_files below reads. It
    lives here, in a module that imports nothing
    beyond the standard library, so the vet steps can run this script on a runner with no
    PyYAML."""
    return (name == "testdata" or name.startswith((".", "_")) or name == "node_modules"
            or (parent / name / "go.mod").is_file())


def go_files(directory: Path):
    """Every .go file under `directory` that its `./...` pattern walks, less the names starting
    with `_` or `.`, which the go command never reads."""
    for path in sorted(directory.iterdir()):
        if path.is_dir():
            if not go_skips_dir(directory, path.name):
                yield from go_files(path)
        elif path.suffix == ".go" and not path.name.startswith(("_", ".")):
            yield path


def decode_stream(text: str) -> list:
    """The JSON objects of a stream such as `go list -json` prints, one after another, as
    compiled below reads them."""
    decoder, index, out = json.JSONDecoder(), 0, []
    while True:
        while index < len(text) and text[index].isspace():
            index += 1
        if index >= len(text):
            return out
        obj, index = decoder.raw_decode(text, index)
        out.append(obj)


class Listings:
    """go list's answers by directory, so a directory is listed again only under a tag set that can
    change its answer.

    go reads a directory's files apart from the others', and reads a build tag only where a file's
    constraint names it. So two tag sets that agree on the tags a directory's files name list the
    same files of it. `own` gives the tags of every .go file of each directory that is listed. A
    tag none of those files names counts for every directory: it can be a platform or toolchain
    name (is_tag), which decides files that name no tag. Without `own`, every tag counts for every
    directory."""

    def __init__(self, own: dict = None):
        self.files: dict = {}
        self.named: dict = {}
        for path, tags in (own or {}).items():
            self.named.setdefault(path.parent, set()).update(tags)
        self.tags = set().union(*self.named.values())

    def deciding(self, directory: Path, tags: list) -> frozenset:
        """The tags of `tags` that can change which files of `directory` go list lists."""
        if directory not in self.named:
            return frozenset(tags)
        return frozenset(tag for tag in tags if tag not in self.tags or tag in self.named[directory])


def compiled(module: Path, goos: str, goarch: str, tags: list, dirs: list, *, cache: Listings = None,
             **env) -> set:
    """The files, as resolved paths, that go list compiles in `dirs` (each named as a directory,
    not a pattern, so a directory whose every file is excluded is still listed) for goos/goarch
    under `tags`: a package's files and its test files, which a vet reads too. `-find` keeps go list
    from loading the packages these import; in module mode go still resolves each import, which
    would download every module a cold runner's cache lacks.
    So it runs with GOPROXY=off: such an import is then a load error -e keeps, and the file lists,
    which go reads off each directory under the build context, are the same. `env` adds to the
    environment, as CGO_ENABLED=1 does for a listing of a native runner's build from a machine of
    another GOARCH, where go would otherwise turn cgo off. `cache`, where given, answers each
    directory it holds under the same deciding tags, and go list reads the others."""
    base = module.resolve()
    cache = Listings() if cache is None else cache
    place = (base, goos, goarch, tuple(sorted(env.items())))
    keys = {directory: (*place, directory, cache.deciding(directory, tags)) for directory in dirs}
    unlisted = {directory: directory.resolve() for directory, key in keys.items() if key not in cache.files}
    if unlisted:
        patterns = [_pattern(base, resolved) for resolved in unlisted.values()]
        out = go(module, ["list", "-e", "-find", f"-json=Dir,{','.join(LISTED)}",
                          "-tags", ",".join(tags), *patterns],
                 GOOS=goos, GOARCH=goarch, GOPROXY="off", **env)
        listed: dict = {}
        for package in decode_stream(out):
            names = [name for field in LISTED for name in package.get(field) or []]
            if not names:
                continue
            directory = Path(package["Dir"]).resolve()
            files = listed.setdefault(directory, set())
            for name in names:
                path = directory / name
                files.add(str(path.resolve() if path.is_symlink() else path))
        for directory, resolved in unlisted.items():
            cache.files[keys[directory]] = listed.get(resolved, set())
    return set().union(*(cache.files[key] for key in keys.values()))


def _pattern(base: Path, directory: Path) -> str:
    """The go list pattern of `directory`, a resolved directory of the module whose resolved root is
    `base`: `.` for the root, else `./<dir>`."""
    return "." if directory == base else f"./{directory.relative_to(base).as_posix()}"


def _candidate_sets(module: Path, goos: str, goarch: str, path: Path, tags: list, sets: list, dirs: list, *,
                    base: list, cache: Listings = None, **env):
    """Choices of `path`'s own `tags` over the rest of `base` (a set of `sets`) that are no set of
    `sets` yet and under which go list lists the file. Each choice asks about every directory of
    `dirs`, the whole cover's, not the file's alone: go list reads each directory's files apart from
    the others', so the answer for the file is the same, and a choice that becomes a set is read next
    from the cache. So each tag set the cover tries costs at most one go list. A file that names more
    than MAX_FILE_TAGS tags is refused rather than searched."""
    if len(tags) > MAX_FILE_TAGS:
        raise SystemExit(f"go_build_tags.py: {path} names {len(tags)} tags, more than the "
                         f"{MAX_FILE_TAGS} this script tries to find a set that builds it")
    resolved = str(path.resolve())
    rest = set(base) - set(tags)
    for bits in itertools.product((True, False), repeat=len(tags)):
        chosen = sorted(rest | {tag for tag, on in zip(tags, bits) if on})
        if chosen not in sets and resolved in compiled(module, goos, goarch, chosen, dirs, cache=cache, **env):
            yield chosen


def _first_set(module: Path, goos: str, goarch: str, path: Path, tags: list, sets: list, dirs: list, *,
               base: list, cache: Listings = None, **env):
    """The first set _candidate_sets yields, or None when it yields none."""
    return next(_candidate_sets(module, goos, goarch, path, tags, sets, dirs, base=base, cache=cache, **env), None)


def _fold(module: Path, goos: str, goarch: str, path: Path, tags: list, sets: list, listed: list,
          dirs: list, cache: Listings, **env) -> bool:
    """Whether a set past the first takes `path`: the first choice of the file's own tags over such
    a set, in order, that still compiles every file no other set compiles replaces it. Coverage is
    the union of the sets, so only those files bind it."""
    for index in range(1, len(sets)):
        required = listed[index] - set().union(*listed[:index], *listed[index + 1:])
        for chosen in _candidate_sets(module, goos, goarch, path, tags, sets, dirs, base=sets[index], cache=cache,
                                      **env):
            files_of_chosen = compiled(module, goos, goarch, chosen, dirs, cache=cache, **env)
            if required <= files_of_chosen:
                sets[index], listed[index] = chosen, files_of_chosen
                return True
    return False


def _first(module: Path, goos: str, goarch: str, files: list, every: list, dirs: list, cache: Listings,
           **env) -> tuple:
    """(the first set, the files it compiles): every tag, less each tag the files name only as
    `!tag` whose absence still compiles every file every tag compiles. Such a tag mostly takes files
    out, and each file it takes out would need a later set, which compiles again every package that
    imports that file's package. The listing decides, not the text: a nested negation such as
    `!(!t || u)` names t only after a `!` and still needs it. Leaving them all out is tried first,
    with one listing, then each alone."""
    listed = compiled(module, goos, goarch, every, dirs, cache=cache, **env)
    out = sorted(negated_only(files) & set(every))
    for drop in ([out] if out else []) + ([[tag] for tag in out] if len(out) > 1 else []):
        chosen = sorted(set(every) - set(drop))
        files_of_chosen = compiled(module, goos, goarch, chosen, dirs, cache=cache, **env)
        if listed <= files_of_chosen:
            every, listed = chosen, files_of_chosen
            if drop is out:
                break
    return every, listed


def _own_tags(module: Path, files: list) -> dict:
    known = platforms(module)
    return {path: sorted(n for n in constraint_names(path) if is_tag(n, known)) for path in files}


def _cover(module: Path, goos: str, goarch: str, own: dict, cache: Listings = None, **env) -> tuple:
    """(tag sets that cover the files of `own`, which gives each file's tags, the resolved paths
    compiled under them) for goos/goarch. Its listings are cached for this call alone, or in `cache`
    where a caller gives one: a later call may read files that changed since."""
    dirs = sorted({path.parent for path in own})
    cache = Listings() if cache is None else cache
    tagged = [path for path, tags in own.items() if tags]
    first, files_of_first = _first(module, goos, goarch, tagged, sorted(set().union(*own.values())), dirs, cache,
                                   **env)
    sets = [first]
    listed = [files_of_first]
    for path, tags in own.items():
        resolved = str(path.resolve())
        if (not tags or any(resolved in files_of_set for files_of_set in listed)
                or _fold(module, goos, goarch, path, tags, sets, listed, dirs, cache, **env)):
            continue
        chosen = _first_set(module, goos, goarch, path, tags, sets, dirs, base=sets[0], cache=cache, **env)
        if chosen is not None:
            sets.append(chosen)
            listed.append(compiled(module, goos, goarch, chosen, dirs, cache=cache, **env))
    return sets, set().union(*listed)


def _module_files(module: Path) -> list:
    """The .go files of `module` (go_files), refusing a directory that holds no go.mod or no .go
    file."""
    if not (module / "go.mod").is_file():
        raise SystemExit(f"go_build_tags.py: {module} holds no go.mod, so it is no Go module")
    files = list(go_files(module))
    if not files:
        raise SystemExit(f"go_build_tags.py: {module} holds no .go file")
    return files


def tag_sets(module: Path, goos: str, goarch: str) -> list:
    own = _own_tags(module, _module_files(module))
    sets, _ = _cover(module, goos, goarch, own, Listings(own))
    return sets


def tags_flag(tags: list) -> str:
    return f"-tags={','.join(tags)}"


def compiled_files(module: Path, goos: str, goarch: str, dirs: list, **env) -> set:
    """The files, as resolved paths, that goos/goarch compiles in `dirs` (package directories of
    `module`) under the tag sets that cover the *_test.go files of `dirs` (_cover): every file go
    list lists of each package (LISTED), its test files among them. The tags of the packages' other
    files are not read, so each set lists every directory (Listings)."""
    files = [path for directory in dirs for path in sorted(directory.glob("*_test.go"))
             if not path.name.startswith(("_", "."))]
    if not files:
        return set()
    _, covered = _cover(module, goos, goarch, _own_tags(module, files), **env)
    return covered


def covers(module: Path, goos: str, goarch: str, sets: list) -> tuple:
    """What a vet's configured tag `sets` miss, for goos/goarch: (the files no set of theirs
    compiles that some choice of tags does, each with the tags its constraint names; the tags the
    sets name that no file's constraint does; the sets this script derives).

    A vet reads nogo's findings for the packages its tag sets build, so a file no set builds is a
    file no vet reads. The derived cover is what some choice of the module's tags compiles, so it
    is the whole of what the sets must reach; a tag no constraint names is a set's own rot, which
    costs a build of the module and reads nothing new."""
    own = _own_tags(module, _module_files(module))
    cache = Listings(own)
    derived, covered = _cover(module, goos, goarch, own, cache)
    dirs = sorted({path.parent for path in own})
    reached: set = set()
    for chosen in sets:
        tags = sorted(tag for tag in chosen.split(",") if tag)
        reached |= compiled(module, goos, goarch, tags, dirs, cache=cache)
    missing = {}
    for path, tags in own.items():
        resolved = str(path.resolve())
        if resolved in covered and resolved not in reached:
            missing[str(path)] = tags
    surplus = sorted({tag for chosen in sets for tag in chosen.split(",") if tag} - cache.tags)
    return missing, surplus, derived


if __name__ == "__main__":
    if len(sys.argv) > 4 and sys.argv[4] == "--covers":
        gone, extra, derived = covers(Path(sys.argv[1]), sys.argv[2], sys.argv[3], sys.argv[5:])
        for path, tags in sorted(gone.items()):
            print(f"go_build_tags.py: no tag set of this vet builds {path}, whose build constraint "
                  f"names {', '.join(tags) or 'no tag'}", file=sys.stderr)
        for tag in extra:
            print(f"go_build_tags.py: this vet's tag sets name {tag}, which no build constraint of "
                  f"the module names", file=sys.stderr)
        if gone or extra:
            print("go_build_tags.py: these tag sets cover the module's files:", file=sys.stderr)
            for chosen in derived:
                print(f"  {','.join(chosen)}", file=sys.stderr)
            raise SystemExit(1)
        print(f"go_build_tags.py: the vet's {len(sys.argv) - 5} tag sets build every file "
              f"{len(derived)} derived sets build")
    elif len(sys.argv) == 4:
        for chosen in tag_sets(Path(sys.argv[1]), sys.argv[2], sys.argv[3]):
            print(tags_flag(chosen))
    else:
        raise SystemExit("usage: go_build_tags.py <module directory> <GOOS> <GOARCH> "
                         "[--covers <tag set>...]")
