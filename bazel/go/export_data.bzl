"""go_export_data: the compiled types of Go packages, for a test that type-checks Go source.

A test that type-checks a package's source reads the types of everything that package imports
from the compiler's export data (go/importer's "gc" importer over a lookup). Run by go test, it
asks the go command where the compiler left them (go list -deps -export), which compiles each
package the test binary's own build did not. Under Bazel the rules_go compile of each package
already writes its export data (GoArchiveData.export_file, the .x file), and the standard
library's archives hold theirs, so a test names a go_export_data over the go_library, go_binary
or go_test targets whose packages it type-checks against, or over a go_archive_tree, and reads
those files: it runs no go command and compiles nothing a build of those targets does not.

go_archive_tree is the rule of the aggregate of that name every package declares
(bazel/go/defs.bzl): the compiled packages of the package's go_library targets and of its
subpackages' aggregates, with everything they import. A go_export_data over a module directory's
go_archive_tree holds every go_library of the module, so a package added to the module joins it
with no edit to the test's BUILD file.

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
packages' export data. Each file the manifest names is a runfile of the target. The manifest
gives an import path one export file, so two archives that give one import path different
export files fail the target, naming both.

The standard library comes from rules_go's private GoStdLib provider of @rules_go//:stdlib, the
one rules_go builds for the target configuration; a rules_go upgrade that renames it fails here.
"""

load("@rules_go//go:def.bzl", "GoArchive")
load("@rules_go//go/private:providers.bzl", "GoStdLib")
load(":inner_archive.bzl", "go_archive", "inner_archive")

GoArchiveTreeInfo = provider(
    doc = "The compiled packages of a go_archive_tree.",
    fields = {"transitive": "a depset of GoArchiveData: each of the tree's go_library targets' and everything they import"},
)

def _go_archive_tree_impl(ctx):
    libraries = [library[GoArchive].transitive for library in ctx.attr.libraries]
    trees = [tree[GoArchiveTreeInfo].transitive for tree in ctx.attr.trees]
    return [GoArchiveTreeInfo(transitive = depset(transitive = libraries + trees))]

go_archive_tree = rule(
    implementation = _go_archive_tree_impl,
    attrs = {
        "libraries": attr.label_list(
            providers = [GoArchive],
            doc = "The package's go_library targets.",
        ),
        "trees": attr.label_list(
            providers = [GoArchiveTreeInfo],
            doc = "The aggregates below the package whose packages the tree holds.",
        ),
    },
    doc = "The union of libraries' GoArchive transitive data and of trees', as a GoArchiveTreeInfo.",
)

def _archives(dep):
    if GoArchiveTreeInfo in dep:
        return dep[GoArchiveTreeInfo].transitive
    return go_archive("go_export_data", dep).transitive

def _runfiles_path(ctx, file):
    """file's path in a runfiles tree, as $(rlocationpath) gives it: <repository>/<path>."""
    if file.short_path.startswith("../"):
        return file.short_path[len("../"):]
    return ctx.workspace_name + "/" + file.short_path

def _go_export_data_impl(ctx):
    claims = {}
    files = []
    for data in depset(transitive = [_archives(dep) for dep in ctx.attr.deps]).to_list():
        if data.export_file == None:
            continue
        claim = claims.get(data.importpath)
        if claim == None:
            claims[data.importpath] = data
            files.append(data.export_file)
        elif claim.export_file != data.export_file:
            fail("go_export_data %s: the archives %s (%s) and %s (%s) both give the import path %s, and the manifest gives an import path one export file" % (
                ctx.label,
                claim.label,
                claim.export_file.path,
                data.label,
                data.export_file.path,
                data.importpath,
            ))
    packages = {path: _runfiles_path(ctx, claim.export_file) for path, claim in claims.items()}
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
            aspects = [inner_archive],
            mandatory = True,
            doc = "The Go targets whose packages, and everything they import, the test type-checks against, including wrapped go_test public labels, or go_archive_tree aggregates.",
        ),
        "_stdlib": attr.label(default = "@rules_go//:stdlib", providers = [GoStdLib]),
    },
    doc = "A manifest of the export data rules_go compiled for deps and everything they import, and of the standard library's, as runfiles.",
)
