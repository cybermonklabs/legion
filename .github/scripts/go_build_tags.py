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

    cd packages/envoy && flags=$(python3 ../../.github/scripts/go_build_tags.py . darwin arm64)
    while IFS= read -r flag; do GOOS=darwin GOARCH=arm64 go vet "$flag" ./...; done <<< "$flags"

The first set is every tag a build constraint of the module names. Then, for each file no set
so far compiles whose constraint names a tag, every choice of that file's own tags is tried
over the rest, and the first one under which the file compiles is added as a set. Whether a
file compiles is never decided here: `go list -find`, run with the module's own toolchain for
the target platform and the set, says so, so Go's own constraint grammar, file-name suffixes
and toolchain names decide every answer. This script only reads which names a constraint uses
(constraint_names) and which of those are tags (is_tag). The vets of bazel/go/defs.bzl (the
go_vet_darwin targets of packages/daemon, packages/envoy and packages/envoy/infra, and the
go_vet_linux targets of those modules and tools) loop over the sets it prints, so a tag a file
is built under is a set they vet.

With --race first, it prints instead the -race vets the module needs beside those of the sets:
race is the toolchain's to set (NOT_TAGS), so no set compiles a file only a -race build compiles,
such as a `//go:build race` one. For each set in order that compiles such a file no earlier line
took, one line: the set's flag, then the packages that hold those files, as `-tags=A,B ./x ./y`.
go list says which files they are, as for the sets: those it lists with -race and not without,
both run with CGO_ENABLED=1, which a linux -race build needs. Each such file is so vetted once,
under the first set that compiles it, and nothing is printed when the module holds none. The
linux vets (go_vet_linux) run one `go vet -race` per line.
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
# compiled).
# Passing one as a tag would make a constraint on it true where the toolchain makes it false.
NOT_TAGS = frozenset({"unix", "cgo", "gc", "gccgo", "race", "msan", "asan", "ignore", "boringcrypto", "odatrace"})
NOT_TAG_PATTERN = re.compile(r"go1\.\d+|goexperiment\..+")
# The GOOS and GOARCH values go/build knows beyond `go tool dist list`'s ports (its syslist):
# names a constraint can use that are platforms, so never tags.
EXTRA_OS = frozenset({"hurd", "nacl", "zos"})
EXTRA_ARCH = frozenset({"amd64p32", "armbe", "arm64be", "mips64p32", "mips64p32le", "ppc", "riscv",
                        "s390", "sparc", "sparc64"})
# A constraint line, either syntax, and the names it uses: any run of characters that is no
# operator, parenthesis, comma or space, so a name in any script Go accepts is read whole.
CONSTRAINT_LINE = re.compile(r"^//(?:go:build|\s*\+build)(?:\s(.*))?$")
NAME = re.compile(r"[^\s()!&|,]+")
# A file whose constraint names more tags than this is refused rather than searched.
MAX_FILE_TAGS = 6
LISTED = ("GoFiles", "CgoFiles", "TestGoFiles", "XTestGoFiles")
# Every GO-prefixed uppercase/digit/underscore name, plus CGO_*, GIT_ALLOW_PROTOCOL
# and the cgo toolchain names below.
GO_VARIABLE = re.compile(
    r"GO[A-Z0-9_]*|CGO_\w+|AR|CC|CXX|FC|GCCGO|GCCGOTOOLDIR|GIT_ALLOW_PROTOCOL|PKG_CONFIG")
# Those of them that say only where the go command keeps files or fetches modules from.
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
    no set. go_environment() drops setup-go's GOTOOLCHAIN=local too, so where go.work or go.mod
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
    for raw in path.read_text(encoding="utf-8-sig", errors="replace").splitlines():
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


def compiled(module: Path, goos: str, goarch: str, tags: list, dirs: list, *, race: bool = False, **env) -> set:
    """The files, as resolved paths, that go list compiles in `dirs` (each named as a directory,
    not a pattern, so a directory whose every file is excluded is still listed) for goos/goarch
    under `tags`, as a -race build where race is set: a package's files and its test files, which
    a vet reads too. `-find` keeps go list from loading the packages these import; in module mode
    go still resolves each import, which would download every module a cold runner's cache lacks.
    So it runs with GOPROXY=off: such an import is then a load error -e keeps, and the file lists,
    which go reads off each directory under the build context, are the same. `env` adds to the
    environment, as CGO_ENABLED=1 does for a listing of a native runner's build from a machine of
    another GOARCH, where go would otherwise turn cgo off."""
    base = module.resolve()
    patterns = ["." if d.resolve() == base else f"./{d.resolve().relative_to(base).as_posix()}" for d in dirs]
    out = go(module, ["list", "-e", "-find", *(["-race"] if race else []), f"-json=Dir,{','.join(LISTED)}",
                      "-tags", ",".join(tags), *patterns],
             GOOS=goos, GOARCH=goarch, GOPROXY="off", **env)
    return {str((Path(package["Dir"]) / name).resolve())
            for package in decode_stream(out) for field in LISTED for name in package.get(field) or []}


