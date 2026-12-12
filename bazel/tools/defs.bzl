"""Explicit tools for a test, paired with --run_under=//bazel/tools:with_tools.

A caller adds tool_attributes(names).data and .env to its target; the Go test
macros, the shell harness_test and step_test macros and go_vet_darwin also accept
tools = names. The wrapper is never a global flag. Tool packages and the complete
SDK are runfiles. A runner image's own utilities are not pinned: their bytes and
resolved libraries are keyed by LEGION_RUNNER_TOOLS, and each Debian package
repository's host libraries by its resolved-library manifest.
bun_checkout also holds //:bun_install_inputs and its publisher, //bazel/tools:bun-checkout.sh,
which with-tools.sh runs before the test and `bazel run //bazel/tools:publish_bun_checkout` runs
from a workflow step. The go tool also holds //:go_work, the workspace and module files its go
reads. go_modules is @go_module_proxy's offline Go module closure, which
with-tools.sh makes the go command's only module source, with a module cache of the test's own,
and a build cache of its own too unless the target's env sets LEGION_GO_BUILD_CACHE=job, which
keeps the job's GOCACHE and builds under -trimpath. helm and jj are rows of .github/ci-tools.yaml
(bazel/ci_tools.bzl's ci_tool); curl, jq and util_linux are packages of
bazel/deb/packages.lock.json; carry_typescript is the Bun cache of tools/moves/internal/tsbridge's
TypeScript, which BUN_INSTALL_CACHE_DIR names.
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
    "carry_typescript": struct(
        dirs = {"BUN_INSTALL_CACHE_DIR": "@carry_typescript//:cache/.root"},
        data = ["@carry_typescript//:cache"],
    ),
    "curl": struct(path = ["@curl//:curl"]),
    "go": struct(path = ["//bazel/tools:go"], data = ["//:go_work"]),
    "go_modules": struct(
        files = {"LEGION_GO_MODULE_PROXY": "@go_module_proxy//:proxy.root"},
        data = ["@go_module_proxy//:proxy"],
    ),
    "helm": struct(path = ["@helm//:helm"]),
    "jj": struct(path = ["@jj//:jj"]),
    "jq": struct(path = ["@jq//:jq"]),
    "postgresql": struct(path = ["@postgresql//:psql"], dirs = {"PGBIN": "@postgresql//:psql"}),
    "util_linux": struct(path = ["@util_linux//:flock", "@util_linux//:setsid"]),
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
