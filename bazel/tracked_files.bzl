"""tracked_files: the paths the checkout's git index tracks, as a repository of one listing.

A check over every file git tracks (the private-name check, the plugin-name and kept-for-one-release
checks, the quality-class census, the CI images check's tree mode and the Gazelle diff) holds
//:tree, the files of every package, as its data; which of them git tracks is no file of the tree.
A tracked_files repository holds it:
  tracked  for each path of the checkout's index, in the index's order, its mode (100644, 100755
           or 120000), its path, and for a symbolic link the path the link names, each field
           ended by a NUL (bazel/tracked-files.sh writes it);
  reason   empty, or why tracked is empty: the workspace is no git checkout, its index holds a
           submodule, or git failed;
and one target, :tracked, whose file is tracked and whose runfiles hold reason. It holds no object
id: the tree's bytes are in a check's key already, so the listing changes only where a path is
added or removed, or changes its mode or the path a link names, and a run whose tracked paths are
the same reuses the result. The source_tree_tracked tool (bazel/tools/defs.bzl) makes a test's
declared files a git repository whose index holds these paths, and refuses an empty listing.

Bazel fetches the repository again whenever the index file changes (a git add, rm, commit or
checkout writes it), which rctx.watch follows, or the reader does, or the workspace's .git appears
or goes.
"""

_BUILD = """\
filegroup(
    name = "tracked",
    srcs = ["tracked"],
    data = ["reason"],
    visibility = ["//visibility:public"],
)
"""

def _tracked_files_impl(rctx):
    workspace = rctx.path(rctx.attr._workspace).dirname
    reader = rctx.path(rctx.attr._reader)
    rctx.watch(reader)
    rctx.watch(workspace.get_child(".git"))
    result = rctx.execute(
        ["bash", reader, str(workspace), str(rctx.path("tracked"))],
        timeout = 300,
    )
    if result.return_code == 0:
        rctx.watch(result.stdout.strip())
        reason = ""
    else:
        rctx.file("tracked", "", executable = False)
        reason = "tracked_files: bazel/tracked-files.sh exited %d: %s" % (result.return_code, result.stderr.strip())
    rctx.file("reason", reason + "\n" if reason else "", executable = False)
    rctx.file("BUILD.bazel", _BUILD, executable = False)

tracked_files = repository_rule(
    implementation = _tracked_files_impl,
    attrs = {
        "_reader": attr.label(default = "//bazel:tracked-files.sh", allow_single_file = True),
        "_workspace": attr.label(default = "//:MODULE.bazel", allow_single_file = True),
    },
    doc = "The paths the checkout's git index tracks, with their modes and link targets, as the target :tracked.",
)
