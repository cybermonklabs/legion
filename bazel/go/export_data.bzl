"""go_export_data: the compiled types of Go packages, for a test that type-checks Go source.

A test that type-checks a package's source reads the types of everything that package imports
from the compiler's export data (go/importer's "gc" importer over a lookup). Run by go test, it
asks the go command where the compiler left them (go list -deps -export), which compiles each
package the test binary's own build did not. Under Bazel the rules_go compile of each package
already writes its export data (GoArchiveData.export_file, the .x file), and the standard
library's archives hold theirs, so a test names a go_export_data over the go_library, go_binary
or go_test targets whose packages it type-checks against, and reads those files: it runs no go
command and compiles nothing a build of those targets does not.

The target's one output is a manifest, <name>.json, which the test reads from the variable its
target names with $(rlocationpath <target>) (packages/daemon/internal/testtypes reads
LEGION_TEST_GO_EXPORT_DATA):

    {
      "packages": {"<import path>": "<runfiles path of its export data>", ...},
      "stdlib": "<runfiles path of the standard library's pkg directory>"
    }

"packages" holds every package of the deps and of everything they import, the standard library
aside; "stdlib" is the directory rules_go installs the standard library of the test's
configuration into, whose <goos>_<goarch>[_<suffix>]/<import path>.a archives hold the standard
packages' export data. Each file the manifest names is a runfile of the target.

The standard library comes from rules_go's private GoStdLib provider of @rules_go//:stdlib, the
one rules_go builds for the target configuration; a rules_go upgrade that renames it fails here.
"""

load("@rules_go//go:def.bzl", "GoArchive")
load("@rules_go//go/private:providers.bzl", "GoStdLib")

# Of a wrapped go_test's public test, the GoArchive of its inner test, as bazel/go/srcs.bzl reads
# it.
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

_inner_archive = aspect(
    implementation = _inner_archive_impl,
    doc = "Of a wrapped go_test's public test, the GoArchive of its inner test <name>_inner.",
)

def _archive(dep):
    if GoArchive in dep:
        return dep[GoArchive]
    if _InnerArchive in dep:
        return dep[_InnerArchive].archive
    fail(("go_export_data: %s is no go_binary, go_library or go_test, and no wrapped go_test whose " +
          "data holds its inner test %s_inner (bazel/go/defs.bzl)") % (dep.label, dep.label.name))

def _runfiles_path(ctx, file):
    """file's path in a runfiles tree, as $(rlocationpath) gives it: <repository>/<path>."""
    if file.short_path.startswith("../"):
        return file.short_path[len("../"):]
    return ctx.workspace_name + "/" + file.short_path

def _go_export_data_impl(ctx):
    packages = {}
    files = []
    for dep in ctx.attr.deps:
        for data in _archive(dep).transitive.to_list():
            if data.export_file == None or data.importpath in packages:
                continue
            packages[data.importpath] = _runfiles_path(ctx, data.export_file)
            files.append(data.export_file)
    stdlib = ctx.attr._stdlib[GoStdLib].root_file
    manifest = ctx.actions.declare_file(ctx.label.name + ".json")
    ctx.actions.write(manifest, json.encode_indent({
        "packages": {path: packages[path] for path in sorted(packages)},
        "stdlib": _runfiles_path(ctx, stdlib),
    }) + "\n")
    return [DefaultInfo(
        files = depset([manifest]),
        runfiles = ctx.runfiles(files = [manifest, stdlib] + files),
    )]

go_export_data = rule(
    implementation = _go_export_data_impl,
    attrs = {
        "deps": attr.label_list(
            aspects = [_inner_archive],
            mandatory = True,
            doc = "The Go targets whose packages, and everything they import, the test type-checks against, including wrapped go_test public labels.",
        ),
        "_stdlib": attr.label(default = "@rules_go//:stdlib", providers = [GoStdLib]),
    },
    doc = "A manifest of the export data rules_go compiled for deps and everything they import, and of the standard library's, as runfiles.",
)
