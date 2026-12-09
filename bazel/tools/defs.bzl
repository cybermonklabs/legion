"""The tools a test runs, and how a target holds one.

TOOLS names each tool a test of this repository runs that the runner image does not carry, and
what a target that runs it holds: a ci_tool, deb_package or playwright_chromium repository of
MODULE.bazel (bazel/tools/repositories.bzl, bazel/deb, bazel/playwright), the Go SDK Bazel
fetched for go.work (go_sdk_tool below), or a binary this repository builds (bazel-cache and
the Envoy stack's natsd and listener). The macros of bazel/go, bazel/sh and bazel/bun take a
`tools` list and add tool_attributes' data and env to the target, so the tool's bytes are inputs of
the target and a raise of its pin reaches every test that runs it. The env holds runfiles paths,
which //bazel/tools:with_tools, the run-under command of every test (.bazelrc), makes absolute
before the test starts:
- LEGION_TOOL_PATH: the executables whose directories go first on PATH, in this order, so the test
  and every program it starts that looks a tool up by name runs the pinned one (the targets that
  call skipWithout of packages/test-fixtures among them);
- each variable of a tool's `files` (LEGION_TEST_OMP, LEGION_TEST_CLAUDE, LEGION_TEST_UV,
  LEGION_TEST_ZSH): the absolute path of the executable, listed in LEGION_TOOL_FILES;
- each variable of a tool's `dirs` (PGBIN, QUINT_HOME, PLAYWRIGHT_BROWSERS_PATH,
  LEGION_ENVOY_STACK_BIN): the absolute path of the directory that holds the file it names,
  listed in LEGION_TOOL_DIRS;
- LEGION_BUN_CHECKOUT_INSTALL, of the tool `bun_checkout`, for a target that runs in the checkout
  on its node_modules (a step_test, a harness_test or a bun_test with checkout): with_tools places
  the install of @bun_deps (bazel/bun/repositories.bzl) in the checkout where the checkout has
  none, as bazel/bun/runner.sh places it in its copy, so no job installs the workspace's packages.
  The tool also holds the lock, Bun version, patches, SDK tarballs and projected root/workspace
  fields through bazel/bun/inputs.bzl, just as the Bun runner does.
  Its LEGION_RENAME_ONLY executable publishes complete workspace installs before the root,
  without a cross-mount copy fallback.
A target's env wins over a --test_env of the same name, so .bazelrc passes none of these.

go_tools gives a go_test that names no `tools` the tools of its module's tests.
"""

load("//bazel/bun:inputs.bzl", "bun_install_inputs")

