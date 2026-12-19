"""tree_without(name, tree, paths): the files of `tree`, a file group of a repository, less those at
`paths`, each relative to that repository's root. A package outside a repository names one of its
files only where the repository exports it, so a layer drops a file of a repository through this
rule.
"""

def _tree_without_impl(ctx):
    dropped = {path: None for path in ctx.attr.paths}
    return [DefaultInfo(files = depset([
        f
        for f in ctx.files.tree
        if f.path.removeprefix(f.owner.workspace_root + "/") not in dropped
    ]))]

tree_without = rule(
    implementation = _tree_without_impl,
    attrs = {
        "paths": attr.string_list(mandatory = True, doc = "The paths to leave out, from the repository's root."),
        "tree": attr.label(mandatory = True, allow_files = True, doc = "The file group."),
    },
    doc = "A file group of a repository, less the files at some of its paths.",
)
