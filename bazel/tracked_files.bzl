"""tracked_files: the paths the checkout's git index tracks, as a repository of one listing.

A check over every file git tracks holds //:tree, the files of every package, as its data.
Which of them git tracks is no file of the tree.
A tracked_files repository holds it:
  listing  for each path of the checkout's index, in the index's order, its mode (100644, 100755
           or 120000), its path, and for a symbolic link the path the link names, each field
           ended by a NUL (bazel/tracked-files.sh writes it);
  reason   empty, or why listing is empty: the workspace is no git checkout, its index holds a
           submodule, or git failed;
and one target, :tracked, whose file is listing and whose runfiles hold reason. It holds no object
id: the tree's bytes are in a check's key already, so the listing changes only where a path is
added or removed, or changes its mode or the path a link names, and a run whose tracked paths are
the same reuses the result. A tracked_tree (bazel/tracked_tree.bzl) makes declared files a git
repository whose index holds these paths, and refuses an empty listing.

Bazel fetches the repository again whenever the index file changes (a git add, rm, commit or
checkout writes it), the reader changes, or the workspace's .git or an indexed path changes.
The listing leaves out a path missing from the working tree, even if the index still lists it.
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
    watch_paths = rctx.path("watch-paths")
    result = rctx.execute(
        ["bash", reader, str(workspace), str(rctx.path("listing"))],
        environment = {"TRACKED_FILES_WATCH_PATHS": str(watch_paths)},
        timeout = 300,
        working_directory = str(workspace),
    )

    # The reader prints the index's path first, also where the listing then fails (a submodule),
    # so the change that ends a refusal fetches the listing again.
    index = result.stdout.removesuffix("\n")
    if index:
        rctx.watch(index)
    if watch_paths.exists:
        # Watching directory entries would fail when a directory disappears between builds:
        # Bazel's directory-listing dependency assumes the old directory still exists.
        for path in rctx.read(watch_paths, watch = "no").split("\000"):
            if path:
                rctx.watch(workspace.get_child(path))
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
        "_reader": attr.label(default = "//bazel:tracked-files.sh", allow_single_file = True),
        "_workspace": attr.label(default = "//:MODULE.bazel", allow_single_file = True),
    },
    doc = "The paths the checkout's git index tracks, with their modes and link targets, as the target :tracked.",
)
