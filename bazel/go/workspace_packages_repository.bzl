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

def walk_workspace_directories(ctx, roots, visit, state):
    ignored, ignored_basenames = _ignored_directories(ctx)
    workspace = ctx.workspace_root.realpath
    level = [(ctx.path(str(workspace) + "/" + root) if root else workspace, root, "") for root in roots]
    for _ in range(128):
        if not level:
            break
        below = []
        for path, relative, module in level:
            entries = path.readdir(watch = "yes")
            names = {entry.basename: True for entry in entries}
            if "go.mod" in names:
                module = relative
            visit(ctx, relative, module, entries, names, state)
            for entry in entries:
                name = entry.basename
                child = relative + "/" + name if relative else name
                if child in ignored or name in ignored_basenames:
                    continue
                if entry.is_dir and entry == entry.realpath:
                    below.append((entry, child, module))
        level = below
    if level:
        fail("could not enumerate the main repository's directories")

def _record_package(_ctx, relative, module, _entries, names, state):
    if relative not in state.deleted and ("BUILD.bazel" in names or "BUILD" in names):
        state.packages[relative] = module

def _workspace_packages_repository_impl(ctx):
    packages = {}
    walk_workspace_directories(ctx, [""], _record_package, struct(deleted = _deleted_packages(ctx), packages = packages))
    if "" not in packages:
        fail("could not find the main repository's root package")
    ctx.file("BUILD.bazel", "")
    ctx.file("packages.bzl", "PACKAGES = " + repr(sorted(packages.items())) + "\n")

workspace_packages_repository = repository_rule(implementation = _workspace_packages_repository_impl)
