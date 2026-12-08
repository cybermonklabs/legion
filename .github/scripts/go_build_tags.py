#!/usr/bin/env python3
"""The tag sets a vet of a Go module for another platform runs under, so that between them they
compile every file of the module that platform builds under some choice of tags, and the packages
each set vets.

A tag adds files to a package and a negated tag takes them out, so no one `-tags` list compiles
both a `//go:build feature` file and a `//go:build !feature` one, and a list kept by hand falls
behind the module the day a new tag lands: `go vet -tags A,B ./...` passes over a file outside
that list and stays green, since it never read the file. This prints the sets instead, read off
the module's own files, one per line, each as the whole argument list of that set's go vet: its
flag, `-tags=A,B` or `-tags=` for the set with no tag, then what it vets. The first set vets the
whole module (`-tags=A,B ./...`). Each later set vets the package directories, relative to the
module and sorted, that hold the files it compiles and no set before it compiles
(`-tags=A ./x ./y`): such a set is added for one file the sets before it leave out, so it newly
compiles a few packages, and a vet of the whole module under it would read again thousands of
files an earlier set read already. Every file some set compiles is still vetted, under the first
set that compiles it. No line is ever empty (a set with no tag still prints `-tags=`), since a
shell's command substitution drops trailing empty lines and with them a last set with no tag. A
consumer splits each line on whitespace into its vet's arguments, so a package directory whose
path holds whitespace is refused:

    cd packages/envoy && flags=$(python3 ../../.github/scripts/go_build_tags.py . darwin arm64)
    while read -ra args; do GOOS=darwin GOARCH=arm64 go vet "${args[@]}"; done <<< "$flags"

The first set is every tag a build constraint of the module names. Then, for each file no set
so far compiles whose constraint names a tag, every choice of that file's own tags is tried
over the rest, and the first one under which the file compiles is added as a set. Whether a
file compiles is never decided here: `go list -find`, run with the module's own toolchain for
the target platform and the set, says so, so Go's own constraint grammar, file-name suffixes
and toolchain names decide every answer, and the files it lists under each set give the
packages that set vets. This script only reads which names a constraint uses
(constraint_names) and which of those are tags (is_tag). The darwin vets (the go_vet_darwin
targets of packages/daemon, packages/envoy and packages/envoy/infra, and the cache fill of
.github/workflows/ci-caches.yaml) run each line it prints as one vet, so each file is vetted
under a set that builds it.

Envoy's generated sets include testhooks builds and sets without it for !testhooks twins.
This generated Darwin vet is the exception to the module's testhooks rule.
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
# Envoy's tests compile the hooks; modules that import it test the production build instead.
BASE_TAGS = {"packages/envoy": "testhooks"}


def module_directory(module: Path) -> str:
    """The module's directory relative to this repository, or empty for an external module."""
    try:
        return module.resolve().relative_to(Path(__file__).resolve().parents[2]).as_posix()
    except ValueError:
        return ""


def own_constraint(constraint: str, base: str | None) -> str:
    """Strip the module's base tag alone or joined with one tag or negated tag by &&."""
    if not base:
        return constraint
    if constraint == base:
        return ""
    tag = re.escape(base)
    found = re.fullmatch(rf"(!?[\w.]+)\s*&&\s*{tag}|{tag}\s*&&\s*(!?[\w.]+)", constraint)
    return (found.group(1) or found.group(2)) if found else constraint


def with_base_tag(module: str, tags: str = "") -> str:
    """Join the module's base tag to the comma-separated tags unless already listed."""
    listed = [tag for tag in tags.split(",") if tag]
    base = BASE_TAGS.get(module)
    if base and base not in listed:
        listed.append(base)
    return ",".join(listed)


def go(module: Path, args: list, **env) -> str:
    """The output of a go command run in the module, so with its own toolchain, with `env` added
    to the environment (GOOS and GOARCH, for a listing of another platform)."""
    result = subprocess.run(["go", *args], cwd=module, env={**os.environ, **env}, capture_output=True, text=True)
    if result.returncode != 0:
        raise SystemExit(f"go_build_tags.py: in {module}, go {' '.join(args[:3])} ... failed: "
                         f"{' '.join(result.stderr.split())[:500]}")
    return result.stdout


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


