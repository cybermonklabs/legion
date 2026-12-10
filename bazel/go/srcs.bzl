"""go_srcs: the repository's own Go files a host package loader reads.

A Go, Bun or shell test that builds or lists checkout packages names in its data a go_srcs over
their go_binary, go_library or go_test targets. This includes go list through packages.Load or
go/build's source importer, as well as go build, go run and go test -c. The target's deps are those
targets, so a change to any package they import reaches the test; its files are
the sources of each of them and of every package of this repository they import (each package's
srcs and embedsrcs, as rules_go holds them), which the test's copy of its declared files must hold
for the host go to build them, and every .go file of each such package's directory. The host go's
package loader opens each of those, test files and files whose build constraint is false
included: it reads a file's constraint to decide whether to compile it, and refuses a package
whose files disagree on its name, so an edit to a file no build compiles can still fail the build.
It compiles nothing: only the source files are its outputs. The test also holds //:go_work, the
workspace and module files the host go reads.

A go_test whose own tests build its package with the host go, `go test -c` in the checkout, holds
the go_test_srcs of itself instead: a go_srcs over the go_test would be a dependency of the
go_test's own data, a cycle, so go_test_srcs reads the go_test's embed and deps, as Gazelle writes
them, and the go_test holds its package's own files already (all_files of bazel/go/defs.bzl).

The Go rules of bazel/go/defs.bzl give each package's go_directory, the .go files of its directory,
as an aspect hint, and go_srcs reads them through an aspect over deps and embed: an aspect hint
reaches an aspect alone, so no build of the package and no runfiles of a Go test hold them.
"""

load("@rules_go//go:def.bzl", "GoArchive")
load("@rules_go//go/private/rules:transition.bzl", "go_transition")

GoDirectoryInfo = provider(
    doc = "The .go files of one Go package's directory, whatever their build constraint, which the host go's package loader opens.",
    fields = {
        "files": "depset of the directory's .go files but its _test.go files",
        "test_files": "depset of the directory's _test.go files",
    },
)

def _go_directory_impl(ctx):
    files, test_files = [], []
    for f in ctx.files.srcs:
        (test_files if f.basename.endswith("_test.go") else files).append(f)
    return [GoDirectoryInfo(files = depset(files), test_files = depset(test_files))]

go_directory = rule(
    implementation = _go_directory_impl,
    attrs = {
        "srcs": attr.label_list(
            allow_files = [".go"],
            doc = "The .go files of the package's directory, beside no subpackage's.",
        ),
    },
    doc = "A package's directory of .go files, the aspect hint each Go rule of bazel/go/defs.bzl names.",
)

# The go_directory files of a Go target and of every target it reaches through deps and embed.
_GoDirectoriesInfo = provider(
    doc = "The go_directory files of a target and of the targets it reaches through deps and embed.",
    fields = {
        "files": "depset of their .go files but their _test.go files",
        "test_files": "depset of their _test.go files",
    },
)

def _go_directories_impl(target, ctx):
    if target.label.workspace_name:
        # A module the host go fetches from its proxy or its module cache.
        return [_GoDirectoriesInfo(files = depset(), test_files = depset())]
    files, test_files = [], []
    for hint in ctx.rule.attr.aspect_hints:
        if GoDirectoryInfo in hint:
            files.append(hint[GoDirectoryInfo].files)
            test_files.append(hint[GoDirectoryInfo].test_files)

    # Every Go rule reached here, a go_test among them, which gives GoArchive and no GoInfo, names
    # its package's go_directory; deps and embed are what its GoArchive's packages come through.
    for attribute in ("deps", "embed"):
        for dep in getattr(ctx.rule.attr, attribute, []):
            if _GoDirectoriesInfo in dep:
                files.append(dep[_GoDirectoriesInfo].files)
                test_files.append(dep[_GoDirectoriesInfo].test_files)
    return [_GoDirectoriesInfo(files = depset(transitive = files), test_files = depset(transitive = test_files))]

_go_directories = aspect(
    implementation = _go_directories_impl,
    attr_aspects = ["deps", "embed"],
)

def _go_srcs_impl(ctx):
    files = []
    directories = []
    for dep in ctx.attr.deps:
        for package in dep[GoArchive].transitive.to_list():
            if package.label.workspace_name:
                # A module the host go fetches from its proxy or its module cache.
                continue

            # _embedsrcs is rules_go 0.65.0's own field of GoArchiveData (actions/archive.bzl):
            # the files a package's //go:embed lines name.
            files.extend([f for f in package.srcs + package._embedsrcs if f.is_source])
        directories.append(dep[_GoDirectoriesInfo].files)
        if ctx.attr.test_files:
            directories.append(dep[_GoDirectoriesInfo].test_files)
    files = depset(files, transitive = directories)
    return [DefaultInfo(files = files, runfiles = ctx.runfiles(transitive_files = files))]

go_srcs = rule(
    implementation = _go_srcs_impl,
    attrs = {
        "deps": attr.label_list(
            providers = [GoArchive],
            aspects = [_go_directories],
            mandatory = True,
            doc = "The go_binary, go_library or go_test targets of the packages the test builds.",
        ),
        "test_files": attr.bool(
            default = True,
            doc = "Whether the files hold the _test.go files of each package's directory, which a " +
                  "host go's loader opens. False only for a build in a copy that holds none of " +
                  "them, such as an image whose context drops them (CONTEXT_EXCLUDED of bazel/go/defs.bzl).",
        ),
    },
    doc = "The repository's Go files a host go build of deps reads, compiling nothing.",
)

# Keep directory headers and test-file controls under the same transition as package sources.
go_srcs_for_platform = rule(
    implementation = _go_srcs_impl,
    cfg = go_transition,
    attrs = {
        "deps": attr.label_list(
            providers = [GoArchive],
            aspects = [_go_directories],
            mandatory = True,
        ),
        "test_files": attr.bool(default = True),
        "goos": attr.string(default = "auto"),
        "goarch": attr.string(default = "auto"),
        "pure": attr.string(default = "auto"),
        "_allowlist_function_transition": attr.label(default = "@bazel_tools//tools/allowlists/function_transition_allowlist"),
    },
    doc = "The configured first-party source closure for one platform, without requesting compiled outputs.",
)

def go_test_srcs(name, of, **kwargs):
    """The go_srcs a host `go test -c` of the package of the go_test `of`, written before it in
    this package, reads beside the package's own files, which `of` itself can hold in its data.

    Its deps are `of`'s embed and deps, read from `of`, so a change Gazelle writes to `of` reaches
    it with no edit; a go_srcs over `of` would depend on `of`. `of`'s sources and the files its
    //go:embed lines name are files of this package, which `of` and each part of it hold
    (all_files of bazel/go/defs.bzl), and its directory's .go files are also its embedded library's
    go_directory. It is testonly, as `of`'s deps can be."""
    base = native.existing_rule(of)
    if not base:
        fail("go_test_srcs %s: no go_test %s is written before it in this package" % (name, of))

    # existing_rule gives a list as a tuple, and a select as itself, which takes a list added to it.
    deps = base.get("deps") or []
    go_srcs(
        name = name,
        testonly = True,
        deps = list(base.get("embed") or []) + (deps if type(deps) == "select" else list(deps)),
        **kwargs
    )
