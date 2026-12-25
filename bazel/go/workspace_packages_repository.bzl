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

def _excluded_envoy_imports(ctx, roots, packages, skipped_aliases):
    copied = {}
    originals = {}
    skipped = {alias: True for alias in skipped_aliases}
    level = []
    for directory, relative in roots:
        owner = relative
        for _ in range(len(relative.split("/")) + 1):
            if owner in packages:
                break
            owner = owner.rpartition("/")[0]
        level.append((directory, relative, owner))
    for _ in range(128):
        if not level:
            break
        below = []
        for directory, relative, owner in level:
            for entry in directory.readdir(watch = "yes"):
                child = relative + "/" + entry.basename
                if entry.is_dir:
                    if entry == entry.realpath:
                        below.append((entry, child, owner))
                    else:
                        skipped[child] = True
                elif entry.basename.endswith(".go") or entry.basename == "go.mod":
                    if not child.startswith("packages/envoy/") or "\\" in child or any([part in ["", ".", ".."] for part in child.split("/")]):
                        fail("unsafe excluded Envoy import path: %s" % child)
                    if child in copied:
                        fail("duplicate excluded Envoy import path: %s" % child)
                    copied[child] = True
                    target = child[len(owner) + 1:] if owner else child
                    originals.setdefault(owner, []).append(target)
                    ctx.file(child, ctx.read(entry, watch = "yes"), executable = False)
        level = below
    if level:
        fail("could not enumerate excluded Envoy import files")
    ctx.file("excluded_envoy_imports.bzl", """EXCLUDED_ENVOY_ORIGINAL_SRCS = %s
EXCLUDED_ENVOY_SELECTOR_GROUPS = %s
EXCLUDED_ENVOY_SKIPPED_ALIASES = %s
""" % (
        repr({owner: sorted(sources) for owner, sources in sorted(originals.items())}),
        repr(["//%s:excluded_envoy_selector" % owner for owner in sorted(originals)]),
        repr(sorted(skipped)),
    ))
    ctx.file("BUILD.bazel", """filegroup(
    name = "excluded_envoy_imports",
    srcs = %s,
    visibility = ["//visibility:public"],
)
""" % repr(sorted(copied)))

def _workspace_packages_repository_impl(ctx):
    ignored, ignored_basenames = _ignored_directories(ctx)
    deleted = _deleted_packages(ctx)
    packages = {}
    gazelle_paths = []
    excluded_envoy = []
    skipped_aliases = []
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
                    if (child == "packages/envoy" or child.startswith("packages/envoy/")) and entry.is_dir:
                        if entry == entry.realpath:
                            excluded_envoy.append((entry, child))
                        else:
                            skipped_aliases.append(child)
                    continue
                if entry.is_dir:
                    if entry == entry.realpath:
                        below.append((entry, child, module, embed_scope))
                    else:
                        if child == "packages/envoy" or child.startswith("packages/envoy/"):
                            skipped_aliases.append(child)
                        if embed_scope:
                            gazelle_paths.append(child)
                elif embed_scope:
                    gazelle_paths.append(child)
        level = below
    if level or "" not in packages:
        fail("could not enumerate the main repository's Bazel packages")
    _excluded_envoy_imports(ctx, excluded_envoy, packages, skipped_aliases)
    ctx.file("packages.bzl", "PACKAGES = " + repr(sorted(packages.items())) + "\n")
    ctx.file("gazelle_paths.bzl", "GAZELLE_PATHS = " + repr(sorted(gazelle_paths)) + "\n")

workspace_packages_repository = repository_rule(
    implementation = _workspace_packages_repository_impl,
    doc = "The workspace's Bazel packages and Gazelle paths, with regular excluded Envoy source copies, owner-local selector membership and skipped directory aliases for the module-order test's environment.",
)
