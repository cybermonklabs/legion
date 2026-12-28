load("@legion_workspace_packages//:architecture_files.bzl", "ARCHITECTURE_FILES")
load("@legion_workspace_packages//:packages.bzl", "PACKAGES")

_LOCAL_GROUPS = {
    "all": ["all_files"],
    "architecture": ["architecture_files"],
    "gazelle": ["gazelle_files"],
    "go": ["go_files", "go_tree_srcs"],
    "go_validation": ["go_tree_srcs"],
    "imports": ["go_import_files"],
    "migrations": ["envoy_migration_up_sql"],
    "sleeps": ["go_sleeps"],
}
_MODULE_BY_PACKAGE = dict(PACKAGES)

def workspace_sources(name, kind = "all"):
    """Declare a flat group where a consumer actually reads the sources below a package."""
    package = native.package_name()
    prefix = package + "/" if package else ""
    module = _MODULE_BY_PACKAGE[package]
    local_groups = _LOCAL_GROUPS[kind]
    packages = PACKAGES
    if kind == "architecture":
        packages = [(child, _MODULE_BY_PACKAGE[child]) for child in sorted({child: None for child in ARCHITECTURE_FILES.values()})]
    native.filegroup(
        name = name,
        srcs = [
            "//%s:%s" % (child, group)
            for child, child_module in packages
            if (child == package or child[:len(prefix)] == prefix) and (kind not in ["go", "go_validation"] or child_module == module)
            for group in local_groups
        ],
        output_group = "go_validation" if kind == "go_validation" else "",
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
