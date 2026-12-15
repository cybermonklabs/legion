"""go_package_srcs: the source files of packages a Go library builds with, by import path.

A test that reads the source of a package of another module names in its data a go_package_srcs
over its own library and that package's import path, and finds the files through
$(rlocationpaths) in its env. The files are each package's srcs as rules_go compiles them into the
library's build (GoArchiveData), so they come from the module version the build pins, and the test
reads no module cache and runs in the sandbox. It compiles nothing: only the source files are its
outputs. The source files of a package Gazelle writes for another module are private to that
package, and an internal package's rules to that module, but Bazel checks visibility on direct
dependencies alone, so the library that imports a package reaches its files.
"""

load("@rules_go//go:def.bzl", "GoArchive")

def _go_package_srcs_impl(ctx):
    files = []
    missing = list(ctx.attr.importpaths)
    for package in ctx.attr.library[GoArchive].transitive.to_list():
        if package.importpath in missing:
            missing.remove(package.importpath)
            files.extend(package.srcs)
    if missing:
        fail("go_package_srcs: %s builds with no package %s" % (ctx.attr.library.label, ", ".join(missing)))
    files = depset(files)
    return [DefaultInfo(files = files, runfiles = ctx.runfiles(transitive_files = files))]

go_package_srcs = rule(
    implementation = _go_package_srcs_impl,
    attrs = {
        "importpaths": attr.string_list(
            mandatory = True,
            doc = "The import paths of the packages whose sources are read.",
        ),
        "library": attr.label(
            mandatory = True,
            providers = [GoArchive],
            doc = "The Go target that builds with each package of importpaths.",
        ),
    },
    doc = "The source files of the packages of importpaths that library builds with, compiling nothing.",
)
