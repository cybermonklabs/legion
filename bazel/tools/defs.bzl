"""Explicit tools for a test: with_tools_test(name, test, tools).

with_tools_test makes the test `name`, an sh_test that runs with-tools.sh: the script resolves the
runfiles of the named tools (tool_attributes), then execs `test`, the wrapped test's executable,
with this target's args. The Go test macros, the shell harness_test and step_test macros and
go_vet_darwin take tools = names and make the wrapper for the caller, around the test
`<name>_inner`, tagged INNER_TAGS. Tool packages and the complete SDK are runfiles. A runner
image's own utilities are not pinned: their bytes and resolved libraries are keyed by
LEGION_RUNNER_TOOLS, and each Debian package repository's host libraries by its resolved-library
manifest.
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

load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/sh:tags.bzl", "test_tags")

# The tags of the test a with_tools_test runs, which each macro that takes tools declares as
# `<name>_inner`: manual, so no wildcard runs it alone, and ci-inner, which marks a wrapper's test
# that only the wrapper runs.
INNER_TAGS = [
    "ci-inner",
    "manual",
]

# The attributes of how a test runs, which the with_tools_test of a target that names tools takes.
# The wrapped test keeps them as well, so `bazel test` of it alone runs as the target does without
# tools. Bazel passes a target's args to that target's executable only, so the wrapped test runs
# with the wrapper's args, given once.
RUN_ATTRS = ["args", "env", "env_inherit", "flaky", "shard_count", "size", "timeout", "visibility"]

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

def with_tools_test(name, test, tools, data = [], env = {}, tags = [], cacheable = False, **kwargs):
    """The test name: an sh_test that runs with-tools.sh, which resolves the tools' runfiles and
    execs test, the label of the wrapped test, with this target's args (Bazel passes a target's
    args to its own executable only, so the wrapped test gets them once, from here).

    The wrapped test is this target's data, so its runfiles, its data among them, are this
    target's; its own env and args are not read. data holds the labels this target's env and args
    name, since $(rlocationpath) and $(location) expand only a target's own prerequisites. env,
    tags and kwargs (size, timeout, flaky, shard_count, args, env_inherit, visibility) are this
    target's, with tags through test_tags."""
    if not tools:
        fail("with_tools_test %s: no tools; make the test %s the target" % (name, test))
    declared = tool_attributes(tools)
    test_env = dict(env)
    test_env.update(declared.env)
    test_env["LEGION_WRAPPED_TEST"] = "$(rlocationpath %s)" % test
    sh_test(
        name = name,
        srcs = [Label("//bazel/tools:with-tools.sh")],
        data = merge_data(merge_data([test], data), declared.data),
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
