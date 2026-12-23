load("@legion_workspace_packages//:packages.bzl", "PACKAGES")

_LOCAL_GROUPS = {
    "all": ["all_files"],
    "context": ["context_files"],
    "go": ["go_files", "go_tree_srcs"],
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
    native.filegroup(
        name = name,
        srcs = [
            "//%s:%s" % (child, group)
            for child, child_module in PACKAGES
            if (child == package or child[:len(prefix)] == prefix) and (kind != "go" or child_module == module)
            for group in local_groups
        ],
        visibility = ["//visibility:public"],
    )
