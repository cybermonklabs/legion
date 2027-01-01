"""The build-tag sets the derived vets of each tree of VET_ROOTS run under, read off the tree's own files.

A vet's tag sets are a transition's input, so Bazel needs them while it loads the package, before
any action runs. This repository rule reads them there: it walks the trees as the go command
does, takes each package's declared tags (`# gazelle:build_tags`, which Gazelle needs anyway) and
gives bazel/go/vet_tag_matrix.py the Go files, which reads their build constraints as text and
prints the sets that between them satisfy every file. `<name>_tag_sets` then checks those sets
against what `go list` compiles (bazel/go/go_build_tags.py --covers), so a set that this text read
gets wrong fails a test instead of leaving a file unvetted.

It watches each Go file it reads, so a build constraint that changes changes the matrix. Only
bazel/go/vet_tag_sets.bzl loads the result, and only the roots of the trees load that, so a Go
edit reanalyses those packages alone.
"""

load(":vet_roots.bzl", "VET_ROOTS")

# The platforms a derived vet checks: the Linux host (`derived_host`), on either architecture CI
# runs, and the one the darwin_arm64 variants take.
# A set must build each file the platform builds, so the matrix covers all three.
_PLATFORMS = [["linux", "amd64"], ["linux", "arm64"], ["darwin", "arm64"]]

_BUILD_TAGS = "gazelle:build_tags"
_SKIP = ["node_modules", "testdata"]

def _not_vet_tags(ctx):
    """The names of go_build_tags.py's NOT_TAGS, read from that script so the two agree: a build
    constraint may use them, and no vet set takes them, because the toolchain sets them or their
    files compile against no tree a vet builds."""
    text = ctx.read(Label("//bazel/go:go_build_tags.py"))
    _, found, rest = text.partition("NOT_TAGS = frozenset({")
    if not found:
        fail("bazel/go/go_build_tags.py has no NOT_TAGS frozenset")
    names, end, _ = rest.partition("})")
    if not end:
        fail("bazel/go/go_build_tags.py has an unfinished NOT_TAGS frozenset")
    out = {}
    for name in names.split(","):
        name = name.partition("#")[0].strip()
        if not name:
            continue
        if len(name) < 2 or name[0] not in ["\"", "'"] or name[-1] != name[0]:
            fail("bazel/go/go_build_tags.py: NOT_TAGS holds %s, which is no quoted name" % name)
        out[name[1:-1]] = True
    return out

def _is_not_vet_tag(tag, not_vet_tags):
    return (tag in not_vet_tags or tag.startswith("goexperiment.") or
            (tag.startswith("go1.") and tag[4:].isdigit()))

def _directive_tags(ctx, build_file, not_vet_tags):
    """The tags a package declares, as Gazelle reads the directive: with or without the space
    after the `#`, and one line may name several, comma separated."""
    out = []
    for line in ctx.read(build_file).splitlines():
        line = line.strip()
        if not line.startswith("#"):
            continue
        rest = line[1:].strip()
        if not rest.startswith(_BUILD_TAGS):
            continue
        for tag in rest[len(_BUILD_TAGS):].strip().split(","):
            tag = tag.strip()
            if tag and not _is_not_vet_tag(tag, not_vet_tags):
                out.append(tag)
    return out

def _prefetch_go_files(ctx, path, names):
    """Prime Bazel's per-file watches in parallel on large, fixed CI checkouts."""
    if len([name for name in names if name.endswith(".go")]) < 32:
        return
    special = ["!", "-type", "f", "!", "-type", "d"]
    ignored = ["-name", "node_modules", "-o", "-name", ".git"]
    unsafe = ctx.execute(["find", str(path), "("] + special + ["-o"] + ignored + [")", "-print", "-quit"], quiet = True)
    if unsafe.return_code == 0 and not unsafe.stdout:
        ctx.watch_tree(path)

