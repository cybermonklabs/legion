"""bun_store: a pinned Bun install (bazel/tools/repositories.bzl's bun_checkout) as build outputs.

One action extracts the install's archive into the outputs, at their paths under `<name>/`, so a
build extracts it once and each test that holds it links to it (bazel/bun/runner.sh) in place of
extracting it itself. A CI job's remote-cache setup runs the action on the runner and never
caches it (.github/actions/setup-bazel/remote-cache.sh): its outputs download slower than they
extract.

A directory output holds no symbolic link: Bazel follows each link a directory output holds, and
Bun's store is links between package directories. So the outputs are the largest directories that
hold no link (trees), the regular files outside them (files), and each link as an output of its
own (links, by path, to its target). Bazel passes a link output on to a sandbox, a runfiles tree
or a remote executor as the link itself, and the action leaves it beside the directories it
links, so a module that resolves to its real path still finds its dependencies beside it.

A sandbox can hold each file of a directory output as a link to the file's real path, so the
copy of a package there is a directory of links, each leading somewhere else. A program that
resolves a module's real path (omp's extension loader) must find the whole store at one path, as
the install wrote it. So the outputs also hold `<name>/.root`, an empty file at their root: the
directory of its real path is the outputs' own tree of files and links, where a reader links to.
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
    marker = ctx.actions.declare_file(prefix + ".root")

    # The directory the archive's paths start from: <name>/ in the package's output directory.
    root = outputs[0].path[:-len(paths[0])]
    ctx.actions.run_shell(
        inputs = [ctx.file.archive],
        outputs = outputs + [marker],
        command = 'LC_ALL=C TAR_OPTIONS= tar -xf "$1" -C "$2" && : > "$3"',
        arguments = [ctx.file.archive.path, root, marker.path],
        # No PATH of the host's beyond the system directories, as bun_build's.
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "BunStore",
        progress_message = "Extracting the Bun install %{label}",
    )
    outputs.append(marker)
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
