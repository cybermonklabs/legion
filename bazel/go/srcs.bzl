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

Its output group external_importpaths is one file, <name>.external_importpaths: the import path of
every package of another module the deps build with, one a line in byte order, which a
go_build_cache (bazel/go/build_cache.bzl) compiles ahead of a test's go commands.
"""

load(":inner_archive.bzl", "go_archive", "inner_archive")

def _go_srcs_impl(ctx):
    external = {importpath: True for importpath in ctx.attr.external_importpaths}
    found = {}
    others = {}
    files = []
    for dep in ctx.attr.deps:
        for package in go_archive("go_srcs", dep).transitive.to_list():
            if package.label.workspace_name:
                others[package.importpath] = True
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
    listing = ctx.actions.declare_file(ctx.label.name + ".external_importpaths")
    ctx.actions.write(listing, "".join([path + "\n" for path in sorted(others)]))
    return [
        DefaultInfo(files = files, runfiles = ctx.runfiles(transitive_files = files)),
        OutputGroupInfo(external_importpaths = depset([listing])),
    ]

go_srcs = rule(
    implementation = _go_srcs_impl,
    attrs = {
        "deps": attr.label_list(
            aspects = [inner_archive],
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
