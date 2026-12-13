"""Pinned CI tool executables and the existing Bun install as declared runfiles."""

load("//bazel:ci_tools.bzl", "ci_tools_extract")

def _ci_tool_impl(rctx):
    arch = {
        "aarch64": "arm64",
        "amd64": "amd64",
        "arm64": "arm64",
        "x86_64": "amd64",
    }.get(rctx.os.arch, rctx.os.arch)
    platform = "%s_%s" % (rctx.os.name, arch)
    row = rctx.attr.rows.get(platform)
    if row == None:
        fail("ci_tool: no manifest row for %s; supported platforms: %s" % (platform, ", ".join(sorted(rctx.attr.rows.keys()))))
    ci_tools_extract(
        rctx,
        row,
        "exports_files([%r])\n" % rctx.attr.executable,
        strip_top_directory = rctx.attr.strip_top_directory,
    )

ci_tool = repository_rule(
    implementation = _ci_tool_impl,
    attrs = {
        "ci_tools": attr.label(allow_single_file = True, mandatory = True),
        "executable": attr.string(mandatory = True),
        "rows": attr.string_dict(mandatory = True, doc = "Manifest row names by <os>_<arch>, with amd64 and arm64 architecture names."),
        "strip_top_directory": attr.bool(default = True),
    },
    doc = "A host executable from the shared CI manifest and archive downloader.",
)

def _bun_checkout_impl(rctx):
    # @bun_deps already performs the frozen, script-free install. Its package.json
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
    rctx.file("install.sha256", digest.stdout.split(" ")[0] + "\n", executable = False)
    rctx.file("members.txt", "\n".join(members) + "\n", executable = False)
    rctx.file("workspaces.txt", "\n".join(workspaces) + "\n", executable = False)
    rctx.file("BUILD.bazel", """package(default_visibility = ["//visibility:public"])
exports_files(["install.tar"])
filegroup(
    name = "install",
    srcs = ["install.tar"],
    data = ["install.sha256", "members.txt", "workspaces.txt"],
)
""")

bun_checkout = repository_rule(
    implementation = _bun_checkout_impl,
    attrs = {
        "install": attr.label(default = "@bun_deps//:package.json", allow_single_file = True),
        "tool": attr.label(default = "//bazel/tools:bun-checkout.sh", allow_single_file = True),
    },
    doc = "The complete existing Bun install, with deterministic archive metadata.",
)
