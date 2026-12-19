"""git_facts: what a check reads from git, as a repository of bytes made before any action runs.

A check that compares a change with its base, or that asks git which files the checkout tracks,
read the checkout's .git, so it ran outside Bazel's sandbox and Bazel reused none of its results.
This repository rule reads those facts from the checkout before the build, and a check holds the
ones it reads as declared inputs (bazel/tools/defs.bzl's git_facts_test makes them a git
repository again in the check's own copy of its files): its key holds the facts' bytes, so it runs
again where they change and its cached result stands where they do not. No fact holds the change
base's commit id, which differs in every merge group while the bytes a check compares may not, so a
later base that holds the same facts leaves the key, and the cached result, as they were.

The change base is the commit a change lands onto. CI names it in LEGION_BASE_SHA, which
.github/scripts/ci-leg.sh exports to every Bazel command of a test leg from the targets job's
base.txt; for a run outside GitHub Actions that has no base, it exports the no-base fact
CI_COMPARISON_KIND=none in its place (.github/ci-notes/ci-job-targets.md#the-comparison-base). A
repository rule sees the whole of Bazel's client environment, so a developer names a base the same
way, `LEGION_BASE_SHA=<commit> bazel test <target>` (or --repo_env=LEGION_BASE_SHA=<commit>), and
Bazel fetches the repository again whenever either variable changes.

A git_facts repository holds, for what its attributes ask:
  state      one line: `base`; `none`, the no-base fact; or `unset`, neither variable, as in a
             local run that names no base or a job that runs no test (the targets job's
             bazel-diff, the repository-cache fill);
  paths      the paths it reads at the base, one a line: a file's, or a directory's, which ends
             in /;
  files/<p>  under `base`, the bytes the base holds at each path p of paths that it holds as a
             file, and at each file below a directory's path (bazel/change-base.sh); a Bazel
             package's file among them (BUILD.bazel and the like) fails, since it would hide the
             files below it from the repository's targets: a directory that holds one is named
             with archive;
  tree.z     under `base`, with tree, the base's whole listing, or that of the entries scope
             matches, in `git ls-tree -r -z --full-tree`'s form: each entry's mode, type, object id
             and path, which a check's copy builds the base's tree from (git diff of the base and
             the head needs no file's bytes);
  archive.tar  under `base`, with archive or go_roots, the base's files at those paths, and at
             each package directory go_roots import, links and modes kept, as one tar whose bytes
             are those files' alone, for a check that builds the base or reads its files; and with
             modules, modules/<p>, the base's bytes of those Go module files, whose modules the
             target :archive_modules downloads (go_module_proxy);
  index.z    with index, the paths the checkout's git index holds, or those scope matches, each
             with its mode and object id (bazel/git-index.sh), so a check's copy makes HEAD of
             them without reading a file;
  range/     with range_file, what dispatch-readme-guard judges (bazel/git-range.sh): whether
             that file differs between the base and the working tree, and where it does, the
             changes to judge, with each revision a change builds as range/trees/<label>.tar and
             its module files below range/modules/<label>/, whose modules the target
             :range_modules_<label> downloads.
and the targets :base (state, with the base's facts as its runfiles), :index and :range.

A CI_COMPARISON_KIND other than none, that fact beside a LEGION_BASE_SHA, and a base the readers
cannot read (a LEGION_BASE_SHA that is no full commit id among them: a key on a ref name would
not follow the ref) each fail the fetch, naming why. The index and the range are read from the
checkout's git files, which the rule watches, so a commit, a checkout or an add fetches it again.
"""

def _base_build(rctx, state):
    data = ["paths"] + (["tree.z"] if rctx.attr.tree and state == "base" else [])
    text = """\
filegroup(
    name = "base",
    srcs = ["state"],
    data = {data} + glob(["files/**", "archive.tar", "modules/**"], allow_empty = True),
    visibility = ["//visibility:public"],
)
""".format(data = json.encode(data))
    if (rctx.attr.archive or rctx.attr.go_roots) and rctx.attr.modules:
        text += _modules_build("archive_modules", "modules", rctx.attr.modules) if state == "base" else _no_modules_build("archive_modules")
    return text