def _cover(module: Path, goos: str, goarch: str, files: list, **env) -> tuple:
    """(tag sets that cover `files`, the resolved paths compiled under them) for goos/goarch."""
    known = platforms(module)
    own = {path: sorted(n for n in constraint_names(path) if is_tag(n, known)) for path in files}
    every = sorted(set().union(*own.values()))
    dirs = sorted({path.parent for path in files})
    sets = [every]
    covered = compiled(module, goos, goarch, every, dirs, **env)
    for path, tags in own.items():
        if not tags or str(path.resolve()) in covered:
            continue
        if len(tags) > MAX_FILE_TAGS:
            raise SystemExit(f"go_build_tags.py: {path} names {len(tags)} tags, more than the "
                             f"{MAX_FILE_TAGS} this script tries to find a set that builds it")
        for bits in itertools.product((True, False), repeat=len(tags)):
            chosen = sorted((set(every) - set(tags)) | {tag for tag, on in zip(tags, bits) if on})
            if chosen in sets:
                continue
            if str(path.resolve()) in compiled(module, goos, goarch, chosen, [path.parent], **env):
                sets.append(chosen)
                covered |= compiled(module, goos, goarch, chosen, dirs, **env)
                break
    return sets, covered


def tag_sets(module: Path, goos: str, goarch: str) -> list:
    if not (module / "go.mod").is_file():
        raise SystemExit(f"go_build_tags.py: {module} holds no go.mod, so it is no Go module")
    files = list(go_files(module))
    if not files:
        raise SystemExit(f"go_build_tags.py: {module} holds no .go file")
    sets, _ = _cover(module, goos, goarch, files)
    return sets


def tags_flag(tags: list) -> str:
    return f"-tags={','.join(tags)}"


def race_vets(module: Path, goos: str, goarch: str) -> list:
    """(flag, packages) for each -race vet the module needs (the header's --race): for each tag
    set in order, the files compiled with -race and not without that no earlier vet took, and the
    packages that hold them, as `./<dir>` patterns (`.` for the module's root)."""
    sets = tag_sets(module, goos, goarch)
    base = module.resolve()
    dirs = sorted({path.parent for path in go_files(module)})
    vets, taken = [], set()
    for tags in sets:
        only = (compiled(module, goos, goarch, tags, dirs, race=True, CGO_ENABLED="1")
                - compiled(module, goos, goarch, tags, dirs, CGO_ENABLED="1") - taken)
        if only:
            taken |= only
            packages = sorted({Path(path).parent.relative_to(base).as_posix() for path in only})
            vets.append((tags_flag(tags), ["." if package == "." else f"./{package}" for package in packages]))
    return vets


def compiled_files(module: Path, goos: str, goarch: str, dirs: list, **env) -> set:
    """The files, as resolved paths, that goos/goarch compiles in `dirs` (package directories of
    `module`) under the tag sets that cover the *_test.go files of `dirs` (_cover): every file go
    list lists of each package (LISTED), its test files among them. _cover lists `dirs` once per
    set, and finds each set past the first by trying the choices of an uncovered file's own tags,
    each with a go list of that file's directory alone, until one compiles it."""
    files = [path for directory in dirs for path in sorted(directory.glob("*_test.go"))
             if not path.name.startswith(("_", "."))]
    if not files:
        return set()
    _, covered = _cover(module, goos, goarch, files, **env)
    return covered


if __name__ == "__main__":
    race = sys.argv[1:2] == ["--race"]
    args = sys.argv[2:] if race else sys.argv[1:]
    if len(args) != 3:
        raise SystemExit("usage: go_build_tags.py [--race] <module directory> <GOOS> <GOARCH>")
    module, goos, goarch = Path(args[0]), args[1], args[2]
    if race:
        for flag, packages in race_vets(module, goos, goarch):
            print(" ".join([flag, *packages]))
    else:
        for chosen in tag_sets(module, goos, goarch):
            print(tags_flag(chosen))
