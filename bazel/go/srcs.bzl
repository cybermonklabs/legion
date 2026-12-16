"""go_srcs: the repository's own Go sources a host `go build` of some Go packages reads.

A Bun or shell test that runs `go build`, `go run` or `go test -c` itself names in its data a
go_srcs over the go_binary, go_library or go_test targets of the packages it builds. The target's
deps are those targets, so a change to any package they import reaches the test; its files are
the sources of each of them and of every
package of this repository they import (each package's srcs and embedsrcs, as rules_go holds
them), which the test's copy of its declared files must hold for the host go to build them. It
compiles nothing: only the source files are its outputs. The test also holds //:go_work, the
workspace and module files the host go reads.

A wrapped go_test is named by its public label, whose data directly holds the inner Go test.
The aspect takes that test's GoArchive, as for a direct Go test dependency.
"""

load("@rules_go//go:def.bzl", "GoArchive")

_InnerArchive = provider(
    doc = "The GoArchive of the inner test of a wrapped go_test, read from its public test.",
    fields = {"archive": "the inner test's GoArchive"},
)

def _inner_archive_impl(target, ctx):
    if GoArchive in target:
        return []
    inner = (target.label.workspace_name, target.label.package, target.label.name + "_inner")
    for dep in getattr(ctx.rule.attr, "data", None) or []:
        if (dep.label.workspace_name, dep.label.package, dep.label.name) == inner and GoArchive in dep:
            return [_InnerArchive(archive = dep[GoArchive])]
    return []

# Applied to each dep alone (it follows no attribute further): of a wrapped go_test's public test,
# the GoArchive of its inner test.
_inner_archive = aspect(
    implementation = _inner_archive_impl,
    doc = "Of a wrapped go_test's public test, the GoArchive of its inner test <name>_inner.",
)

def _archive(dep):
    if GoArchive in dep:
        return dep[GoArchive]
    if _InnerArchive in dep:
        return dep[_InnerArchive].archive
    fail(("go_srcs: %s is no go_binary, go_library or go_test, and no wrapped go_test whose data " +
          "holds its inner test %s_inner (bazel/go/defs.bzl)") % (dep.label, dep.label.name))

def _go_srcs_impl(ctx):
    files = []
    for dep in ctx.attr.deps:
        for package in _archive(dep).transitive.to_list():
            if package.label.workspace_name:
                # A module the host go fetches from its proxy or its module cache.
                continue

            # _embedsrcs is rules_go 0.65.0's own field of GoArchiveData (actions/archive.bzl):
            # the files a package's //go:embed lines name.
            files.extend([f for f in package.srcs + package._embedsrcs if f.is_source])
    files = depset(files)
    return [DefaultInfo(files = files, runfiles = ctx.runfiles(transitive_files = files))]

go_srcs = rule(
    implementation = _go_srcs_impl,
    attrs = {
        "deps": attr.label_list(
            aspects = [_inner_archive],
            mandatory = True,
            doc = "The Go targets whose sources are read, including wrapped go_test public labels.",
        ),
    },
    doc = "The repository's Go sources a host go build of deps reads, compiling nothing.",
)

_TREE_COMMAND = """
set -euo pipefail
out=$1
while IFS=$'\\t' read -r from to; do
  case $to in */*) mkdir -p "$out/${to%/*}" ;; esac
  cp -- "$from" "$out/$to"
done < "$2"
"""

def _go_source_tree_impl(ctx):
    files = depset(transitive = [src[DefaultInfo].files for src in ctx.attr.srcs]).to_list()
    for file in files:
        if file.owner.workspace_name:
            fail("%s: %s is a file of the repository @%s, which a host go reads from its module proxy" % (ctx.label, file.short_path, file.owner.workspace_name))
    tree = ctx.actions.declare_directory(ctx.label.name)
    listing = ctx.actions.declare_file(ctx.label.name + ".files")
    ctx.actions.write(listing, "".join(["%s\t%s\n" % (file.path, file.short_path) for file in files]))
    ctx.actions.run_shell(
        command = _TREE_COMMAND,
        arguments = [tree.path, listing.path],
        inputs = files + [listing],
        outputs = [tree],
        mnemonic = "GoSourceTree",
        progress_message = "Laying out the Go sources of %{label}",
    )
    return [DefaultInfo(files = depset([tree]), runfiles = ctx.runfiles(files = [tree]))]

go_source_tree = rule(
    implementation = _go_source_tree_impl,
    attrs = {
        "srcs": attr.label_list(
            allow_files = True,
            mandatory = True,
            doc = "The files of the tree: a go_srcs, and //:go_work for the workspace and module files.",
        ),
    },
    doc = """One directory holding srcs at their paths from the repository's root.

A Go test that runs a host go build of this repository (cmdtest, with the go tool of
bazel/tools/defs.bzl) names it in ENVOY_TEST_GO_SOURCES, and cmdtest builds in a copy of it in real
files: go:embed refuses a link, and the runfiles tree, like a directory a sandbox stages, holds
links. One directory, so the copy takes these files alone and none of the target's other runfiles.
""",
)
