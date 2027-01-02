"""Manifest inputs for builds that don't read Go's directness annotations."""

_GO_BUILD_MANIFESTS = Label("//bazel/go/internal/buildmod:workspace")
_GoBuildManifests = provider(fields = ["files", "prefix"])

def _go_build_manifests_impl(ctx):
    files = {}
    args = ctx.actions.args()
    for src in ctx.files.srcs:
        if src.basename == "go.mod":
            out = ctx.actions.declare_file(ctx.label.name + "/" + src.short_path)
            args.add(src)
            args.add(out)
            files[src] = out
    if not files:
        fail("%s: srcs holds no go.mod files" % ctx.label)
    ctx.actions.run(
        executable = ctx.executable._buildmod,
        inputs = files.keys(),
        outputs = files.values(),
        arguments = [args],
        mnemonic = "GoBuildManifests",
    )
    first = files.keys()[0]
    prefix = files[first].path.removesuffix("/" + first.short_path)
    return [
        DefaultInfo(files = depset(files.values())),
        _GoBuildManifests(files = files, prefix = prefix),
    ]

go_build_manifests = rule(
    implementation = _go_build_manifests_impl,
    attrs = {
        "srcs": attr.label(allow_files = True, mandatory = True),
        "_buildmod": attr.label(default = "//bazel/go/internal/buildmod", cfg = "exec", executable = True),
    },
    doc = "The declared workspace's go.mod files, with directness annotations removed.",
)

def go_build_manifests_attr():
    """The projected counterpart of the raw //:go_work inputs, which go_build_source_map and go_build_tar_inputs select from per file."""
    return attr.label(default = _GO_BUILD_MANIFESTS, providers = [_GoBuildManifests])

def go_build_source_map(files, manifests):
    """Map workspace paths to files, replacing only go.mod files the caller declares."""
    projected = manifests[_GoBuildManifests].files if manifests else {}
    return {file.short_path: projected.get(file, file) for file in files}

def go_build_tar_inputs(ctx, files, manifests, name = "files"):
    """Inputs for tar -T, listed in <target>.<name>, with a directory switch to restore projected files at their original paths; workspace_paths names every file by its path from the root, with no switch."""
    projection = manifests[_GoBuildManifests] if manifests else None
    raw = {}
    projected = {}
    for file in files:
        if projection and file in projection.files:
            projected[file.short_path] = projection.files[file]
        else:
            if not file.is_source:
                fail("%s: %s is built by another target, and the action copies source files by their paths from the root" % (ctx.label, file.short_path))
            raw[file.path] = file
    paths = sorted(raw.keys())
    if projected:
        paths += ["-C" + projection.prefix] + sorted(projected.keys())
    listing = ctx.actions.declare_file("%s.%s" % (ctx.label.name, name))
    ctx.actions.write(listing, "".join([path + "\n" for path in paths]))
    return struct(listing = listing, files = raw.values() + projected.values(), workspace_paths = sorted(raw.keys() + projected.keys()))
