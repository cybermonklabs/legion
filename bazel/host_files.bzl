"""The sha256 of named host files a test reads, as a repository a test holds.

host_files: host-runtime.json, which names the sha256 of each path of `files` the host has (links
followed), and null for each it lacks; the sha256 of every file under each root of `trees` (links
followed), or null for a root the host lacks, so the listing of every directory there is keyed too;
and, for each directory above Bazel's output base up to /, what each name of `ancestor_names` is
there: the sha256 of a file, "directory", or null where the host has none. Each path is watched,
each tree root watched whole, and each one the host has with the file it names, so a host whose
copy differs, or that gains or loses one, fetches the repository again and gives every test that
holds host-runtime.json another key. A host that is not Linux names itself and no digest: no CI job
runs a test that holds such a file there.
"""

def _digests(rctx, paths):
    """{path: sha256 of the file it names} of each path, links followed."""
    if not paths:
        return {}
    result = rctx.execute(["sha256sum", "--"] + paths)
    if result.return_code != 0:
        fail("host_files: cannot hash the host's files: %s" % result.stderr)
    digests = {}
    for line in result.stdout.splitlines():
        digest, _, path = line.partition("  ")
        digests[path] = digest
    return digests

def _watched(rctx, paths):
    """{path: None} of each path the host lacks, and the paths it has; each watched, and each
    present one's file too."""
    absent = {}
    present = []
    for name in paths:
        path = rctx.path(name)
        rctx.watch(path)
        if path.exists:
            rctx.watch(path.realpath)
            present.append(name)
        else:
            absent[name] = None
    return absent, present

def _ancestors(rctx):
    """[{dir, names}] for each directory above the output base, nearest first: what each name of
    ancestor_names is there. The output base and what is under it are left out: a target declares
    what it reads there, and a sandbox's number or a java.log's name would make every fetch's bytes
    differ."""
    # The repository's own directory is <output base>/external/<canonical name>.
    directory = rctx.path(".").dirname.dirname.dirname
    ancestors = []
    for _ in range(64):
        if directory == None:
            break
        names, present = _watched(rctx, ["%s/%s" % (str(directory).rstrip("/"), name) for name in rctx.attr.ancestor_names])
        files = [path for path in present if not rctx.path(path).is_dir]
        names.update(_digests(rctx, files))
        names.update({path: "directory" for path in present if rctx.path(path).is_dir})
        ancestors.append({
            "dir": str(directory),
            "names": {path.rpartition("/")[2]: names[path] for path in sorted(names)},
        })
        directory = directory.dirname
    return ancestors

def _trees(rctx):
    """{root: {path: sha256}} of each root of trees: every file under it, links followed, or None
    where the host lacks the root. Each root is watched before its existence is read, so a root
    created later fetches the repository again; a present root is watched whole, and what each
    link under it names too, a directory whole, since a link's target can lie outside the tree.
    A link that names nothing is watched for its target to appear, and find's complaint about it
    fails nothing: no program reads such a link as a file."""
    trees = {}
    for root in rctx.attr.trees:
        path = rctx.path(root)
        rctx.watch(path)
        if not path.exists:
            trees[root] = None
            continue
        rctx.watch_tree(path)
        targets = rctx.execute(["find", root, "-type", "l", "-exec", "readlink", "-m", "{}", "+"])
        for target in targets.stdout.splitlines():
            target = rctx.path(target)
            if target.exists and target.is_dir:
                rctx.watch_tree(target)
            else:
                rctx.watch(target)
        found = rctx.execute(["find", "-L", root, "-type", "f"])
        files = sorted([line for line in found.stdout.splitlines() if line])
        if not files:
            fail("host_files: find listed no file under %s (exit %d): %s" % (root, found.return_code, found.stderr))
        trees[root] = _digests(rctx, files)
    return trees

def _host_files_impl(rctx):
    if rctx.os.name != "linux":
        runtime = {"host": "%s/%s" % (rctx.os.name, rctx.os.arch), "schema": 2}
    else:
        files, present = _watched(rctx, rctx.attr.files)
        files.update(_digests(rctx, present))
        runtime = {"ancestors": _ancestors(rctx), "files": files, "schema": 2, "trees": _trees(rctx)}
    rctx.file("host-runtime.json", json.encode(runtime) + "\n", executable = False)
    rctx.file("BUILD.bazel", 'exports_files(["host-runtime.json"], visibility = ["//visibility:public"])\n')

host_files = repository_rule(
    implementation = _host_files_impl,
    attrs = {
        "ancestor_names": attr.string_list(
            doc = "The names a test's programs look up in each directory above the output base.",
        ),
        "files": attr.string_list(
            mandatory = True,
            doc = "The absolute paths of the host files whose bytes host-runtime.json holds.",
        ),
        "trees": attr.string_list(
            doc = "The absolute paths of host directories whose every file host-runtime.json holds.",
        ),
    },
    doc = "The digests of named host files and trees, and of the names looked up above the output base, as host-runtime.json.",
)
