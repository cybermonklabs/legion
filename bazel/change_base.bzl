"""change_base: the files a test compares at the change base, as a repository of their bytes.

The change base is the commit a change lands onto. CI names it in LEGION_BASE_SHA, which
.github/scripts/ci-leg.sh exports to every Bazel command of a test leg from the targets job's
base.txt; for a run outside GitHub Actions that has no base, it exports the no-base fact
CI_COMPARISON_KIND=none in its place. A repository rule sees the whole of Bazel's client
environment, so a developer names a base the same way, `LEGION_BASE_SHA=<commit> bazel test
<target>` (or --repo_env=LEGION_BASE_SHA=<commit>), and Bazel fetches the repository again
whenever either variable changes. A repository whose commit_variable names another variable reads
that commit the same way: MODULE.bazel's previous_release_lists reads LEGION_PREVIOUS_RELEASE_SHA,
the previous release, which ci-leg.sh exports beside LEGION_BASE_SHA.

A change_base repository holds:
  state      one line: `base`; `none`, the no-base fact; or `unset`, neither variable, as in a
             local run that names no base or a job that runs no test (the targets job's
             bazel-diff, the repository-cache fill);
  paths      the paths it reads, one a line: a file's, or a directory's, which ends in /;
  files/<p>  under `base`, the bytes the base holds at each path p that it holds as a file, and at
             each file below a directory's path, which bazel/change-base.sh reads from the
             checkout's objects, or from its origin where the checkout lacks the commit;
  files.tar  with archive = True, in place of files/: those files packed by
             bazel/change-base-archive.sh, sorted at their paths below files/, with mode 0644,
             time 0 and owner 0. A directory that holds a BUILD file is a package of its own
             that :base's glob cannot read, so a test that compares it uses the archive;
  names      with names: the filename patterns, one per line;
  named      under `base`, with names: the byte-sorted, NUL-terminated paths of files anywhere
             in the base whose own names match one of the patterns (change-base.sh --name).
The :base target holds state as its file and the other outputs as runfiles. None of the outputs
holds the commit id, so changing to a base with the same contents preserves the test key.

A CI_COMPARISON_KIND other than none, that fact beside a LEGION_BASE_SHA, and a base
change-base.sh cannot read (a LEGION_BASE_SHA that is no full commit id among them: a key on a ref
name would not follow the ref) each fail the fetch, naming why.
"""

_BUILD = """\
filegroup(
    name = "base",
    srcs = ["state"],
    data = {data} + glob(["files/**"], allow_empty = True),
    visibility = ["//visibility:public"],
)
"""

def _change_base_impl(rctx):
    for pattern in rctx.attr.names:
        if not pattern or "/" in pattern or "\n" in pattern:
            fail("change_base: names holds %r: a pattern of a file's own name holds no / and no newline" % pattern)
    variable = rctx.attr.commit_variable
    commit = rctx.getenv(variable, "")
    kind = rctx.getenv("CI_COMPARISON_KIND", None)
    if kind != None:
        if kind != "none":
            fail("change_base: CI_COMPARISON_KIND is %r: a run with no base passes none, and a run with a base passes no CI_COMPARISON_KIND" % kind)
        if commit:
            fail("change_base: CI_COMPARISON_KIND is none and %s is %s: a run has its base or none" % (variable, commit))
        state = "none"
    elif commit:
        state = "base"
        reader = rctx.path(rctx.attr._reader)
        rctx.watch(reader)
        result = rctx.execute(
            ["bash", reader] +
            [flag for pattern in rctx.attr.names for flag in ("--name", pattern)] +
            [rctx.path(rctx.attr._workspace).dirname, commit, rctx.path(".")] + rctx.attr.paths,
            timeout = 600,
        )
        if result.return_code != 0:
            fail("change_base: cannot read the commit %s=%s: %s" % (variable, commit, result.stderr.strip()))
        if rctx.attr.archive:
            archiver = rctx.path(rctx.attr._archiver)
            rctx.watch(archiver)
            result = rctx.execute(["bash", archiver, rctx.path(".")], timeout = 600)
            if result.return_code != 0:
                fail("change_base: cannot archive the files of the commit %s=%s: %s" % (variable, commit, result.stderr.strip()))
    else:
        state = "unset"
    rctx.file("state", state + "\n", executable = False)
    rctx.file("paths", "".join([path + "\n" for path in rctx.attr.paths]), executable = False)
    data = ["paths"]
    if state == "base" and rctx.attr.archive:
        data.append("files.tar")
    if rctx.attr.names:
        rctx.file("names", "".join([pattern + "\n" for pattern in rctx.attr.names]), executable = False)
        data.append("names")
    if state == "base" and rctx.attr.names:
        data.append("named")
    rctx.file("BUILD.bazel", _BUILD.format(data = repr(data)), executable = False)

change_base = repository_rule(
    implementation = _change_base_impl,
    attrs = {
        "commit_variable": attr.string(default = "LEGION_BASE_SHA", doc = "The variable of Bazel's client environment that names the commit the repository reads: the change base, LEGION_BASE_SHA, by default, or another commit CI exports beside it, such as LEGION_PREVIOUS_RELEASE_SHA."),
        "archive": attr.bool(doc = "Hold the files as files.tar (bazel/change-base-archive.sh) in place of files/, for paths whose directories hold BUILD files."),
        "names": attr.string_list(doc = "Patterns of a file's own name, as bash's [[ == ]] matches them, each with no / and no newline: the repository holds them in names and, under a base, named, the path of every file the base holds whose own name matches one. Empty: neither file."),
        "paths": attr.string_list(mandatory = True, allow_empty = False, doc = "The paths below the repository's root whose bytes at the base a test compares: a file's, or a directory's, which ends in / and takes each file below it."),
        "_reader": attr.label(default = "//bazel:change-base.sh", allow_single_file = True),
        "_workspace": attr.label(default = "//:MODULE.bazel", allow_single_file = True),
        "_archiver": attr.label(default = "//bazel:change-base-archive.sh", allow_single_file = True),
    },
    doc = "The bytes the change base, LEGION_BASE_SHA, or the commit commit_variable names, holds at paths, or the no-base fact, as the target :base.",
)