def _modules_build(name, root, modules):
    return """
go_module_proxy(
    name = "{name}",
    srcs = glob({srcs}, allow_empty = True),
    strip_prefix = "{root}",
    visibility = ["//visibility:public"],
)
""".format(name = name, root = root, srcs = json.encode(["%s/%s" % (root, module) for module in modules]))

def _no_modules_build(name):
    # A filegroup of nothing, so the label stands in every state: a check finds no base to build.
    return """
filegroup(
    name = "{name}",
    srcs = [],
    visibility = ["//visibility:public"],
)
""".format(name = name)

def _git_paths(rctx, workspace, names):
    """The absolute paths of names in the checkout's git directory (`git rev-parse --git-path`),
    which a linked worktree keeps apart from the clone's store."""
    args = ["git", "-C", str(workspace), "rev-parse", "--path-format=absolute"]
    for name in names:
        args += ["--git-path", name]
    result = rctx.execute(args, timeout = 60)
    if result.return_code != 0:
        fail("git_facts: cannot find the git directory of %s: %s" % (workspace, result.stderr.strip()))
    return result.stdout.strip().split("\n")

def _watch_head(rctx, workspace):
    """Watches what names HEAD's commit: HEAD itself, the branch it names and the packed refs."""
    names = ["HEAD", "packed-refs"]
    branch = rctx.execute(["git", "-C", str(workspace), "symbolic-ref", "-q", "HEAD"], timeout = 60)
    if branch.return_code == 0 and branch.stdout.strip():
        names.append(branch.stdout.strip())
    for path in _git_paths(rctx, workspace, names):
        rctx.watch(rctx.path(path))

def _run(rctx, what, args):
    result = rctx.execute(args, timeout = 1200)
    if result.return_code != 0:
        fail("git_facts: cannot read %s: %s" % (what, result.stderr.strip()))

def _git_facts_impl(rctx):
    workspace = rctx.path(rctx.attr._workspace).dirname
    commit = rctx.getenv("LEGION_BASE_SHA", "")
    kind = rctx.getenv("CI_COMPARISON_KIND", None)
    if kind != None:
        if kind != "none":
            fail("git_facts: CI_COMPARISON_KIND is %r: a run with no base passes none, and a run with a base passes no CI_COMPARISON_KIND" % kind)
        if commit:
            fail("git_facts: CI_COMPARISON_KIND is none and LEGION_BASE_SHA is %s: a run has its base or none" % commit)
        state = "none"
    elif commit:
        state = "base"
    else:
        state = "unset"
    build = ""
    if rctx.attr.paths or rctx.attr.tree or rctx.attr.archive or rctx.attr.go_roots:
        if state == "base":
            reader = rctx.path(rctx.attr._base_reader)
            rctx.watch(reader)
            options = (["--tree"] + ["--scope=" + path for path in rctx.attr.scope] if rctx.attr.tree else []) + ["--archive=" + path for path in rctx.attr.archive] + ["--module=" + path for path in rctx.attr.modules]
            if rctx.attr.go_roots:
                options += ["--go-module=" + rctx.attr.go_module] + ["--go-root=" + path for path in rctx.attr.go_roots]
            _run(rctx, "the change base LEGION_BASE_SHA=%s" % commit, ["bash", reader] + options + [workspace, commit, rctx.path(".")] + rctx.attr.paths)
        rctx.file("paths", "".join([path + "\n" for path in rctx.attr.paths]), executable = False)
        build += _base_build(rctx, state)
    if rctx.attr.index:
        reader = rctx.path(rctx.attr._index_reader)
        rctx.watch(reader)
        for path in _git_paths(rctx, workspace, ["index"]):
            rctx.watch(rctx.path(path))
        _run(rctx, "the checkout's index", ["bash", reader, workspace, rctx.path(".")] + rctx.attr.scope)
        build += """
filegroup(
    name = "index",
    srcs = ["index.z"],
    visibility = ["//visibility:public"],
)
"""
    if rctx.attr.range_file:
        labels = []
        if state == "base":
            reader = rctx.path(rctx.attr._range_reader)
            rctx.watch(reader)

            # The working tree's copy of the file, which the range compares with the base's.
            watched = rctx.attr.range_file
            rctx.watch(rctx.path(watched))
            path = "%s/%s" % (watched.package, watched.name) if watched.package else watched.name
            for git_path in _git_paths(rctx, workspace, ["index"]):
                rctx.watch(rctx.path(git_path))
            _watch_head(rctx, workspace)
            mode = rctx.getenv("REGISTRY_MODE", "")
            options = ["--archive=" + p for p in rctx.attr.range_archive] + ["--module=" + p for p in rctx.attr.range_modules]
            _run(rctx, "the range of the change base LEGION_BASE_SHA=%s" % commit, ["bash", reader] + options + [workspace, commit, rctx.path("range"), mode, path])
            listed = rctx.path("range/trees")
            if listed.exists:
                labels = sorted([entry.basename[:-len(".tar")] for entry in listed.readdir() if entry.basename.endswith(".tar")])
        else:
            rctx.file("range/state", state + "\n", executable = False)
        build += """
filegroup(
    name = "range",
    srcs = ["range/state"],
    data = glob(["range/**"], allow_empty = True) + {modules},
    visibility = ["//visibility:public"],
)
""".format(modules = json.encode([":range_modules_" + label for label in labels]))
        for label in labels:
            build += _modules_build("range_modules_" + label, "range/modules/" + label, rctx.attr.range_modules)
    if not build:
        fail("git_facts: name at least one fact: paths, tree, archive, go_roots, index or range_file")
    rctx.file("state", state + "\n", executable = False)
    rctx.file("BUILD.bazel", 'load("@@//bazel/go:module_proxy.bzl", "go_module_proxy")\n\n' + build, executable = False)

