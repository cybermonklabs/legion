"""tracked_tree: declared files made a git repository of the paths the checkout tracks, once.

One action (bazel/tools/tracked-tree.sh build) copies the files of srcs, source files of the main
repository, to their paths in a directory, and makes the directory a git repository whose index
holds the paths of listing, a tracked_files repository's (bazel/tracked_files.bzl), with their modes:
a tracked file a .gitignore ignores is tracked there, a declared file git does not track is
untracked, a listed link is in the index with nothing at its path, and a listed file srcs lack fails
the action, naming it. The index is the only git state (object ids hashed, no object written, no
file time), so the directory's bytes are a function of srcs and listing, and Bazel reuses it, and
the results of the tests that read it, until one of them changes. With commit, for a check that
reads HEAD rather than the index (release-push.sh's fold-check and fold-orphans), the action also
writes the objects, uncompressed, and one commit of the index by a fixed author and date, so HEAD
is the index and the bytes are still a function of srcs and listing.

The source_tree_tracked tool (bazel/tools/defs.bzl) gives a test //:tracked_tree, which a check
over every file git tracks reads in place: the tests that hold it share the one copy, where a copy
per test cost each of them the whole tree. The source_tree_tracked_changes tool gives the changelog
checks //.github/scripts:release_push_changelog_tree, the changelog files with commit."""

def _main_path(file):
    if not file.is_source or file.owner.workspace_name:
        fail("tracked_tree: %s is no source file of the main repository, so it has no path in the tree" % file)
    return file.path

def _tracked_tree_impl(ctx):
    out = ctx.actions.declare_directory(ctx.label.name)
    arguments = ctx.actions.args()
    arguments.add("build")
    if ctx.attr.commit:
        arguments.add("--commit")
    arguments.add(ctx.file.listing)
    arguments.add(out.path)
    files = ctx.actions.args()
    files.use_param_file("%s", use_always = True)
    files.set_param_file_format("multiline")
    files.add_all(ctx.files.srcs, map_each = _main_path)
    ctx.actions.run(
        executable = ctx.file._tool,
        arguments = [arguments, files],
        inputs = depset([ctx.file.listing] + ctx.files.srcs, transitive = [ctx.attr.listing[DefaultInfo].default_runfiles.files]),
        outputs = [out],
        mnemonic = "TrackedTree",
        progress_message = "Making %{label} a git repository of the tracked paths",
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles(files = [out]))]

tracked_tree = rule(
    implementation = _tracked_tree_impl,
    attrs = {
        "commit": attr.bool(default = False, doc = "Also write the objects and one commit of the index, so HEAD is the index."),
        "listing": attr.label(mandatory = True, allow_single_file = True, doc = "A tracked_files repository's :tracked."),
        "srcs": attr.label_list(allow_files = True, mandatory = True, doc = "The declared files, which must hold every listed file."),
        "_tool": attr.label(default = "//bazel/tools:tracked-tree.sh", allow_single_file = True, executable = True, cfg = "exec"),
    },
    doc = "Declared files made a git repository whose index holds the checkout's tracked paths, as one directory.",
)
