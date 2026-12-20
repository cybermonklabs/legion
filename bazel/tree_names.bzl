"""tree_names: the paths of the files of a tree aggregate (a go_tree or tree filegroup,
bazel/tree-aggregates.sh) with none of their bytes, as the data of a check that reads only whether a
file or a directory is there.

A census test that stats each file or package directory its rule names, and reads none of them (the
code-rule analyzers' tests of packages/envoy/internal/lint, through linttest.RequireFiles and
RequirePackages), reads the tree's names alone. With the tree as its data, its key holds the bytes
of every file, and an edit to any of them runs it again for nothing. tree_names puts the one empty
file it writes at the runfiles path of each file of srcs, so the test finds each file, and each
directory, where the tree has one, and its key holds the paths alone: an edit to a file leaves the
test's key as it was, so Bazel answers it from its cache, and a file added, moved or deleted changes
the key. It reads paths only, at analysis. The target still depends on srcs in the build graph, so
a selection that hashes the graph (bazel-diff) still selects the test on such an edit, and the
cache answers it.

Give it only to a check that reads no byte of these files: each reads as empty. A path the test
also holds as a file of its own (its package's test_files) keeps that file: Bazel puts a test's
runfiles files over these symlinks.
"""

def _tree_names_impl(ctx):
    empty = ctx.actions.declare_file(ctx.label.name + ".empty")
    ctx.actions.write(empty, "")
    symlinks = {}
    root_symlinks = {}
    for file in ctx.files.srcs:
        path = file.short_path

        # A file of another repository's short_path starts ../<repository>/; its runfiles path is
        # <repository>/..., from the runfiles root.
        if path.startswith("../"):
            root_symlinks[path[len("../"):]] = empty
        else:
            symlinks[path] = empty
    if not symlinks and not root_symlinks:
        fail("%s: srcs hold no file: a census over no name proves nothing" % ctx.label)
    return [DefaultInfo(
        files = depset(),
        runfiles = ctx.runfiles(symlinks = symlinks, root_symlinks = root_symlinks),
    )]

tree_names = rule(
    implementation = _tree_names_impl,
    attrs = {
        "srcs": attr.label_list(allow_files = True, mandatory = True, doc = "The tree: a go_tree or tree aggregate."),
    },
    doc = "The runfiles paths of srcs' files, each the same empty file, for a check that reads names alone.",
)