git_facts = repository_rule(
    implementation = _git_facts_impl,
    attrs = {
        "archive": attr.string_list(doc = "Paths below the repository's root whose files at the base the repository holds in archive.tar, links and modes kept."),
        "go_module": attr.string(doc = "With go_roots, the Go module whose packages they import, as <import path>=<directory>."),
        "go_roots": attr.string_list(doc = "Package directories of go_module: archive.tar also holds, at the base, the directory of every package of that module they import, transitively (bazel/change-base.sh's --go-root), so the archive changes only where those packages do."),
        "index": attr.bool(doc = "Hold index.z, the paths the checkout's git index holds."),
        "modules": attr.string_list(doc = "The Go workspace and module files of the base, at their paths from the root, held below modules/, which :archive_modules downloads the modules of."),
        "paths": attr.string_list(doc = "The paths below the repository's root whose bytes at the base a test compares: a file's, or a directory's, which ends in / and takes each file below it."),
        "range_archive": attr.string_list(doc = "With range_file, the paths of each revision a judged change builds, held as range/trees/<label>.tar."),
        "range_file": attr.label(allow_single_file = True, doc = "The file whose edits dispatch-readme-guard judges: the range of the change base to HEAD and the working tree, split along the first parent where REGISTRY_MODE is merged-range."),
        "range_modules": attr.string_list(doc = "With range_file, the Go workspace and module files of each such revision, held below range/modules/<label>/, which :range_modules_<label> downloads the modules of."),
        "scope": attr.string_list(doc = "Git pathspecs (magic such as :(glob) and :(exclude) among them) whose entries index and tree hold, in place of the whole tree's, so the facts change only where the paths they match do."),
        "tree": attr.bool(doc = "Hold tree.z, the base's whole listing, or that of the entries scope matches."),
        "_base_reader": attr.label(default = "//bazel:change-base.sh", allow_single_file = True),
        "_index_reader": attr.label(default = "//bazel:git-index.sh", allow_single_file = True),
        "_range_reader": attr.label(default = "//bazel:git-range.sh", allow_single_file = True),
        "_workspace": attr.label(default = "//:MODULE.bazel", allow_single_file = True),
    },
    doc = "What a check reads from git: the change base's bytes, listing or files, the checkout's index, or a range of the base to HEAD, as targets a test holds.",
)
