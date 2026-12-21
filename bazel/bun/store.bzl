"""bun_store: a pinned Bun install (bazel/tools/repositories.bzl's bun_checkout) as build outputs.

One action extracts the install's archive into the outputs, at their paths under `<name>/`, so a
build extracts it once, the remote cache holds the result, and each test that holds it links to it
(bazel/bun/runner.sh) in place of extracting it itself.

A directory output holds no symbolic link: Bazel follows each link a directory output holds, and
Bun's store is links between package directories. So the outputs are the largest directories that
hold no link (trees), the regular files outside them (files), and each link as an output of its
own (links, by path, to its target). Bazel passes a link output on to a sandbox, a runfiles tree
or a remote executor as the link itself, and the action leaves it beside the directories it
links, so a module that resolves to its real path still finds its dependencies beside it.
"""

def _bun_store_impl(ctx):
    prefix = ctx.label.name + "/"
    paths = ctx.attr.trees + ctx.attr.files + sorted(ctx.attr.links.keys())
    if not paths:
        fail("%s: the install holds nothing" % ctx.label)
    outputs = (
        [ctx.actions.declare_directory(prefix + path) for path in ctx.attr.trees] +
        [ctx.actions.declare_file(prefix + path) for path in ctx.attr.files] +
        [ctx.actions.declare_symlink(prefix + path) for path in sorted(ctx.attr.links.keys())]
    )

    # The directory the archive's paths start from: <name>/ in the package's output directory.
    root = outputs[0].path[:-len(paths[0])]
    ctx.actions.run_shell(
        inputs = [ctx.file.archive],
        outputs = outputs,
        command = 'LC_ALL=C TAR_OPTIONS= tar -xf "$1" -C "$2"',
        arguments = [ctx.file.archive.path, root],
        # No PATH of the host's beyond the system directories, as bun_build's.
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "BunStore",
        progress_message = "Extracting the Bun install %{label}",
    )
    return [DefaultInfo(files = depset(outputs), runfiles = ctx.runfiles(files = outputs))]

bun_store = rule(
    implementation = _bun_store_impl,
    attrs = {
        "archive": attr.label(mandatory = True, allow_single_file = True, doc = "The install's archive, every path in it from the install's root."),
        "trees": attr.string_list(doc = "Each largest directory of the archive that holds no link."),
        "files": attr.string_list(doc = "Each regular file of the archive outside those directories."),
        "links": attr.string_dict(doc = "Each link of the archive, by its path, to its target."),
    },
    doc = "A pinned Bun install's archive as build outputs, one extraction for every target that holds them.",
)
