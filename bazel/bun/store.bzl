"""Expose a frozen Bun install as Bazel outputs that tests can link to."""

def _bun_store_impl(ctx):
    prefix = ctx.label.name + "/"
    directories = [ctx.actions.declare_directory(prefix + path) for path in ctx.attr.trees]
    files = [ctx.actions.declare_file(prefix + path) for path in ctx.attr.files]
    links = [ctx.actions.declare_symlink(prefix + path) for path in ctx.attr.links]

    # Consumers resolve the marker to find the store with package links and files together.
    marker = ctx.actions.declare_file(prefix + ".root")
    outputs = directories + files + links + [marker]

    # tar compares each listed name with every entry, so a package is one name, its directory.
    listed = ctx.actions.args()
    listed.set_param_file_format("multiline")
    listed.use_param_file("%s", use_always = True)
    listed.add_all(depset([
        "/".join(path.split("/")[:3]) if path.startswith("node_modules/.bun/") else path
        for path in ctx.attr.trees + ctx.attr.files + ctx.attr.links
    ]))
    ctx.actions.run_shell(
        inputs = depset([ctx.file.archive, ctx.file._tar], transitive = [ctx.attr._tar[DefaultInfo].default_runfiles.files]),
        outputs = outputs,
        command = 'LC_ALL=C TAR_OPTIONS= "$1" -xf "$2" -C "${3%/*}" -T "$4" && : > "$3"',
        arguments = [ctx.file._tar.path, ctx.file.archive.path, marker.path, listed],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {} if ctx.attr.remote_cache else {"no-remote-cache": "1"},
        mnemonic = "BunStore",
        progress_message = "Extracting the Bun install %{label}",
    )
    return [DefaultInfo(files = depset(outputs), runfiles = ctx.runfiles(files = outputs))]

bun_store = rule(
    implementation = _bun_store_impl,
    attrs = {
        "archive": attr.label(mandatory = True, allow_single_file = True),
        "files": attr.string_list(),
        "links": attr.string_list(),
        "remote_cache": attr.bool(default = True),
        "trees": attr.string_list(),
        "_tar": attr.label(default = "@tar//:tar", allow_single_file = True, cfg = "exec"),
    },
)
