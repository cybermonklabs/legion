"""Repositories for the declared test tools and pinned Bun installs."""

def _bun_checkout_impl(rctx):
    # The selected repository already performs the frozen, script-free install. Its package.json
    # is the existing public binding; no projected manifest or second install is needed.
    root = rctx.path(rctx.attr.install).dirname
    rctx.watch_tree(root)
    workspaces = rctx.read(root.get_child("workspaces.txt")).splitlines()
    members = ["node_modules"]
    for workspace in workspaces:
        if root.get_child(workspace + "/node_modules").exists:
            members.append(workspace + "/node_modules")

    # An archive is a runfile of the actual install bytes, not a glob that follows
    # node_modules' workspace links recursively. bun-checkout.sh writes it in the one canonical
    # form that its publisher also verifies an existing install in.
    if rctx.which("tar") == None:
        fail("bun_checkout requires GNU tar")
    result = rctx.execute(
        ["bash", rctx.path(rctx.attr.tool), "archive", str(root), str(rctx.path("install.tar"))] + members,
        timeout = 180,
    )
    if result.return_code != 0:
        fail("bun_checkout: cannot archive the pinned install: " + result.stderr)
    digest = rctx.execute(["sha256sum", rctx.path("install.tar")])
    if digest.return_code != 0:
        fail("bun_checkout: cannot hash the pinned install: " + digest.stderr)

    # The outputs :store declares: its directories hold no link, since a Bazel directory output
    # follows the links it holds, and each link is an output of its own (bun-checkout.sh layout).
    layout = rctx.execute(["bash", rctx.path(rctx.attr.tool), "layout", str(root)] + members, timeout = 180)
    if layout.return_code != 0:
        fail("bun_checkout: cannot read the pinned install's layout: " + layout.stderr)
    trees, files, links = [], [], {}
    for line in layout.stdout.splitlines():
        fields = line.split("\t")
        if fields[0] == "tree" and len(fields) == 2:
            trees.append(fields[1])
        elif fields[0] == "file" and len(fields) == 2:
            files.append(fields[1])
        elif fields[0] == "link" and len(fields) == 3:
            links[fields[1]] = fields[2]
        else:
            fail("bun_checkout: a layout line of no known form: %r" % line)
    rctx.file("install.sha256", digest.stdout.split(" ")[0] + "\n", executable = False)
    rctx.file("members.txt", "\n".join(members) + "\n", executable = False)
    rctx.file("workspaces.txt", "\n".join(workspaces) + "\n", executable = False)
    rctx.file("BUILD.bazel", """load("@@//bazel/bun:store.bzl", "bun_store")

package(default_visibility = ["//visibility:public"])

exports_files(["install.tar", "members.txt"])

filegroup(
    name = "install",
    srcs = ["install.tar"],
    data = ["install.sha256", "members.txt", "workspaces.txt"],
)

# The install as build outputs under store/, at their paths in it: one extraction of install.tar,
# which a test holds and links to (bazel/bun/runner.sh) in place of extracting it itself.
bun_store(
    name = "store",
    archive = "install.tar",
    trees = %s,
    files = %s,
    links = %s,
)
""" % (repr(trees), repr(files), repr(links)))

bun_checkout = repository_rule(
    implementation = _bun_checkout_impl,
    attrs = {
        "install": attr.label(default = "@bun_deps//:package.json", allow_single_file = True),
        "tool": attr.label(default = "//bazel/tools:bun-checkout.sh", allow_single_file = True),
    },
    doc = "The complete existing Bun install, as an archive with deterministic metadata and as the build outputs of :store.",
)
