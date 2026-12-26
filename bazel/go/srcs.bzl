"""go_srcs: the source files of Go packages, for a host `go build` or a test that reads them.

A Bun or shell test that runs `go build`, `go run` or `go test -c` itself names in its data a
go_srcs over the go_binary, go_library or go_test targets of the packages it builds. The target's
deps are those targets, so a change to any package they import reaches the test; its files are
the sources of each of them and of every
package of this repository they import (each package's srcs and embedsrcs, as rules_go holds
them), which the test's copy of its declared files must hold for the host go to build them. It
compiles nothing: only the source files are its outputs. The test also holds //:go_work, the
workspace and module files the host go reads.

A wrapped go_test is named by its public label, whose data directly holds the inner Go test.
bazel/go/inner_archive.bzl's aspect takes that test's GoArchive, as for a direct Go test
dependency.

A test that reads the source files of a package of another module names that package's import
path in external_importpaths of a go_srcs whose deps build with it, and finds the files through
$(rlocationpaths) in its env. They are the package's srcs and embedsrcs at the module version the
build pins, so the test reads no module cache and runs in the sandbox. A package of another module
that external_importpaths does not name, a dep's own included, is left out: the host go fetches it
from its proxy or its module cache. The rules Gazelle writes for another module keep a package's
files private to it, and an internal package private to that module, but Bazel checks visibility
on direct dependencies alone, so a dep that imports the package reaches its files.
"""

load(":inner_archive.bzl", "go_archive", "inner_archive")
load(":record.bzl", "RECORD_FLAG")

def _as_written_impl(_settings, _attr):
    return {RECORD_FLAG: False}

# A host go reads the files a person wrote. Under //bazel/go:record a package's sources are the
# recorder's rewritten copies, which are no source files and stand in a directory of their target's,
# so without this the tree a test builds would hold no file of that package at all.
_as_written = transition(implementation = _as_written_impl, inputs = [], outputs = [RECORD_FLAG])

def _go_srcs_impl(ctx):
    external = {importpath: True for importpath in ctx.attr.external_importpaths}
    found = {}
    files = []
    deps = []
    for dep in ctx.attr.deps:
        deps.extend(dep if type(dep) == "list" else [dep])
    for dep in deps:
        for package in go_archive("go_srcs", dep).transitive.to_list():
            if package.label.workspace_name:
                if package.importpath not in external:
                    continue
                found[package.importpath] = True

            files.extend([f for f in package.srcs + package._embedsrcs if f.is_source])
    missing = [importpath for importpath in ctx.attr.external_importpaths if importpath not in found]
    if missing:
        fail("go_srcs: the deps of %s build with no package of another module %s" % (ctx.label, ", ".join(missing)))
    files = depset(files)
    return [
        DefaultInfo(files = files, runfiles = ctx.runfiles(transitive_files = files)),
        OutputGroupInfo(go_validation = depset(transitive = [
            dep[OutputGroupInfo]._validation
            for dep in deps
            if OutputGroupInfo in dep and hasattr(dep[OutputGroupInfo], "_validation")
        ])),
    ]

go_srcs = rule(
    implementation = _go_srcs_impl,
    attrs = {
        "deps": attr.label_list(
            aspects = [inner_archive],
            cfg = _as_written,
            mandatory = True,
            doc = "The Go targets whose sources are read, including wrapped go_test public labels.",
        ),
        "external_importpaths": attr.string_list(
            doc = "The import paths of packages of other modules that deps build with, whose sources are also read.",
        ),
        "_allowlist_function_transition": attr.label(default = "@bazel_tools//tools/allowlists/function_transition_allowlist"),
    },
    doc = "The repository's Go sources a host go build of deps reads, and those of the packages of " +
          "other modules external_importpaths names, compiling nothing.",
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

A build action that runs go on this repository's sources takes it as one input
(dispatch_next_release_build, packages/envoy/scripts/defs.bzl, which builds release N+1 of
envoy-dispatch with migrations edited) and builds in a copy of it in real files: go:embed refuses a
link, and the files a sandbox stages are links. One directory, so the action holds these files alone.
""",
)
