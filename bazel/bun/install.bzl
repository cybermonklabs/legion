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

def _bun_node_modules_impl(ctx):
    root_symlinks = {}
    for member in ctx.attr.members:
        link = ctx.actions.declare_symlink("node_modules_links/" + member)

        # From the link's runfiles directory, _main/<member>'s, up to the runfiles root and down to
        # the member in the install's own runfiles.
        up = "../" * (member.count("/") + 1)
        ctx.actions.symlink(output = link, target_path = up + ctx.label.repo_name + "/" + member)
        root_symlinks["_main/" + member] = link
    install = ctx.attr.install[DefaultInfo]

    # The links go into runfiles at their _main paths alone, not as the rule's files: a rule that
    # holds this target in its data (go_test) puts a target's files into runfiles at their own
    # paths too, where these relative links would point to nothing.
    return [DefaultInfo(
        files = depset(),
        runfiles = ctx.runfiles(root_symlinks = root_symlinks).merge(install.default_runfiles),
    )]

# The install's node_modules at the main repository's paths in a target's runfiles, as `bun install`
# leaves them in a checkout: _main/node_modules and each workspace's _main/<workspace>/node_modules,
# each a declared link into :install's runfiles. A program the target runs over the main
# repository's sources (bun on @legion/contracts' modules) resolves their third-party imports from
# there, in any sandbox. An import of another workspace package reaches a directory of the install
# that holds only that package's node_modules, not its sources, unless the target declares them. A
# Bun test target of bazel/bun/defs.bzl takes :install alone: its runner copies _main, and builds
# the copy's node_modules itself.
bun_node_modules = rule(
    implementation = _bun_node_modules_impl,
    attrs = {
        "install": attr.label(mandatory = True, doc = "The install's files and links: :install."),
        "members": attr.string_list(doc = "Each node_modules directory of the install, from the repository's root."),
    },
    doc = "The install's node_modules directories, linked at the main repository's paths in runfiles.",
)
