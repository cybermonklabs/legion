"""Repositories for pinned Bun installs."""

_TIMEOUT_SECONDS = 1800

def _bun_checkout_impl(rctx):
    root = rctx.path(rctx.attr.install).dirname
    rctx.watch_tree(root)
    workspaces = rctx.read(root.get_child("workspaces.txt")).splitlines()
    members = ["node_modules"]
    for workspace in workspaces:
        if root.get_child(workspace + "/node_modules").exists:
            members.append(workspace + "/node_modules")

    if rctx.which("tar") == None:
        fail("bun_checkout requires GNU tar")
    result = rctx.execute(
        ["bash", rctx.path(rctx.attr.tool), "archive", str(root), str(rctx.path("install.tar"))] + members,
        timeout = _TIMEOUT_SECONDS,
    )
    if result.return_code != 0:
        fail("bun_checkout: cannot archive the pinned install: " + result.stderr)
    digest = rctx.execute(["sha256sum", rctx.path("install.tar")], timeout = _TIMEOUT_SECONDS)
    if digest.return_code != 0:
        fail("bun_checkout: cannot hash the pinned install: " + digest.stderr)
    layout = rctx.execute(
        ["bash", rctx.path(rctx.attr.tool), "layout", str(root)] + members,
        timeout = _TIMEOUT_SECONDS,
    )
    if layout.return_code != 0:
        fail("bun_checkout: cannot read the pinned install's layout: " + layout.stderr)
    stores = {}
    for line in layout.stdout.splitlines():
        fields = line.split("\t")
        if len(fields) != 3 or fields[1] not in ("member", "tree", "file", "link"):
            fail("bun_checkout: a layout line of no known form: %r" % line)
        stores.setdefault(fields[0], {"member": [], "tree": [], "file": [], "link": []})[fields[1]].append(fields[2])
    rctx.file("install.sha256", digest.stdout.split(" ")[0] + "\n", executable = False)
    rctx.file("workspaces.txt", "\n".join(workspaces) + "\n", executable = False)
    build = """load("@@//bazel/bun:store.bzl", "bun_store")

package(default_visibility = ["//visibility:public"])

exports_files(["install.tar"])

filegroup(
    name = "install",
    srcs = ["install.tar"],
    data = ["install.sha256", "members.txt", "workspaces.txt"],
)
"""
    for workspace, paths in stores.items():
        prefix = "" if workspace == "." else workspace + "/"
        rctx.file(prefix + "members.txt", "\n".join(paths["member"]) + "\n", executable = False)
        rctx.file(prefix + "names.txt", "".join([name + "\n" for name in sorted({
            ("/".join(path.split("/")[:3]) if path.startswith("node_modules/.bun/") else path): None
            for path in paths["tree"] + paths["file"] + paths["link"]
        })]), executable = False)
        build += """
exports_files([%r, %r])

bun_store(
    name = %r,
    archive = "install.tar",
    files = %r,
    links = %r,
    trees = %r,
    remote_cache = %r,
)
""" % (prefix + "members.txt", prefix + "names.txt", prefix + "store", paths["file"], paths["link"], paths["tree"], rctx.attr.remote_cache_store)
    rctx.file("BUILD.bazel", build)

bun_checkout = repository_rule(
    implementation = _bun_checkout_impl,
    attrs = {
        "install": attr.label(default = "@bun_deps//:package.json", allow_single_file = True),
        "remote_cache_store": attr.bool(default = True),
        "tool": attr.label(default = "//bazel/tools:bun-checkout.sh", allow_single_file = True),
    },
    doc = """An existing Bun install as a deterministic archive and declared Bazel outputs.

store holds the whole install, and <workspace>/store the packages that one workspace, those below it
and the root declare, with all they depend on.""",
)
