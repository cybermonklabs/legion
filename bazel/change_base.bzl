"""change_base: the files a test compares at the change base, as a repository of their bytes.

The change base is the commit a change lands onto. CI names it in LEGION_BASE_SHA, which
.github/scripts/ci-leg.sh exports to every Bazel command of a test leg from the targets job's
base.txt; for a run outside GitHub Actions that has no base, it exports the no-base fact
CI_COMPARISON_KIND=none in its place. A repository rule sees the whole of Bazel's client
environment, so a developer names a base the same way, `LEGION_BASE_SHA=<commit> bazel test
<target>` (or --repo_env=LEGION_BASE_SHA=<commit>), and Bazel fetches the repository again
whenever either variable changes.

A change_base repository holds:
  state      one line: `base`; `none`, the no-base fact; or `unset`, neither variable, as in a
             local run that names no base or a job that runs no test (the targets job's
             bazel-diff, the repository-cache fill);
  paths      the paths it reads, one a line: a file's, or a directory's, which ends in /;
  files/<p>  under `base`, the bytes the base holds at each path p that it holds as a file, and at
             each file below a directory's path, which bazel/change-base.sh reads from the
             checkout's objects, or from its origin where the checkout lacks the commit;
  files.tar  with archive = True, in place of files/: those files as one tar, which
             bazel/change-base-archive.sh writes, its entries the files alone, at their paths
             below files/, sorted, of mode 0644, time 0 and owner 0, so its bytes are those of the
             files and their paths alone. A directory of the base that holds a BUILD file is a
             package of its own below files/, whose files :base's glob does not take, so a test
             that compares such directories (a tree of Go packages) takes the archive;
and one target, :base, whose file is state and whose runfiles hold paths and files/ (or
files.tar). None of them holds the base's commit id: a test's key holds the bytes it compares, so a
new base that holds the same bytes leaves the key, and the cached result, as they were.

A CI_COMPARISON_KIND other than none, that fact beside a LEGION_BASE_SHA, and a base
change-base.sh cannot read (a LEGION_BASE_SHA that is no full commit id among them: a key on a ref
name would not follow the ref) each fail the fetch, naming why.
"""

_BUILD = """\
filegroup(
    name = "base",
    srcs = ["state"],
    data = ["paths"] + glob(["files/**"], allow_empty = True) +
           glob(["files.tar"], allow_empty = True),
    visibility = ["//visibility:public"],
)
"""

def _change_base_impl(rctx):
    commit = rctx.getenv("LEGION_BASE_SHA", "")
    kind = rctx.getenv("CI_COMPARISON_KIND", None)
    if kind != None:
        if kind != "none":
            fail("change_base: CI_COMPARISON_KIND is %r: a run with no base passes none, and a run with a base passes no CI_COMPARISON_KIND" % kind)
        if commit:
            fail("change_base: CI_COMPARISON_KIND is none and LEGION_BASE_SHA is %s: a run has its base or none" % commit)
        state = "none"
    elif commit:
        state = "base"
        reader = rctx.path(rctx.attr._reader)
        rctx.watch(reader)
        result = rctx.execute(
            ["bash", reader, rctx.path(rctx.attr._workspace).dirname, commit, rctx.path(".")] + rctx.attr.paths,
            timeout = 600,
        )
        if result.return_code != 0:
            fail("change_base: cannot read the change base LEGION_BASE_SHA=%s: %s" % (commit, result.stderr.strip()))
        if rctx.attr.archive:
            archiver = rctx.path(rctx.attr._archiver)
            rctx.watch(archiver)
            result = rctx.execute(["bash", archiver, rctx.path(".")], timeout = 600)
            if result.return_code != 0:
                fail("change_base: cannot archive the files of the change base LEGION_BASE_SHA=%s: %s" % (commit, result.stderr.strip()))
    else:
        state = "unset"
    rctx.file("state", state + "\n", executable = False)
    rctx.file("paths", "".join([path + "\n" for path in rctx.attr.paths]), executable = False)
    rctx.file("BUILD.bazel", _BUILD, executable = False)

change_base = repository_rule(
    implementation = _change_base_impl,
    attrs = {
        "archive": attr.bool(doc = "Hold the files as files.tar (bazel/change-base-archive.sh) in place of files/, for paths whose directories hold BUILD files."),
        "paths": attr.string_list(mandatory = True, allow_empty = False, doc = "The paths below the repository's root whose bytes at the base a test compares: a file's, or a directory's, which ends in / and takes each file below it."),
        "_reader": attr.label(default = "//bazel:change-base.sh", allow_single_file = True),
        "_workspace": attr.label(default = "//:MODULE.bazel", allow_single_file = True),
        "_archiver": attr.label(default = "//bazel:change-base-archive.sh", allow_single_file = True),
    },
    doc = "The bytes the change base, LEGION_BASE_SHA, holds at paths, or the no-base fact, as the target :base.",
)
