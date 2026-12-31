load(":module_proxy.bzl", "go_import_skeleton")
load(":workspace_sources.bzl", "workspace_source_labels")

def workspace_import_skeleton(name, srcs, outside_modules, **kwargs):
    """Keep imports and nested module boundaries for workspace and held modules."""
    go_import_skeleton(
        name = name,
        srcs = srcs + [label for module in outside_modules for label in workspace_source_labels(module, "imports")],
        **kwargs
    )
