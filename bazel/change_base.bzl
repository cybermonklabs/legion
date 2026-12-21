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
  paths      the selectors it reads, one a line: an exact file, a directory (ending in /), or
             files directly in one directory with a common path prefix (ending in *), optionally
             excluding files ending in prefix_exclude_suffix;
  files/<p>  under `base`, the bytes at each matching file path p, which bazel/change-base.sh
             reads from the checkout's objects, or from its origin where the checkout lacks it;
and, for a repository that names listed directories:
  listed     the directories it lists, one a line, each ending in /;
  listing    under `base`, for each file the base holds below a listed directory,
             `<mode> <blob id>\t<path>`, NUL-terminated and sorted by path, and none of its bytes
             (change-base.sh --list); empty in the other states. A blob id is the hash of a
             file's bytes, so a test learns which of its own files differ from the base's by
             their ids, for sets too large to read whole at each new base;
and one target, :base, whose file is state and whose runfiles hold paths, files/ and, where it
lists, listed and listing. None of them holds the base's commit id: a test's key holds the bytes
(or the ids of the bytes) it compares, so a new base that holds the same bytes leaves the key,
and the cached result, as they were.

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
            ["bash", reader] +
            (["--exclude-prefix-suffix", rctx.attr.prefix_exclude_suffix] if rctx.attr.prefix_exclude_suffix else []) +
            [arg for path in rctx.attr.listed for arg in ("--list", path)] +
            [rctx.path(rctx.attr._workspace).dirname, commit, rctx.path(".")] + rctx.attr.paths,
            timeout = 600,
        )
        if result.return_code != 0:
            fail("change_base: cannot read the change base LEGION_BASE_SHA=%s: %s" % (commit, result.stderr.strip()))
    else:
        state = "unset"
    rctx.file("state", state + "\n", executable = False)
    rctx.file("paths", "".join([path + "\n" for path in rctx.attr.paths]), executable = False)
    data = ["paths"]
    if rctx.attr.listed:
        rctx.file("listed", "".join([path + "\n" for path in rctx.attr.listed]), executable = False)
        if state != "base":
            rctx.file("listing", "", executable = False)
        data += ["listed", "listing"]
    rctx.file("BUILD.bazel", _BUILD.format(data = repr(data)), executable = False)

change_base = repository_rule(
    implementation = _change_base_impl,
    attrs = {
        "listed": attr.string_list(default = [], doc = "Directories below the repository's root, each ending in /, whose files at the base it lists by mode, blob id and path, without their bytes, in listing."),
        "paths": attr.string_list(mandatory = True, allow_empty = False, doc = "Paths relative to the repository root: an exact file, a directory ending in /, or a file prefix within one directory ending in * (e.g. api/contract_*)."),
        "prefix_exclude_suffix": attr.string(doc = "Literal filename suffix to omit when selecting by a file prefix."),
        "_reader": attr.label(default = "//bazel:change-base.sh", allow_single_file = True),
        "_workspace": attr.label(default = "//:MODULE.bazel", allow_single_file = True),
    },
    doc = "The bytes the change base, LEGION_BASE_SHA, holds at paths, or the no-base fact, as the target :base.",
)