# Each tool: `path`, the executables first on PATH; `files` and `dirs`, the variables above.
TOOLS = {
    "bazel_cache": struct(files = {"BAZEL_CACHE": "//tools/bazelci/cmd/bazel-cache"}),
    "bazel_pins": struct(files = {"BAZEL_PINS": "//tools/bazelci/cmd/bazel-pins"}),
    "bazel_remote": struct(files = {"BAZEL_REMOTE_BIN": "@bazel_remote//:bazel-remote"}),
    "bazel_shards": struct(files = {"LEGION_TEST_BAZEL_SHARDS": "//tools/bazelci/cmd/bazel-shards"}),
    "browser_inputs": struct(
        files = {
            "BROWSER_INPUTS": "//tools/bazelci/cmd/browser-inputs",
            "BROWSER_PGDG_KEY": "@browser_pgdg_key//:key",
        },
        dirs = {"BROWSER_DEB_ARCHIVES_ROOT": "@browser_deb_archives//:root"},
    ),
    "browser_inputs_binary": struct(files = {"BROWSER_INPUTS": "//tools/bazelci/cmd/browser-inputs"}),
    "bun": struct(path = ["@bun//:bun"]),
    "bun_checkout": struct(files = {
        "LEGION_BUN_CHECKOUT_INSTALL": "@bun_deps//:install_fields.json",
        "LEGION_RENAME_ONLY": "//tools/cmd/rename-only",
    }),
    "changie": struct(path = ["@changie//:changie"]),
    "chromium": struct(dirs = {"PLAYWRIGHT_BROWSERS_PATH": "@playwright_chromium//:browsers"}),
    "claude": struct(files = {"LEGION_TEST_CLAUDE": "@claude_code//:claude"}),
    "crane": struct(path = ["@crane//:crane"]),
    "envoy_stack": struct(dirs = {"LEGION_ENVOY_STACK_BIN": "//packages/envoy:envoy_stack_bin"}),
    "gh": struct(path = ["@gh//:gh"]),
    "go": struct(path = ["//bazel/tools:go"]),
    "helm": struct(path = ["@helm//:helm"]),
    "jj": struct(path = ["@jj//:jj"]),
    "lean": struct(path = ["@lean_toolchain//:lake"]),
    "legion_carry": struct(files = {"LEGION_CARRY_BIN": "//tools/moves/cmd/legion-carry"}),
    "node": struct(path = ["@node//:node"]),
    "omp": struct(files = {"LEGION_TEST_OMP": "@omp//:omp"}),
    "patch": struct(path = ["@patch//:patch"]),
    "pgvector_textsearch_inputs_amd64": struct(
        files = {
            "BROWSER_INPUTS": "//tools/bazelci/cmd/browser-inputs",
            "BROWSER_PGDG_KEY": "@browser_pgdg_key//:key",
        },
        dirs = {"BROWSER_DEB_ARCHIVES_ROOT": "@pgvector_textsearch_deb_archives_amd64//:root"},
    ),
    "pgvector_textsearch_inputs_arm64": struct(
        files = {
            "BROWSER_INPUTS": "//tools/bazelci/cmd/browser-inputs",
            "BROWSER_PGDG_KEY": "@browser_pgdg_key//:key",
        },
        dirs = {"BROWSER_DEB_ARCHIVES_ROOT": "@pgvector_textsearch_deb_archives_arm64//:root"},
    ),
    "postgresql": struct(path = ["@postgresql//:psql"], dirs = {"PGBIN": "@postgresql//:psql"}),
    "pulumi": struct(path = ["@pulumi//:pulumi"], files = {"ENVOY_INFRA_DOCKER_PLUGIN": "@pulumi_docker//:tarball"}),
    "quint": struct(path = ["@quint//:quint"], dirs = {"QUINT_HOME": "@quint_evaluator//:root"}),
    "shellcheck": struct(path = ["@shellcheck//:shellcheck"]),
    "tmux": struct(path = ["@tmux//:tmux"]),
    "uv": struct(files = {"LEGION_TEST_UV": "@uv//:uv"}),
    "zsh": struct(path = ["@zsh//:zsh"], files = {"LEGION_TEST_ZSH": "@zsh//:zsh"}),
}

# The tools every go_test of a tree holds unless it names its own: the daemon's tests drive the
# real gh, jj and tmux of the worker image, and run its Oh My Pi and uv (internal/testbin), and
# legion-carry's tests run jj checkouts and its specifier pass's TypeScript parser in Bun
# (tools/moves/internal/testrepo's RequireJJ and RequireBun, tools/moves/internal/tsbridge), and
# on GitHub Actions fail rather than skip without either.
_GO_TOOLS = {
    "packages/daemon": ["gh", "jj", "omp", "tmux", "uv"],
    "tools/moves": ["bun", "jj"],
}

def go_tools(package):
    """The tools of the go_tests of package that name none: its tree's, else none."""
    for prefix, tools in _GO_TOOLS.items():
        if package == prefix or package.startswith(prefix + "/"):
            return tools
    return []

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
        if name == "bun_checkout":
            data.extend(bun_install_inputs(native.package_name()))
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
    data.extend(path + files.values() + dirs.values())
    return struct(data = {native.package_relative_label(label): label for label in data}.values(), env = env)

def _go_sdk_tool_impl(ctx):
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    files = depset([sdk.go, sdk.root_file, sdk.package_list], transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers])
    return [DefaultInfo(files = depset([sdk.go]), runfiles = ctx.runfiles(transitive_files = files))]

go_sdk_tool = rule(
    implementation = _go_sdk_tool_impl,
    toolchains = ["@rules_go//go:toolchain"],
    doc = "The go command of the Go SDK Bazel fetched for go.work's go line, with gofmt beside it, and the SDK's files in its runfiles.",
)
