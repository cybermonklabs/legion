"""tracked_files: the paths the checkout's git index tracks, as a repository of one listing.

A check over every file git tracks (the private-name check, the plugin-name and kept-for-one-release
checks, the quality-class census, the CI images check's tree mode and the Gazelle diff) holds
//:tree, the files of every package, as its data; which of them git tracks is no file of the tree.
A tracked_files repository holds it, or with pathspecs the part of it a narrower check reads (the
changelog checks' tracked_changes: every path below a .changes directory and every .changie.yaml):
  listing  for each path of the checkout's index, or each the pathspecs match (git's own pathspecs,
           `:(glob)` magic among them), in the index's order, its mode (100644, 100755 or
           120000), its path, and for a symbolic link the path the link names, each field ended
           by a NUL (bazel/tracked-files.sh writes it);
  reason   empty, or why listing is empty: the workspace is no git checkout, its index holds a
           submodule among the paths read, the pathspecs match no path, or git failed;
and one target, :tracked, whose file is listing and whose runfiles hold reason. It holds no object
id: the tree's bytes are in a check's key already, so the listing changes only where a path is
added or removed, or changes its mode or the path a link names, and a run whose tracked paths are
the same reuses the result. A tracked_tree (bazel/tracked_tree.bzl) makes declared files a git
repository whose index holds these paths, and refuses an empty listing.

Bazel fetches the repository again whenever the index file changes (a git add, rm, commit or
checkout writes it), which rctx.watch follows also after a refusal, so the listing comes back with
the change that ends it, or the reader does, or the workspace's .git appears or goes.
"""

_BUILD = """\
filegroup(
    name = "tracked",
    srcs = ["listing"],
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
        ["bash", reader, str(workspace), str(rctx.path("listing"))] + rctx.attr.pathspecs,
        timeout = 300,
    )
    # The reader prints the index's path before it lists anything, so it is watched also where the
    # listing fails: a submodule staged and then removed, say.
    index = result.stdout.strip()
    if index:
        rctx.watch(index)
    if result.return_code == 0:
        reason = ""
    else:
        rctx.file("listing", "", executable = False)
        reason = "tracked_files: bazel/tracked-files.sh exited %d: %s" % (result.return_code, result.stderr.strip())
    rctx.file("reason", reason + "\n" if reason else "", executable = False)
    rctx.file("BUILD.bazel", _BUILD, executable = False)

tracked_files = repository_rule(
    implementation = _tracked_files_impl,
    attrs = {
        "pathspecs": attr.string_list(doc = "git pathspecs, from the workspace's root: only the index paths they match are listed. None lists every path."),
        "_reader": attr.label(default = "//bazel:tracked-files.sh", allow_single_file = True),
        "_workspace": attr.label(default = "//:MODULE.bazel", allow_single_file = True),
    },
    doc = "The paths the checkout's git index tracks, or those of them pathspecs match, with their modes and link targets, as the target :tracked.",
)
