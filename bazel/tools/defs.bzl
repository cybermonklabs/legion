"""Explicit native tools for the shell, Go and Bun test macros.

TOOLS names the bindings available to a target's `tools` list. tool_attributes adds their bytes
to data and their runfiles paths to env. //bazel/tools:with_tools makes those paths absolute before
the test starts:
- LEGION_TOOL_PATH: executables whose directories go first on PATH, in the listed order;
- LEGION_TOOL_FILES: variables holding an executable's runfiles path, made absolute;
- LEGION_TOOL_DIRS: variables holding a file's runfiles path, changed to its absolute directory.
A target's env wins over a --test_env of the same name. The go binding sets GOROOT to its
declared SDK root; callers that bind no tools keep their inherited environment.
"""

# Each tool: `path`, the executables first on PATH; `files` and `dirs`, the variables above.
TOOLS = {
    "go": struct(
        path = ["//bazel/tools:go"],
        dirs = {"GOROOT": "//bazel/tools:go_root"},
    ),
}

def tool_attributes(tools):
    """The data and the env of a target that runs tools.

    Args:
      tools: names of TOOLS.

    Returns:
      struct(data, env): the labels to add to the target's data, and the variables to add to its
      env, which hold runfiles paths that //bazel/tools:with_tools makes absolute.
    """
    data = []
    path = []
    files = {}
    dirs = {}
    for name in tools:
        tool = TOOLS.get(name)
        if tool == None:
            fail("no tool %s: bazel/tools/defs.bzl's TOOLS names %s" % (name, ", ".join(sorted(TOOLS.keys()))))
        path.extend(getattr(tool, "path", []))
        files.update(getattr(tool, "files", {}))
        dirs.update(getattr(tool, "dirs", {}))
    env = {}
    if path:
        env["LEGION_TOOL_PATH"] = " ".join(["$(rlocationpaths %s)" % label for label in path])
    for variable, label in files.items():
        env[variable] = "$(rlocationpath %s)" % label
    if files:
        env["LEGION_TOOL_FILES"] = " ".join(sorted(files.keys()))
    for variable, label in dirs.items():
        env[variable] = "$(rlocationpath %s)" % label
    if dirs:
        env["LEGION_TOOL_DIRS"] = " ".join(sorted(dirs.keys()))
    for label in path + files.values() + dirs.values():
        if label not in data:
            data.append(label)
    return struct(data = data, env = env)

def _go_sdk_tool_impl(ctx):
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    files = depset([sdk.go, sdk.root_file, sdk.package_list], transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers])
    return [
        DefaultInfo(files = depset([sdk.go]), runfiles = ctx.runfiles(transitive_files = files)),
        OutputGroupInfo(root_file = depset([sdk.root_file])),
    ]

go_sdk_tool = rule(
    implementation = _go_sdk_tool_impl,
    toolchains = ["@rules_go//go:toolchain"],
    doc = "The go command of the Go SDK Bazel fetched for go.work's go line, with gofmt beside it, and the SDK's files in its runfiles.",
)
