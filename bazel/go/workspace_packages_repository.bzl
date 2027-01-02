def _ignored_directories(ctx):
    text = ctx.read(Label("//:REPO.bazel"))
    _, found, args = text.partition("ignore_directories([")
    if not found:
        fail("REPO.bazel has no ignore_directories list")
    lines, end, _ = args.partition("])")
    if not end:
        fail("REPO.bazel has an unfinished ignore_directories list")
    exact = {}
    basenames = {}
    for line in lines.splitlines():
        line = line.strip()
        if not line or line.startswith("#"):
            continue
        pattern = json.decode(line.partition("#")[0].strip().rstrip(","))
        if pattern.startswith("**/") and "/" not in pattern[3:] and "*" not in pattern[3:]:
            basenames[pattern[3:]] = True
        elif "*" not in pattern and "?" not in pattern and "[" not in pattern:
            exact[pattern] = True
        else:
            fail("unsupported ignore_directories pattern: %s" % pattern)
    return exact, basenames

def _deleted_packages(ctx):
    deleted = {}
    for line in ctx.read(Label("//:.bazelrc")).splitlines():
        line = line.strip()
        if line.startswith("common --deleted_packages="):
            for name in line.partition("=")[2].split(","):
                deleted[name] = True
    return deleted

def _workspace_source_metadata(ctx):
    git_entry = ctx.workspace_root.get_child(".git")
    ctx.watch(git_entry)
    if not git_entry.exists:
        return "", {}
    git = ctx.which("git")
    if not git:
        fail("git is required to enumerate the workspace's tracked sources")
    root = str(ctx.workspace_root)
    index = ctx.execute([git, "rev-parse", "--path-format=absolute", "--git-path", "index"], working_directory = root)
    if index.return_code:
        fail("could not find the workspace's Git index: %s" % index.stderr)
    ctx.watch(ctx.path(index.stdout.strip()))
    manifests = ctx.execute([git, "ls-files", "-z", "--deduplicate", "--", "go.mod", "*/go.mod"], working_directory = root)
    if manifests.return_code or not manifests.stdout:
        fail("could not enumerate the workspace's tracked go.mod files: %s" % manifests.stderr)
    sources = ctx.execute([git, "ls-files", "-z", "--stage", "--", "packages", "docs", "deploy", "scripts", ".github"], working_directory = root)
    if sources.return_code:
        fail("could not enumerate the sandbox scan's source links: %s" % sources.stderr)
    links = {}
    for row in sources.stdout.split("\000"):
        if row.startswith("120000 "):
            fields, _, path = row.partition("\t")
            _, blob, stage = fields.split(" ")
            if stage != "0":
                fail("the sandbox scan's source link has an unresolved merge: %s" % path)
            target = ctx.execute([git, "cat-file", "blob", blob], working_directory = root)
            if target.return_code or not target.stdout:
                fail("could not read the sandbox scan's source link %s: %s" % (path, target.stderr))
            links[path] = target.stdout
    return manifests.stdout, links

def _workspace_packages_repository_impl(ctx):
    ignored, ignored_basenames = _ignored_directories(ctx)
    deleted = _deleted_packages(ctx)
    packages = {}
    gazelle_paths = []
    level = [(ctx.workspace_root.realpath, "", "", False)]
    level_breaks = ctx.path(Label("@bazel_tools//tools:BUILD")).dirname
    for depth in range(128):
        if not level:
            break

        # A directory that a checkout deleted must not fail the next build (bazelbuild/bazel#30883,
        # fixed in Bazel 9.3.0 and later; no 8.x release has the fix). Bazel 8.9.0 rechecks the
        # inputs this rule recorded in batches: it requests each batch's values together and stops
        # at the first batch with a changed value (RepositoryFunction.java lines 267-286). A new
        # batch starts only at an input Bazel may not request before the earlier batches pass: a
        # path in another repository or a repository dependency (RepoRecordedInput.java lines
        # 137-153, 495-499 and 852-855). Without a break, one batch would ask for every directory
        # listing read below, and the listing of a deleted directory throws "is no longer an
        # existing directory" (DirectoryListingFunction.java lines 42-47). This watch of a
        # different absent file of @bazel_tools before each level starts a new batch there, so the
        # parent's changed listing stops the check before Bazel asks for the deleted child. The line
        # numbers are Bazel 8.9.0's, and this guard depends on how that Bazel batches its checks:
        # after changing .bazelversion and the bazel row of .github/ci-tools.yaml, run
        # bazel/go/deletion-check.sh. Remove these watches on Bazel 9.3.0 or
        # later, and measure this rule's server-start cost then: 9.3.0 checks each directory listing
        # in a batch of its own.
        if depth:
            ctx.watch(level_breaks.get_child("legion-workspace-packages-level-%d" % depth))  # keep: bazelbuild/bazel#30883. Remove once .bazelversion is 9.3.0 or later and both copies without watches in bazel/go/deletion-check.sh survive.
        below = []
        for path, relative, module, embed_scope in level:
            entries = path.readdir(watch = "yes")
            names = {entry.basename: True for entry in entries}
            if "go.mod" in names:
                module = relative
            has_build = "BUILD.bazel" in names or "BUILD" in names
            if relative not in deleted and has_build:
                packages[relative] = module

            # A Go directory can embed any filename below it, up to another
            # BUILD file. Gazelle also checks whether its testdata is empty.
            has_go_file = any([
                entry.basename.endswith(".go") and not (entry.is_dir and entry == entry.realpath)
                for entry in entries
            ])
            embed_scope = (embed_scope and not has_build) or has_go_file
            for entry in entries:
                name = entry.basename
                child = relative + "/" + name if relative else name
                if child in ignored or name in ignored_basenames:
                    continue
                if entry.is_dir and entry == entry.realpath:
                    ctx.watch(entry)  # keep: a directory's type, which its parent's listing does not record (bazelbuild/bazel#30883). Remove once .bazelversion is 9.3.0 or later and both copies without watches in bazel/go/deletion-check.sh survive.
                    below.append((entry, child, module, embed_scope))
                elif embed_scope:
                    gazelle_paths.append(child)
        level = below
    if level or "" not in packages:
        fail("could not enumerate the main repository's Bazel packages")
    go_mod_files, links = _workspace_source_metadata(ctx)
    ctx.file("BUILD.bazel", 'exports_files(["tracked-go-mod-files", "sandbox-scan-links.json"])')
    ctx.file("tracked-go-mod-files", go_mod_files, executable = False)
    ctx.file("sandbox-scan-links.json", json.encode(links), executable = False)
    ctx.file("packages.bzl", "PACKAGES = " + repr(sorted(packages.items())) + "\n")
    ctx.file("gazelle_paths.bzl", "GAZELLE_PATHS = " + repr(sorted(gazelle_paths)) + "\n")

workspace_packages_repository = repository_rule(implementation = _workspace_packages_repository_impl)
