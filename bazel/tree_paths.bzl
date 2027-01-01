"""tree_paths: the listing of a tree aggregate's files (the root's :tree), one path from the repository's
root a line, sorted, for a test that asks which files the checkout holds and runs where `git ls-files`
cannot answer: under Bazel, with its runfiles and no git repository.

The listing is written at analysis from the files' paths alone, so the test's key holds the names of the
files and none of their contents: an edit to a file leaves the listing as it was, and adding, removing or
renaming one changes it.
"""

def _tree_paths_impl(ctx):
    paths = {file.short_path: None for file in ctx.files.srcs if file.is_source and not file.short_path.startswith("../")}
    if not paths:
        fail("%s: srcs hold no source file of the main repository" % ctx.label)
    listing = ctx.actions.declare_file(ctx.label.name + ".txt")
    ctx.actions.write(listing, "".join([path + "\n" for path in sorted(paths.keys())]))
    return [DefaultInfo(files = depset([listing]), runfiles = ctx.runfiles([listing]))]

tree_paths = rule(
    implementation = _tree_paths_impl,
    attrs = {"srcs": attr.label_list(allow_files = True, mandatory = True, doc = "The tree: a :tree aggregate.")},
    doc = "The paths of srcs' source files, one a line, sorted, with none of their contents among the inputs.",
)
