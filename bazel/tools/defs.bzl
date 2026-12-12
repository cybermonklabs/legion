"""Explicit tools for a test, activated by its suite or native runner.

A caller adds tool_attributes(names).data and .env to its target; the Go test
macros also accept tools = names. Suites use --run_under=//bazel/tools:with_tools;
checkout harnesses and service-wrapped Bun runners use --with-declared-tools.
The wrapper is never global. Tool packages and the complete SDK are runfiles.
Host runtime bytes are keyed by
LEGION_RUNNER_TOOLS and the PostgreSQL repository's resolved-library manifest.
bun_checkout also holds //:bun_install_inputs and its publisher, //bazel/tools:bun-checkout.sh,
which with-tools.sh runs before the test and `bazel run //bazel/tools:publish_bun_checkout` runs
from a workflow step. The go tool also holds //:go_work, the workspace and module files its go reads.
"""

TOOLS = {
    "bun": struct(path = ["@bun//:bun"]),
    "bun_checkout": struct(
        files = {
            "LEGION_BUN_CHECKOUT_INSTALL": "@bun_checkout//:install",
            "LEGION_BUN_CHECKOUT_TOOL": "//bazel/tools:bun-checkout.sh",
        },
        data = ["//:bun_install_inputs"],
    ),
    "checkout_state": struct(files = {
        "LEGION_CHECKOUT_STATE_TOOL": "//tools/bazelci/cmd/runtime-inputs:runtime-inputs",
    }),
    "go": struct(path = ["//bazel/tools:go"], data = ["//:go_work"]),
    "go_workspace": struct(
        path = ["//bazel/tools:go"],
        dirs = {"LEGION_GO_WORKSPACE_PROXY": "@go_workspace_proxy//:proxy"},
        data = ["//:go_work"],
    ),
    "omp_release": struct(dirs = {"LEGION_OMP_RELEASES": "@omp_release//:releases"}),
    "postgresql": struct(path = ["@postgresql//:psql"], dirs = {"PGBIN": "@postgresql//:psql"}),
}

def tool_attributes(tools):
    """Returns the data and env to merge into a target that runs the named tools."""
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

def without_tool_env(env):
    """Returns a copy of env without the variables written by tool_attributes."""
    cleaned = dict(env)
    variables = [v for v in cleaned.get("LEGION_TOOL_FILES", "").split(" ") + cleaned.get("LEGION_TOOL_DIRS", "").split(" ") if v]
    for variable in variables + ["LEGION_TOOL_PATH", "LEGION_TOOL_FILES", "LEGION_TOOL_DIRS"]:
        cleaned.pop(variable, None)
    return cleaned

def with_tool_env(env, declared):
    """Returns a copy of env updated with declared.env."""
    merged = dict(env)
    merged.update(declared.env)
    return merged

def _go_sdk_tool_impl(ctx):
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    files = depset([sdk.go, sdk.root_file, sdk.package_list], transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers])
    return [DefaultInfo(files = depset([sdk.go]), runfiles = ctx.runfiles(transitive_files = files))]

go_sdk_tool = rule(
    implementation = _go_sdk_tool_impl,
    toolchains = ["@rules_go//go:toolchain"],
    doc = "The go command and complete SDK selected by go.work, as test runfiles.",
)
