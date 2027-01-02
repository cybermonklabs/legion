def _tracked_files_impl(rctx):
    git_entry = rctx.workspace_root.get_child(".git")
    rctx.watch(git_entry)
    listed = ""
    if git_entry.exists:
        git = rctx.which("git")
        if not git:
            fail("tracked_files: git is required to list the tracked files of %s" % ", ".join(rctx.attr.paths))
        root = str(rctx.workspace_root)
        index = rctx.execute([git, "rev-parse", "--path-format=absolute", "--git-path", "index"], working_directory = root)
        if index.return_code:
            fail("tracked_files: could not find the workspace's Git index: %s" % index.stderr)
        rctx.watch(rctx.path(index.stdout.strip()))
        files = rctx.execute([git, "ls-files", "-z", "--deduplicate", "--"] + rctx.attr.paths, working_directory = root)
        if files.return_code:
            fail("tracked_files: could not list the workspace's tracked files: %s" % files.stderr)
        listed = files.stdout
    rctx.file("tracked", listed, executable = False)
    rctx.file("BUILD.bazel", 'exports_files(["tracked"])\n', executable = False)

tracked_files = repository_rule(
    implementation = _tracked_files_impl,
    attrs = {
        "paths": attr.string_list(mandatory = True, allow_empty = False, doc = "The paths below the repository's root whose tracked files the list holds."),
    },
    doc = "The NUL-terminated paths of the files below paths that the workspace's Git index holds, as the file :tracked: a glob also takes a file that git does not track. Empty for a workspace with no .git.",
)
