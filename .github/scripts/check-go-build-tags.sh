#!/usr/bin/env bash
# Every build tag a Go file needs set is declared for its package. A file needs a tag set when its
# //go:build line names the tag outside a negation, other than a platform's, a Go release's and
# the tags Gazelle always ignores (race, cgo, purego, msan, gc, gccgo). Gazelle reads the tags of
# each `# gazelle:build_tags` line in the package's BUILD.bazel and in every BUILD.bazel above it,
# and puts a file whose tag none of them declares in no target's srcs. //:gazelle_test notices
# that only for a file a BUILD.bazel already lists, and bazel/test-inventory.sh only for a test
# file, so without this check a new library file would be compiled nowhere and no check would fail
# (docs/testing/a-go-change-commits-the-build-files-gazelle-writes.md).
#
# Go files a `# gazelle:exclude` pattern covers are left out, since Gazelle never reads them.
# UNDECLARED names the tags that stay undeclared on purpose, each with its reason.
#
# It also refuses a file other than a `_test.go` file whose //go:build line, or legacy // +build
# line, names a tag of TEST_ONLY, negated or not: the two-build scenarios build this tree's servers
# and broker under those tags (packages/envoy/cmd/dispatch/BUILD.bazel, gotags), so that the
# binaries share the compiles of their inner test, and such a binary is the one production runs
# only while every file it compiles is a file a build without the tag compiles.
#
# Run from anywhere: .github/scripts/check-go-build-tags.sh
# CI runs it as //.github/scripts:check_go_build_tags, and its tests as
# //.github/scripts:check_go_build_tags_test, each in a test leg of ci.yaml.
set -euo pipefail

cd "$(dirname "$0")/../.."

python3 <<'PY'
import os
import re
import sys

# Tags no BUILD.bazel declares, so that Gazelle keeps their files out of every target, each with
# the directories whose files may need it.
UNDECLARED = {
    # The program that writes the bus tests' fixtures by hand (bazel/test-inventory.sh says why).
    "capture": ("packages/envoy/internal/bus",),
    # Builds of agent-secrets that tests run beside :cipher; their own go_binary targets set the
    # tags (packages/envoy/cmd/cipher/BUILD.bazel).
    "cipher_test_backoff": ("packages/envoy/cmd/cipher",),
    "cipher_test_time_unit": ("packages/envoy/cmd",),
    # Files `go run` executes by their paths, which no package compiles.
    "ignore": ("scripts/e2e/lib", "tools/moves/gosplit"),
}
# The tags the two-build scenarios build this tree's servers and broker under, which only test
# files may name (the header says why).
TEST_ONLY = ("basebuild", "twobuild")
# Go's ports (go tool dist list), the names Go matches beside them, and the tags Gazelle ignores.
NOT_GENERIC = {
    "aix", "android", "darwin", "dragonfly", "freebsd", "hurd", "illumos", "ios", "js", "linux",
    "nacl", "netbsd", "openbsd", "plan9", "solaris", "wasip1", "windows", "zos", "unix",
    "386", "amd64", "amd64p32", "arm", "armbe", "arm64", "arm64be", "loong64", "mips", "mipsle",
    "mips64", "mips64le", "mips64p32", "mips64p32le", "ppc", "ppc64", "ppc64le", "riscv", "riscv64",
    "s390", "s390x", "sparc", "sparc64", "wasm",
    "race", "cgo", "purego", "msan", "gc", "gccgo",
}
RELEASE = re.compile(r"^go1\.\d+$")
DIRECTIVE = re.compile(r"^#\s*gazelle:build_tags\s+(\S+)\s*$")
EXCLUDE = re.compile(r"^#\s*gazelle:exclude\s+(\S+)\s*$")


def doublestar(pattern):
    out, i = "", 0
    while i < len(pattern):
        if pattern.startswith("**/", i):
            out, i = out + "(?:.*/)?", i + 3
        elif pattern.startswith("**", i):
            out, i = out + ".*", i + 2
        elif pattern[i] == "*":
            out, i = out + "[^/]*", i + 1
        elif pattern[i] == "?":
            out, i = out + "[^/]", i + 1
        else:
            out, i = out + re.escape(pattern[i]), i + 1
    return re.compile(out + "$")


