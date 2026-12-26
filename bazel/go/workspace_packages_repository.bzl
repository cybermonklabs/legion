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

def _workspace_packages_repository_impl(ctx):
    ignored, ignored_basenames = _ignored_directories(ctx)
    deleted = _deleted_packages(ctx)
    packages = {}
    gazelle_paths = []
    barrier_census_sources = []
    level = [(ctx.workspace_root.realpath, "", "", False)]
    for _ in range(128):
        if not level:
            break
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
            embed_scope = (embed_scope and not has_build) or any([name.endswith(".go") for name in names])
            for entry in entries:
                name = entry.basename
                child = relative + "/" + name if relative else name
                if child in ignored or name in ignored_basenames:
                    continue
                if name == "barrier_census.go" and module == "packages/daemon" and not entry.is_dir:
                    barrier_census_sources.append(child)
                if entry.is_dir and entry == entry.realpath:
                    below.append((entry, child, module, embed_scope))
                elif embed_scope:
                    gazelle_paths.append(child)
        level = below
    if level or "" not in packages:
        fail("could not enumerate the main repository's Bazel packages")
    ctx.file("BUILD.bazel", "")
    ctx.file("packages.bzl", "PACKAGES = " + repr(sorted(packages.items())) + "\n")
    ctx.file("gazelle_paths.bzl", "GAZELLE_PATHS = " + repr(sorted(gazelle_paths)) + "\n")
    ctx.file("barrier_census.bzl", "BARRIER_CENSUS_SOURCES = " + repr(sorted(barrier_census_sources)) + "\n")

workspace_packages_repository = repository_rule(implementation = _workspace_packages_repository_impl)
