load("@legion_workspace_packages//:packages.bzl", "PACKAGES")
load(":vet_roots.bzl", "vet_root")

_LOCAL_GROUPS = {
    "all": ["all_files"],
    "architecture": ["architecture_files"],
    "gazelle": ["gazelle_files"],
    "go": ["go_files", "go_tree_srcs"],
    "go_files": ["go_files"],
    "imports": ["go_import_files"],
    "migrations": ["envoy_migration_up_sql"],
}
_MODULE_BY_PACKAGE = dict(PACKAGES)

def workspace_source_labels(package, kind):
    """Return the labels in a workspace source group."""
    prefix = package + "/" if package else ""
    module = _MODULE_BY_PACKAGE.get(package)
    root = vet_root(package)
    return [
        "//%s:%s" % (child, group)
        for child, child_module in PACKAGES
        if (child == package or child[:len(prefix)] == prefix) and (kind not in ["go", "go_files"] or child_module == module and vet_root(child) == root)
        for group in _LOCAL_GROUPS[kind]
    ]

def workspace_sources(name, kind = "all"):
    """Declare a flat group where a consumer actually reads the sources below a package."""
    native.filegroup(
        name = name,
        srcs = workspace_source_labels(native.package_name(), kind),
        visibility = ["//visibility:public"],
    )

def _gazelle_diff_test_impl(ctx):
    # Give Gazelle paths for embed matching without declaring their contents.
    # Keep the workspace separate from the test executable and tool runfiles.
    empty = ctx.actions.declare_file(ctx.label.name + ".empty")
    ctx.actions.write(empty, "")
    workspace = {path: empty for path in ctx.attr.paths}
    workspace.update({file.short_path: file for file in ctx.files.srcs})

    runner = ctx.actions.declare_file(ctx.label.name + ".sh")
    gazelle = ctx.executable.gazelle
    ctx.actions.write(runner, """#!/usr/bin/env bash
set -eu
export RUNFILES_DIR="$TEST_SRCDIR"
export BUILD_WORKSPACE_DIRECTORY="$TEST_SRCDIR/gazelle_workspace"
exec "$TEST_SRCDIR/%s/%s" -mode=diff
""" % (ctx.workspace_name, gazelle.short_path), is_executable = True)
    return [DefaultInfo(
        executable = runner,
        runfiles = ctx.runfiles(
            files = [gazelle],
            root_symlinks = {"gazelle_workspace/" + path: file for path, file in workspace.items()},
        ).merge(ctx.attr.gazelle[DefaultInfo].default_runfiles),
    )]

workspace_gazelle_test = rule(
    implementation = _gazelle_diff_test_impl,
    attrs = {
        "gazelle": attr.label(cfg = "target", executable = True, mandatory = True),
        "paths": attr.string_list(),
        "srcs": attr.label_list(allow_files = True),
    },
    test = True,
)