def _walk(ctx, not_vet_tags):
    """(tags, files) of each tree of VET_ROOTS, keyed by its directory.

    The walk passes over what the go command passes over, so the files are those its `./...`
    pattern reads: testdata, node_modules, a name starting with `.` or `_`, and a directory of
    a module of its own. A directory belongs to the innermost tree that holds it.
    """
    tags = {root: [] for root in VET_ROOTS}
    files = {root: [] for root in VET_ROOTS}
    workflow = (ctx.getenv("GITHUB_WORKFLOW_REF") or "").partition("@")[0]
    prefetch = ctx.getenv("RUNNER_ENVIRONMENT") == "github-hosted" and workflow in [
        "cybermonklabs/legion/.github/workflows/ci.yaml",
        "cybermonklabs/legion/.github/workflows/main-cache.yaml",
    ]
    level = [(ctx.workspace_root.realpath, "", "")]
    level_breaks = ctx.path(Label("@bazel_tools//tools:BUILD")).dirname
    for depth in range(128):
        if not level:
            break
        if depth:
            ctx.watch(level_breaks.get_child("legion-vet-tags-level-%d" % depth))  # keep: bazelbuild/bazel#30883, as in workspace_packages_repository.bzl. Remove once .bazelversion is 9.3.0 or later and both copies without watches in bazel/go/deletion-check.sh survive.
        below = []
        for path, relative, root in level:
            entries = path.readdir(watch = "yes")
            names = {entry.basename: True for entry in entries}
            if relative and "go.mod" in names:
                continue
            if relative in VET_ROOTS:
                root = relative
            if root:
                build_file = "BUILD.bazel" if "BUILD.bazel" in names else ("BUILD" if "BUILD" in names else None)
                if build_file:
                    tags[root] = tags[root] + _directive_tags(ctx, path.get_child(build_file), not_vet_tags)
                if prefetch:
                    _prefetch_go_files(ctx, path, names)
            for entry in entries:
                name = entry.basename
                if entry.is_dir:
                    if (name.startswith((".", "_")) or name in _SKIP or entry != entry.realpath):
                        continue
                    ctx.watch(entry)  # keep: a directory's type, which its parent's listing does not record (bazelbuild/bazel#30883). Remove once .bazelversion is 9.3.0 or later and both copies without watches in bazel/go/deletion-check.sh survive.
                    below.append((entry, relative + "/" + name if relative else name, root))
                elif root and name.endswith(".go") and not name.startswith((".", "_")):
                    ctx.watch(entry)
                    files[root] = files[root] + [str(entry)]
        level = below
    if level:
        fail("could not walk the main repository's Go files")
    return tags, files

def _go_release(ctx):
    """The Go minor release the root go.mod names, so the matrix reads a `go1.<n>` constraint as the
    toolchain does: true for this release and older, false for a newer one."""
    for line in ctx.read(Label("//:go.mod")).splitlines():
        words = [word for word in line.split(" ") if word]
        if len(words) == 2 and words[0] == "go" and words[1].startswith("1."):
            parts = words[1].split(".")
            if len(parts) >= 2 and parts[1].isdigit():
                return int(parts[1])
    fail("//:go.mod names no `go 1.<n>` release for the build-tag matrix")

def _vet_tags_repository_impl(ctx):
    release = _go_release(ctx)
    tags, files = _walk(ctx, _not_vet_tags(ctx))
    request = {
        root: {
            "tags": sorted({tag: True for tag in root_tags}),
            "files": files[root],
            "platforms": _PLATFORMS,
            "release": release,
        }
        for root, root_tags in tags.items()
        if files[root]
    }
    ctx.file("request.json", json.encode(request))
    scanner = ctx.path(Label("//bazel/go:vet_tag_matrix.py"))
    result = ctx.execute(["python3", str(scanner), "request.json"], quiet = True)
    if result.return_code != 0:
        fail("bazel/go/vet_tag_matrix.py exited %d: %s" % (result.return_code, result.stderr))
    ctx.file("BUILD.bazel", "")
    ctx.file("vet_tags.bzl", "VET_TAG_SETS = " + repr(json.decode(result.stdout)) + "\n")

vet_tags_repository = repository_rule(implementation = _vet_tags_repository_impl)
