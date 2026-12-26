"""change_base: the files a test compares at the change base, as a repository of their bytes.

For a run with a base, LEGION_BASE_SHA names the commit and LEGION_BASE_SNAPSHOTS
names an absolute directory of snapshots prepared by bazel/stage-change-base.py.
The CI job stages the snapshots once before it runs Bazel.
For a local run from the repository root:

    base=$(git merge-base HEAD origin/main)
    snapshots=$(mktemp -d)
    python3 bazel/stage-change-base.py "$base" "$snapshots/base"
    LEGION_BASE_SHA="$base" LEGION_BASE_SNAPSHOTS="$snapshots/base" bazel test <target>

Bazel reads the staged archive, not Git's object store or the network.

A repository whose commit_variable names another variable reads the commit that variable names
the same way, from its own archive in the same directory: MODULE.bazel's previous_release_lists
reads LEGION_PREVIOUS_RELEASE_SHA, the previous release, which the CI job passes to Bazel beside
LEGION_BASE_SHA, and stage-change-base.py stages it with --commit
LEGION_PREVIOUS_RELEASE_SHA=<commit>.

A declaration with fallback_commit_variable uses that variable when commit_variable is unset or
empty. Migration repositories read LEGION_MIGRATION_BASE_SHA when supplied, otherwise LEGION_BASE_SHA.
main-cache keeps general comparisons at the last passed run and migrations at the push's before
commit. The archive manifest records the selected commit, with the same format for either input.

Pull-request CI reads declarations as literal data and stages their archives with the target
branch's helper, never the proposed helper's code.
Declarations with different commit variables are validated together, staged in groups at those
commits, and published only after every group finishes.

A change_base repository holds:
  state      one line: `base`; `none`, the no-base fact; or `unset`, neither variable, as in a
             local run that names no base or a job that runs no test (the targets job's
             bazel-diff, the repository-cache fill);
  paths      the paths it reads, one a line: a file's, or a directory's, which ends in /;
  files/<p>  under `base`, the bytes the base holds at each path p that it holds as a file, and at
             each file below a directory's path, as read by bazel/change-base.sh.
  files.tar  with archive = True, in place of files/: those files packed by
             bazel/change-base-archive.sh, sorted at their paths below files/, with mode 0644,
             time 0 and owner 0. A directory that holds a BUILD file is a package of its own
             that :base's glob cannot read, so a test that compares it uses the archive;
  names      with names: the filename patterns, one per line;
  named      under `base`, with names: the byte-sorted, NUL-terminated paths of files anywhere
             in the base whose own names match one of the patterns (change-base.sh --name).
The :base target holds state as its file and the other outputs as runfiles. None of the outputs
holds the commit id, so changing to a base with the same contents preserves the test key.

A base without its snapshot, a snapshot from a different commit or selection,
and any CI_COMPARISON_KIND other than none (or none together with a base) fail
repository resolution.
"""

_BUILD = """\
filegroup(
    name = "base",
    srcs = ["state"],
    data = {data} + glob(["files/**"], allow_empty = True),
    visibility = ["//visibility:public"],
)
"""

def _extract_snapshot(rctx, variable, commit):
    if len(commit) not in (40, 64) or commit.strip("0123456789abcdef"):
        fail("change_base: %s=%r is not a full commit id" % (variable, commit))
    name = rctx.original_name
    directory = rctx.getenv("LEGION_BASE_SNAPSHOTS", "")
    if not directory.startswith("/"):
        fail("change_base: @%s requires LEGION_BASE_SNAPSHOTS with an absolute directory; run python3 bazel/stage-change-base.py %s <directory>" % (name, commit if variable == "LEGION_BASE_SHA" else "<base> --commit %s=%s" % (variable, commit)))
    archive = rctx.path(directory).get_child(name + ".tar")
    rctx.watch(archive)
    if not archive.exists:
        fail("change_base: missing snapshot %s for %s=%s" % (archive, variable, commit))
    rctx.extract(archive, watch_archive = "no")

    manifest = rctx.path("snapshot.json")
    if not manifest.exists:
        fail("change_base: %s has no snapshot.json" % archive)
    expected = {
        "archive": rctx.attr.archive,
        "commit": commit,
        "name": name,
        "names": rctx.attr.names,
        "paths": rctx.attr.paths,
    }
    actual = json.decode(rctx.read(manifest, watch = "no"))
    if actual != expected:
        fail("change_base: wrong snapshot in %s: expected %s, got %s" % (archive, expected, actual))
    rctx.delete(manifest)

def _change_base_impl(rctx):
    for pattern in rctx.attr.names:
        if not pattern or "/" in pattern or "\n" in pattern:
            fail("change_base: names holds %r: a pattern of a file's own name holds no / and no newline" % pattern)
    variable = rctx.attr.commit_variable
    commit = rctx.getenv(variable, "")
    if not commit and rctx.attr.fallback_commit_variable:
        variable = rctx.attr.fallback_commit_variable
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
        _extract_snapshot(rctx, variable, commit)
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
        "fallback_commit_variable": attr.string(doc = "The variable naming the commit when commit_variable is unset or empty; empty means no fallback."),
        "archive": attr.bool(doc = "Hold the files as files.tar (bazel/change-base-archive.sh) in place of files/, for paths whose directories hold BUILD files."),
        "names": attr.string_list(doc = "Patterns of a file's own name, as bash's [[ == ]] matches them, each with no / and no newline: the repository holds them in names and, under a base, named, the path of every file the base holds whose own name matches one. Empty: neither file."),
        "paths": attr.string_list(mandatory = True, allow_empty = False, doc = "The paths below the repository's root whose bytes at the base a test compares: a file's, or a directory's, which ends in / and takes each file below it."),
    },
    doc = "The bytes the change base, LEGION_BASE_SHA, or the commit commit_variable names, holds at paths, or the no-base fact, as the target :base.",
)