def compiled(module: Path, goos: str, goarch: str, tags: list, dirs: list, **env) -> set:
    """The files, as resolved paths, that go list compiles in `dirs` (each named as a directory,
    not a pattern, so a directory whose every file is excluded is still listed) for goos/goarch
    under `tags`: a package's files and its test files, which a vet reads too. `-find` keeps go
    list from loading the packages these import; in module mode go still resolves each import,
    which would download every module a cold runner's cache lacks. So it runs with GOPROXY=off:
    such an import is then a load error -e keeps, and the file lists, which go reads off each
    directory under the build context, are the same. `env` adds to the environment, as
    CGO_ENABLED=1 does for a listing of a native runner's build from a machine of another GOARCH,
    where go would otherwise turn cgo off."""
    base = module.resolve()
    patterns = [package_pattern(base, d) for d in dirs]
    out = go(module, ["list", "-e", "-find", f"-json=Dir,{','.join(LISTED)}", "-tags", ",".join(tags), *patterns],
             GOOS=goos, GOARCH=goarch, GOPROXY="off", **env)
    return {str((Path(package["Dir"]) / name).resolve())
            for package in decode_stream(out) for field in LISTED for name in package.get(field) or []}


def package_pattern(base: Path, directory: Path) -> str:
    """The go pattern that names `directory`, a package directory of the module whose resolved
    root is `base`: `.` for the root, else `./` and its path relative to the root."""
    directory = directory.resolve()
    return "." if directory == base else f"./{directory.relative_to(base).as_posix()}"


def _cover(module: Path, goos: str, goarch: str, files: list, **env) -> tuple:
    """(tag sets that cover `files`, for each set the resolved paths it compiles that no set
    before it compiles) for goos/goarch."""
    known = platforms(module)
    own = {path: sorted(n for n in constraint_names(path) if is_tag(n, known)) for path in files}
    every = sorted(set().union(*own.values()))
    dirs = sorted({path.parent for path in files})
    sets = [every]
    added = [compiled(module, goos, goarch, every, dirs, **env)]
    covered = set(added[0])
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
                added.append(compiled(module, goos, goarch, chosen, dirs, **env) - covered)
                covered |= added[-1]
                break
    return sets, added


def _module_cover(module: Path, goos: str, goarch: str) -> tuple:
    """_cover of every .go file of the module that its `./...` pattern walks (go_files)."""
    if not (module / "go.mod").is_file():
        raise SystemExit(f"go_build_tags.py: {module} holds no go.mod, so it is no Go module")
    files = list(go_files(module))
    if not files:
        raise SystemExit(f"go_build_tags.py: {module} holds no .go file")
    return _cover(module, goos, goarch, files)


def vet_arguments(module: Path, goos: str, goarch: str) -> list:
    """The go vet arguments of each set of the module's cover (_module_cover), in its order: the
    first set's flag with `./...`, and each later set's flag with the sorted patterns
    (package_pattern) of the package directories that hold the files it compiles and no set before
    it compiles. A package directory whose path holds whitespace is refused, since a consumer
    splits the printed line on it."""
    sets, added = _module_cover(module, goos, goarch)
    base = module.resolve()
    lines = [[f"-tags={','.join(sets[0])}", "./..."]]
    for chosen, paths in zip(sets[1:], added[1:]):
        packages = sorted({package_pattern(base, Path(path).parent) for path in paths})
        for package in packages:
            if re.search(r"\s", package):
                raise SystemExit(f"go_build_tags.py: the package directory {package!r} of {module} holds "
                                 "whitespace, and each vet's consumer splits the line this prints on it")
        lines.append([f"-tags={','.join(chosen)}", *packages])
    return lines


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
    _, added = _cover(module, goos, goarch, files, **env)
    return set().union(*added)


if __name__ == "__main__":
    if len(sys.argv) != 4:
        raise SystemExit("usage: go_build_tags.py <module directory> <GOOS> <GOARCH>")
    for arguments in vet_arguments(Path(sys.argv[1]), sys.argv[2], sys.argv[3]):
        print(" ".join(arguments))
