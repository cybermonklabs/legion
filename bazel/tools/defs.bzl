"""Explicit tools for a test: with_tools_test(name, test, tools).

with_tools_test makes the test `name`, an sh_test that runs with-tools.sh: the script resolves the
runfiles of the named tools (tool_attributes), then execs `test`, the wrapped test's executable,
with this target's args. The Go and Bun test macros take tools = names and make the wrapper for
the caller. Tool packages and the complete SDK are runfiles. Host runtime bytes are keyed by
LEGION_RUNNER_TOOLS and the PostgreSQL repository's resolved-library manifest.
bun_checkout also holds //:bun_install_inputs and its publisher, //bazel/tools:bun-checkout.sh,
which with-tools.sh runs before the test and `bazel run //bazel/tools:publish_bun_checkout` runs
from a workflow step. The go tool also holds //:go_work, the workspace and module files its go reads.
shfmt_proxy holds the two recorded trees of the shfmt install (@shfmt_proxy and @shfmt_sumdb,
repositories.bzl's go_module_proxy) and proxy-replay; with-tools.sh then starts one replay of each
tree, runs the test as its own child in place of the exec while they serve it, and fails it when
either replay was asked for a path its record lacks.
"""

load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/sh:defs.bzl", "test_tags")

TOOLS = {
    "bun": struct(path = ["@bun//:bun"]),
    "bun_checkout": struct(
        files = {
            "LEGION_BUN_CHECKOUT_INSTALL": "@bun_checkout//:install",
            "LEGION_BUN_CHECKOUT_TOOL": "//bazel/tools:bun-checkout.sh",
        },
        data = ["//:bun_install_inputs"],
    ),
    "go": struct(path = ["//bazel/tools:go"], data = ["//:go_work"]),
    "postgresql": struct(path = ["@postgresql//:psql"], dirs = {"PGBIN": "@postgresql//:psql"}),
    "shfmt_proxy": struct(
        files = {
            "LEGION_PROXY_REPLAY": "//tools/proxyreplay/cmd/proxy-replay:proxy-replay",
            "LEGION_SHFMT_PROXY_RECORD": "@shfmt_proxy//:record.json",
            "LEGION_SHFMT_SUMDB_RECORD": "@shfmt_sumdb//:record.json",
        },
        data = ["@shfmt_proxy//:tree", "@shfmt_sumdb//:tree"],
    ),
}

def tool_attributes(tools):
    """Returns the data and env with which with-tools.sh runs the named tools."""
    data = []
    path = []
    files = {}
    dirs = {}
    for name in tools:
        tool = TOOLS.get(name)
        if tool == None:
            fail("no tool %s: choose from %s" % (name, ", ".join(sorted(TOOLS.keys()))))
        path.extend(getattr(tool, "path", []))
        files.update(getattr(tool, "files", {}))
        dirs.update(getattr(tool, "dirs", {}))
        data.extend(getattr(tool, "data", []))
    env = {}
    if path:
        env["LEGION_TOOL_PATH"] = " ".join(["$(rlocationpath %s)" % label for label in path])
    for variable, label in files.items():
        env[variable] = "$(rlocationpath %s)" % label
    if files:
        env["LEGION_TOOL_FILES"] = " ".join(sorted(files.keys()))
    for variable, label in dirs.items():
        env[variable] = "$(rlocationpath %s)" % label
    if dirs:
        env["LEGION_TOOL_DIRS"] = " ".join(sorted(dirs.keys()))
    data.extend(path + files.values() + dirs.values())
    return struct(data = {native.package_relative_label(label): label for label in data}.values(), env = env)

def merge_data(data, extra):
    """Returns data plus labels from extra not already present, keyed by canonical label."""
    seen = {native.package_relative_label(label): True for label in data}
    merged = list(data)
    for label in extra:
        key = native.package_relative_label(label)
        if key not in seen:
            seen[key] = True
            merged.append(label)
    return merged

def with_tools_test(name, test, tools, env = {}, tags = [], cacheable = False, data = [], **kwargs):
    """The test name: an sh_test that runs with-tools.sh, which resolves the tools' runfiles and
    execs test, the label of the wrapped test, with this target's args (Bazel passes a target's
    args to its own executable only, so the wrapped test gets them once, from here); with
    shfmt_proxy, it runs test as its child while the two replays serve it.

    The wrapped test is this target's data, so its runfiles, its data among them, are this
    target's; its own env and args are not read. data adds files the wrapped executable reads
    that its own runfiles lack (a script that bazel/sh:checkout.sh or the Bun runner runs). env,
    tags and kwargs (size, timeout, flaky, shard_count, args, env_inherit, target_compatible_with,
    visibility) are this target's, with tags through test_tags."""
    if not tools:
        fail("with_tools_test %s: no tools; make the test %s the target" % (name, test))
    declared = tool_attributes(tools)
    test_env = dict(env)
    test_env.update(declared.env)
    test_env["LEGION_WRAPPED_TEST"] = "$(rlocationpath %s)" % test
    sh_test(
        name = name,
        srcs = [Label("//bazel/tools:with-tools.sh")],
        data = merge_data([test] + data, declared.data),
        env = test_env,
        tags = test_tags(tags, cacheable = cacheable),
        **kwargs
    )

def _go_sdk_tool_impl(ctx):
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    files = depset([sdk.go, sdk.root_file, sdk.package_list], transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers])
    return [DefaultInfo(files = depset([sdk.go]), runfiles = ctx.runfiles(transitive_files = files))]

go_sdk_tool = rule(
    implementation = _go_sdk_tool_impl,
    toolchains = ["@rules_go//go:toolchain"],
    doc = "The go command and complete SDK selected by go.work, as test runfiles.",
)
