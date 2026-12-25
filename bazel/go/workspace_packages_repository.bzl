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

_BUILD_TAGS = "gazelle:build_tags"
_TAGS_OFF = "legion:vet_tags_off"

def _not_vet_tags(ctx):
    """The names of go_build_tags.py's NOT_TAGS, read from that script so the two agree: a build
    constraint may use them, and no vet set takes them, because the toolchain sets them or their
    files compile against no tree a vet builds. A name of its NOT_TAG_PATTERN (a Go release or an
    experiment) is read here too, since no set takes one of those either."""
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

def _scanned(module, package):
    """Whether go_build_tags.py reads the package's Go files: it walks the module as the go command
    does, which passes over testdata, node_modules and a name starting with `.` or `_`."""
    for part in package[len(module):].split("/"):
        if part.startswith((".", "_")) or part in ["node_modules", "testdata"]:
            return False
    return True

def _directive(line, name):
    """The value of the comment directive `name` on `line`, or None where the line is another
    line. Gazelle reads a directive with or without a space after the `#`, so this does too."""
    if not line.startswith("#"):
        return None
    rest = line[1:].strip()
    if not rest.startswith(name):
        return None
    return rest[len(name):].strip()

def _declared_tags(ctx, build_file, module, package, not_vet_tags, tags, tags_off):
    """Reads one package's build-tag directives into `tags` and `tags_off`, each keyed by module.

    `# gazelle:build_tags <tags>` names the tags a package's Go files are built under, which
    Gazelle needs to put those files in a target, and `# legion:vet_tags_off <tag>` says that a
    file of the package is built only while <tag> is off. A derived vet of the module runs under
    the tags its packages declare, so a new tag edits no list the module shares
    (bazel/go/vet_tag_sets.bzl).
    """
    for line in ctx.read(build_file).splitlines():
        line = line.strip()
        declared = _directive(line, _BUILD_TAGS)
        off = _directive(line, _TAGS_OFF)
        if declared != None:
            for tag in declared.split(","):
                tag = tag.strip()
                if tag and not _is_not_vet_tag(tag, not_vet_tags):
                    tags.setdefault(module, {})[tag] = True
        elif off != None:
            if not off:
                fail("//%s: `# %s` names no build tag" % (package, _TAGS_OFF))
            tags_off.setdefault(module, {})[off] = package

def _workspace_packages_repository_impl(ctx):
    ignored, ignored_basenames = _ignored_directories(ctx)
    deleted = _deleted_packages(ctx)
    packages = {}
    gazelle_paths = []
    not_vet_tags = _not_vet_tags(ctx)
    tags = {}
    tags_off = {}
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
            build_file = "BUILD.bazel" if "BUILD.bazel" in names else ("BUILD" if "BUILD" in names else None)
            if relative not in deleted and build_file:
                packages[relative] = module
                if module and _scanned(module, relative):
                    _declared_tags(ctx, path.get_child(build_file), module, relative, not_vet_tags, tags, tags_off)

            # A Go directory can embed any filename below it, up to another
            # BUILD file. Gazelle also checks whether its testdata is empty.
            embed_scope = (embed_scope and not build_file) or any([name.endswith(".go") for name in names])
            for entry in entries:
                name = entry.basename
                child = relative + "/" + name if relative else name
                if child in ignored or name in ignored_basenames:
                    continue
                if entry.is_dir and entry == entry.realpath:
                    below.append((entry, child, module, embed_scope))
                elif embed_scope:
                    gazelle_paths.append(child)
        level = below
    if level or "" not in packages:
        fail("could not enumerate the main repository's Bazel packages")
    for module, off in tags_off.items():
        for tag, package in off.items():
            if tag not in tags.get(module, {}):
                fail("//%s: `# %s %s` names a tag no package of //%s declares with `# %s`" %
                     (package, _TAGS_OFF, tag, module, _BUILD_TAGS))
    ctx.file("BUILD.bazel", "")
    ctx.file("packages.bzl", "PACKAGES = " + repr(sorted(packages.items())) + "\n")
    ctx.file("gazelle_paths.bzl", "GAZELLE_PATHS = " + repr(sorted(gazelle_paths)) + "\n")
    ctx.file("vet_tags.bzl", "\n".join([
        "VET_TAGS = " + repr({module: sorted(names) for module, names in sorted(tags.items())}),
        "VET_TAGS_OFF = " + repr({module: sorted(off) for module, off in sorted(tags_off.items())}),
    ]) + "\n")

workspace_packages_repository = repository_rule(implementation = _workspace_packages_repository_impl)
