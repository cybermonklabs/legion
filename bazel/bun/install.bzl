"""bun_install_files: the Bun install as declared files and links, which @bun_deps' BUILD writes.

Each file of the install's node_modules trees is a source file of @bun_deps, and each link in them
is a declared link (ctx.actions.declare_symlink) with the install's own relative target, so a
target that holds :install in its runfiles finds the install's layout there, links and all, in any
sandbox: the hermetic linux-sandbox hard-links each file into the action's own root and makes each
declared link again with its target. A link followed instead would repeat each package's whole
dependency closure under every package that depends on it, since Bun's isolated store links each
package's dependencies to their entries in node_modules/.bun.
"""

def _bun_install_files_impl(ctx):
    links = []
    for path, target in ctx.attr.links.items():
        link = ctx.actions.declare_symlink(path)
        ctx.actions.symlink(output = link, target_path = target)
        links.append(link)
    files = ctx.files.srcs + links
    return [DefaultInfo(files = depset(files), runfiles = ctx.runfiles(files = files))]

bun_install_files = rule(
    implementation = _bun_install_files_impl,
    attrs = {
        "links": attr.string_dict(doc = "Each link of the install, from the repository's root, to its relative target."),
        "srcs": attr.label_list(allow_files = True, doc = "Each file of the install."),
    },
    doc = "The Bun install's files and links, in its own layout, as runfiles.",
)
