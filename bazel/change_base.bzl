"""change_base: the files a test compares at the change base, as a repository of their bytes.

For a run with a base, LEGION_BASE_SHA names the commit and LEGION_BASE_SNAPSHOTS
names an absolute directory of snapshots prepared by bazel/stage-change-base.py.
The CI job stages the snapshots once before it runs Bazel.
For a local run from the repository root:

    base=$(git merge-base HEAD origin/main)
    snapshots=$(mktemp -d)
    python3 bazel/stage-change-base.py "$base" "$snapshots/base"
    bazel test --repo_env=LEGION_BASE_SHA="$base" --repo_env=LEGION_BASE_SNAPSHOTS="$snapshots/base" --repo_env=REGISTRY_HEAD_SHA="$(git rev-parse HEAD)" <target>

Bazel reads the staged archive, not Git's object store or the network.
A snapshot with origins.json requires REGISTRY_HEAD_SHA to match its recorded head.
Select that head from the checkout, not the snapshot.
A snapshot without origins.json needs no selected head.
The recorded head is validated but is not a test input.
A move_origins snapshot records REGISTRY_MODE, default head, and actual presence of each declared
list path, and refuses another selected mode or missing/unexpected list files.
The registry-mode, lists-present and selection-validated runfiles carry that checked selection
into the sandbox without embedding commit IDs.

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
  registry-mode under `base`, with move_origins: the validated REGISTRY_MODE.
  lists-present under `base`, with move_origins: present list paths in declaration order, one per
             line; empty only when all declared list paths are absent at the base.
  selection-validated under `base`, with move_origins: `validated`, written after snapshot
             identity, selection and extracted list presence pass validation.
  origins.json with move_origins, pure-kind origins and merged-range retirement evidence,
             produced during staging from the selected comparison history and registry inputs.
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
    if rctx.attr.move_origins:
        expected["move_origins"] = True
    if rctx.attr.scan_root:
        expected["scan_root"] = rctx.attr.scan_root
    actual = json.decode(rctx.read(manifest, watch = "no"))
    if rctx.attr.move_origins:
        mode = rctx.getenv("REGISTRY_MODE", "head")
        if mode not in ("head", "merged-range"):
            fail("change_base: REGISTRY_MODE is %r; expected head or merged-range" % mode)
        recorded_mode = actual.pop("mode", "")
        if recorded_mode != mode:
            fail("change_base: snapshot registry mode %r does not match selected REGISTRY_MODE %r. Stage again with the selected mode." % (recorded_mode, mode))
        head = actual.pop("head", "")
        selected_head = rctx.getenv("REGISTRY_HEAD_SHA", "")
        if rctx.path("origins.json").exists and not selected_head:
            fail("change_base: a snapshot with origins.json requires REGISTRY_HEAD_SHA. Pass --repo_env=REGISTRY_HEAD_SHA=$(git rev-parse HEAD).")
        if len(head) not in (40, 64) or head.strip("0123456789abcdef") or (selected_head and selected_head != head):
            fail("change_base: snapshot head %r does not match REGISTRY_HEAD_SHA %r. Restage at HEAD and pass --repo_env=REGISTRY_HEAD_SHA=$(git rev-parse HEAD)." % (head, selected_head))
        lists = actual.pop("lists", None)
        if type(lists) != "dict" or len(lists) != len(rctx.attr.paths):
            fail("change_base: snapshot in %s has invalid base list presence %r" % (archive, lists))
        present = []
        for path in rctx.attr.paths:
            if path not in lists or type(lists[path]) != "bool":
                fail("change_base: snapshot in %s has invalid base list presence for %r: %r" % (archive, path, lists))
            member = rctx.path("files/" + path)
            exists = member.exists and not member.is_dir
            if exists != lists[path]:
                fail("change_base: snapshot in %s recorded %s present=%s, but extracted file present=%s" % (archive, path, lists[path], exists))
            if lists[path]:
                present.append(path)
        if present and len(present) != len(rctx.attr.paths):
            fail("change_base: snapshot in %s has partial base lists %r" % (archive, lists))
        if not present and rctx.path("origins.json").exists:
            fail("change_base: snapshot in %s has origins.json without base lists" % archive)
    if actual != expected:
        fail("change_base: wrong snapshot in %s: expected %s, got %s" % (archive, expected, actual))
    if rctx.attr.move_origins:
        rctx.file("registry-mode", mode + "\n", executable = False)
        rctx.file("lists-present", "".join([path + "\n" for path in present]), executable = False)
        rctx.file("selection-validated", "validated\n", executable = False)
    rctx.delete(manifest)

def _change_base_impl(rctx):
    scan_root = rctx.attr.scan_root
    if scan_root and (scan_root.startswith("/") or "\\" in scan_root or "\r" in scan_root or "\n" in scan_root or (scan_root != "." and any([part in ("", ".", "..") for part in scan_root.split("/")]))):
        fail("change_base: invalid scan_root %r: expected a clean repository-relative directory" % scan_root)
    if rctx.attr.move_origins:
        rctx.watch_tree(rctx.path(Label("//tools/moves/registry:BUILD.bazel")).dirname)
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
    if state == "base" and rctx.attr.archive:
        data.append("files.tar")
    if rctx.attr.names:
        rctx.file("names", "".join([pattern + "\n" for pattern in rctx.attr.names]), executable = False)
        data.append("names")
    if state == "base" and rctx.attr.names:
        data.append("named")
    if state == "base" and rctx.attr.move_origins:
        data.append("registry-mode")
        data.append("lists-present")
        data.append("selection-validated")
    if state == "base" and rctx.attr.move_origins and rctx.path("origins.json").exists:
        data.append("origins.json")
    rctx.file("BUILD.bazel", _BUILD.format(data = repr(data)), executable = False)

change_base = repository_rule(
    implementation = _change_base_impl,
    attrs = {
        "archive": attr.bool(doc = "Hold the files as files.tar (bazel/change-base-archive.sh) in place of files/, for paths whose directories hold BUILD files."),
        "move_origins": attr.bool(doc = "Stage ordered pure-kind origins and merged-range continuity from the tools/moves producer when the base holds all selected lists; head mode needs a newly added map."),
        "names": attr.string_list(doc = "Patterns of a file's own name, as bash's [[ == ]] matches them, each with no / and no newline: the repository holds them in names and, under a base, named, the path of every file the base holds whose own name matches one. Empty: neither file."),
        "paths": attr.string_list(mandatory = True, allow_empty = False, doc = "The paths below the repository's root whose bytes at the base a test compares: a file's, or a directory's, which ends in / and takes each file below it."),
        "scan_root": attr.string(doc = "The repository-relative crossing scan root; underscore directories count inside it and retain the existing exclusions outside it. Empty preserves existing importer exclusions everywhere."),
    },
    doc = "The bytes the change base, LEGION_BASE_SHA, holds at paths, or the no-base fact, as the target :base.",
)
