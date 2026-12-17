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
The aspect takes that test's GoArchive, as for a direct Go test dependency.

A test that reads the source files of a package of another module names that package's import
path in external_importpaths of a go_srcs whose deps build with it, and finds the files through
$(rlocationpaths) in its env. They are the package's srcs and embedsrcs at the module version the
build pins, so the test reads no module cache and runs in the sandbox. A package of another module
that external_importpaths does not name, a dep's own included, is left out: the host go fetches it
from its proxy or its module cache. The rules Gazelle writes for another module keep a package's
files private to it, and an internal package private to that module, but Bazel checks visibility
on direct dependencies alone, so a dep that imports the package reaches its files.
"""

load("@rules_go//go:def.bzl", "GoArchive")

_InnerArchiveInfo = provider(
    doc = "The GoArchive of the inner test of a wrapped go_test, read from its public test.",
    fields = {"archive": "the inner test's GoArchive"},
)

def _inner_archive_impl(target, ctx):
    if GoArchive in target:
        return []
    inner = (target.label.workspace_name, target.label.package, target.label.name + "_inner")
    for dep in getattr(ctx.rule.attr, "data", None) or []:
        if (dep.label.workspace_name, dep.label.package, dep.label.name) == inner and GoArchive in dep:
            return [_InnerArchiveInfo(archive = dep[GoArchive])]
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
    if _InnerArchiveInfo in dep:
        return dep[_InnerArchiveInfo].archive
    fail(("go_srcs: %s is no go_binary, go_library or go_test, and no wrapped go_test whose data " +
          "holds its inner test %s_inner (bazel/go/defs.bzl)") % (dep.label, dep.label.name))

def _go_srcs_impl(ctx):
    external = {importpath: True for importpath in ctx.attr.external_importpaths}
    found = {}
    files = []
    for dep in ctx.attr.deps:
        for package in _archive(dep).transitive.to_list():
            if package.label.workspace_name:
                if package.importpath not in external:
                    # A package the host go fetches from its proxy or its module cache.
                    continue
                found[package.importpath] = True

            # _embedsrcs is rules_go 0.65.0's own field of GoArchiveData (actions/archive.bzl):
            # the files a package's //go:embed lines name.
            files.extend([f for f in package.srcs + package._embedsrcs if f.is_source])
    missing = [importpath for importpath in ctx.attr.external_importpaths if importpath not in found]
    if missing:
        fail("go_srcs: the deps of %s build with no package of another module %s" % (ctx.label, ", ".join(missing)))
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
        "external_importpaths": attr.string_list(
            doc = "The import paths of packages of other modules that deps build with, whose sources are also read.",
        ),
    },
    doc = "The repository's Go sources a host go build of deps reads, and those of the packages of " +
          "other modules external_importpaths names, compiling nothing.",
)
