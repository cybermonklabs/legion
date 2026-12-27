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

A change_base repository holds:
  state      one line: `base`; `none`, the no-base fact; or `unset`, neither variable, as in a
             local run that names no base or a job that runs no test (the targets job's
             bazel-diff, the repository-cache fill);
  paths      the paths it reads, one a line: a file's, a directory's ending in /, or . for the root;
  files/<p>  under `base`, the bytes the base holds at each path p that it holds as a file, and at
             each file below a directory's path, as read by bazel/change-base.sh.
  files.tar  with archive = True, in place of files/: those files packed by
             bazel/change-base-archive.sh, sorted at their paths below files/, with mode 0644
             by default, time 0 and owner 0. A directory that holds a BUILD file is a package of its own
             that :base's glob cannot read, so a test that compares it uses the archive;
  names      with names: the filename patterns, one per line;
  named      under `base`, with names: the byte-sorted, NUL-terminated paths of files anywhere
             in the base whose own names match one of the patterns (change-base.sh --name).
  blobs      with blobs = True, byte-sorted `<oid>\\t<path>\\n` for matching files, without their bytes;
  suffixes   when nonempty, keep only files whose own names end with one of these suffixes before
             checking their regular-file mode;
  revision   with include_revision = True, the base commit, so an artifact that a test builds from
             these bytes is bound to the revision it stands for; without it the outputs depend only
             on the selected contents, so an unchanged selection keeps the test key.
preserve_symlinks requires archive = True and retains tracked symbolic links and 0644/0755
source modes instead of normalizing regular files to 0644. Its snapshot manifest records the
opt-in; snapshots without it retain their existing format. Link targets must resolve within the
selected tree, and a path of paths that the base lacks fails the staging; without the opt-in
such a path is skipped.
exclude_paths drops a file, or with a final / a directory's whole subtree, before any of this.
An entry that the base lacks drops nothing, and one of the other kind fails the staging.
Without preserve_symlinks, selected non-regular files still fail the run.
The :base target holds state as its file and the other outputs as runfiles.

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

def _extract_snapshot(rctx, commit):
    if len(commit) not in (40, 64) or commit.strip("0123456789abcdef"):
        fail("change_base: LEGION_BASE_SHA=%r is not a full commit id" % commit)
    name = rctx.original_name
    directory = rctx.getenv("LEGION_BASE_SNAPSHOTS", "")
    if not directory.startswith("/"):
        fail("change_base: @%s requires LEGION_BASE_SNAPSHOTS with an absolute directory; run python3 bazel/stage-change-base.py %s <directory>" % (name, commit))
    archive = rctx.path(directory).get_child(name + ".tar")
    rctx.watch(archive)
    if not archive.exists:
        fail("change_base: missing snapshot %s for LEGION_BASE_SHA=%s" % (archive, commit))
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
    if rctx.attr.blobs:
        expected["blobs"] = True
    if rctx.attr.suffixes:
        expected["suffixes"] = rctx.attr.suffixes
    if rctx.attr.include_revision:
        expected["include_revision"] = True
    if rctx.attr.exclude_paths:
        expected["exclude_paths"] = rctx.attr.exclude_paths
    if rctx.attr.preserve_symlinks:
        expected["preserve_symlinks"] = True
    actual = json.decode(rctx.read(manifest, watch = "no"))
    if actual != expected:
        fail("change_base: wrong snapshot in %s: expected %s, got %s" % (archive, expected, actual))
    rctx.delete(manifest)

def _change_base_impl(rctx):
    if rctx.attr.blobs and rctx.attr.archive:
        fail("change_base: blobs and archive cannot both be True")
    if rctx.attr.preserve_symlinks and not rctx.attr.archive:
        fail("change_base: preserve_symlinks requires archive = True")
    for suffix in rctx.attr.suffixes:
        if not suffix or "/" in suffix or "\n" in suffix:
            fail("change_base: suffixes holds %r: each suffix must be nonempty and hold no / or newline" % suffix)
    for pattern in rctx.attr.names:
        if not pattern or "/" in pattern or "\n" in pattern:
            fail("change_base: names holds %r: a pattern of a file's own name holds no / and no newline" % pattern)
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
        _extract_snapshot(rctx, commit)
    else:
        state = "unset"
    rctx.file("state", state + "\n", executable = False)
    rctx.file("paths", "".join([path + "\n" for path in rctx.attr.paths]), executable = False)
    data = ["paths"]
    if rctx.attr.include_revision:
        rctx.file("revision", (commit if state == "base" else "") + "\n", executable = False)
        data.append("revision")
    if state == "base" and rctx.attr.archive:
        data.append("files.tar")
    if state == "base" and rctx.attr.blobs:
        data.append("blobs")
    if rctx.attr.suffixes:
        rctx.file("suffixes", "".join([suffix + "\n" for suffix in rctx.attr.suffixes]), executable = False)
        data.append("suffixes")
    if rctx.attr.names:
        rctx.file("names", "".join([pattern + "\n" for pattern in rctx.attr.names]), executable = False)
        data.append("names")
    if state == "base" and rctx.attr.names:
        data.append("named")
    rctx.file("BUILD.bazel", _BUILD.format(data = repr(data)), executable = False)

change_base = repository_rule(
    implementation = _change_base_impl,
    attrs = {
        "archive": attr.bool(doc = "Hold the files as files.tar (bazel/change-base-archive.sh) in place of files/, for paths whose directories hold BUILD files."),
        "blobs": attr.bool(doc = "Hold a sorted Git blob-OID and path listing in blobs, without fetching or materializing blob contents. Cannot combine with archive."),
        "exclude_paths": attr.string_list(doc = "Relative file paths or directory prefixes ending in / to omit from paths."),
        "include_revision": attr.bool(doc = "Include the exact base revision as a runfile for revision-bound artifacts; otherwise outputs depend only on selected file contents."),
        "names": attr.string_list(doc = "Patterns of a file's own name, as bash's [[ == ]] matches them, each with no / and no newline: the repository holds them in names and, under a base, named, the path of every file the base holds whose own name matches one. Empty: neither file."),
        "paths": attr.string_list(mandatory = True, allow_empty = False, doc = "The paths below the repository's root whose bytes at the base a test compares: a file's, a directory's ending in /, or . for the complete root tree."),
        "preserve_symlinks": attr.bool(doc = "Retain tracked symbolic links and regular-file source modes. Requires archive; default selections still refuse non-regular files."),
        "suffixes": attr.string_list(doc = "When nonempty, keep only file names ending with one of these suffixes, before checking their regular-file mode."),
    },
    doc = "The bytes the change base, LEGION_BASE_SHA, holds at paths, or the no-base fact, as the target :base.",
)