def needed_tags(expr):
    """The tags of a //go:build expression that stand under an even number of negations."""
    tokens = re.findall(r"&&|\|\||!|\(|\)|[A-Za-z0-9_.]+", expr)
    pos, found = 0, []

    def unary(positive):
        nonlocal pos
        if pos >= len(tokens):
            return
        token = tokens[pos]
        pos += 1
        if token == "!":
            unary(not positive)
        elif token == "(":
            disjunction(positive)
            if pos < len(tokens) and tokens[pos] == ")":
                pos += 1
        elif positive:
            found.append(token)

    def disjunction(positive):
        nonlocal pos
        unary(positive)
        while pos < len(tokens) and tokens[pos] in ("&&", "||"):
            pos += 1
            unary(positive)

    disjunction(True)
    return [t for t in found if t not in NOT_GENERIC and not RELEASE.match(t)]


declared, excludes, go_files = {}, [], []
for dirpath, dirnames, filenames in os.walk("."):
    dirnames[:] = sorted(d for d in dirnames if d not in (".git", ".jj", "node_modules") and not d.startswith("bazel-"))
    rel = os.path.relpath(dirpath, ".")
    rel = "" if rel == "." else rel
    for name in filenames:
        path = f"{rel}/{name}" if rel else name
        if name in ("BUILD.bazel", "BUILD"):
            with open(path, encoding="utf-8", errors="replace") as build:
                for line in build:
                    if m := DIRECTIVE.match(line.strip()):
                        declared.setdefault(rel, set()).update(m.group(1).split(","))
                    elif m := EXCLUDE.match(line.strip()):
                        excludes.append((rel, doublestar(m.group(1))))
        elif name.endswith(".go"):
            go_files.append(path)


def excluded(path):
    for base, pattern in excludes:
        if base and not path.startswith(base + "/"):
            continue
        if pattern.match(path[len(base) + 1:] if base else path):
            return True
    return False


def declares(directory, tag):
    parts = directory.split("/") if directory else []
    return any(tag in declared.get("/".join(parts[:i]), set()) for i in range(len(parts), -1, -1))


read = tagged = 0
problems = []
for path in sorted(go_files):
    if excluded(path):
        continue
    read += 1
    directory = os.path.dirname(path)
    with open(path, encoding="utf-8", errors="replace") as source:
        for line in source:
            line = line.strip()
            if line.startswith("package "):
                break
            directive = next((d for d in ("//go:build", "// +build") if line.startswith(d)), None)
            if directive is None:
                continue
            expression = line[len(directive):]
            if not path.endswith("_test.go"):
                for tag in TEST_ONLY:
                    if tag in re.findall(r"[A-Za-z0-9_.]+", expression):
                        problems.append(
                            f"::error file={path}::{path}: its {directive} line names {tag}, which only "
                            f"test files may name: the two-build scenarios build the servers and the broker "
                            f"under {tag} (packages/envoy/cmd/dispatch/BUILD.bazel), and a file that is no "
                            f"test and names it makes them differ from the binaries production runs")
            # needed_tags reads the //go:build grammar, and gofmt writes that line beside each
            # // +build line, so the declared-tag rule reads the //go:build line alone.
            if directive != "//go:build":
                continue
            tags = needed_tags(expression)
            tagged += bool(tags)
            for tag in tags:
                places = UNDECLARED.get(tag, ())
                if any(directory == place or directory.startswith(place + "/") for place in places):
                    continue
                if not declares(directory, tag):
                    problems.append(
                        f"::error file={path}::{path}: its //go:build line needs {tag} set, which neither "
                        f"{directory or '.'}/BUILD.bazel nor a BUILD.bazel above it declares, so Gazelle "
                        f"leaves it out of every target: add `# gazelle:build_tags {tag}` to the package's "
                        f"block of build_tags lines, right after its load statements, in sorted order")
if read == 0:
    print("check-go-build-tags: read no Go file outside the gazelle:exclude paths, so it checked nothing", file=sys.stderr)
    sys.exit(1)
for problem in problems:
    print(problem)
if problems:
    sys.exit(1)
print(f"every build tag a Go file needs is declared for its package ({tagged} tagged of {read} Go files)")
PY
