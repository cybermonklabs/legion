"""A lint test and its explicit baseline rewrite, using the same declared inputs."""

load("@bazel_skylib//lib:shell.bzl", "shell")
load("@rules_shell//shell:sh_binary.bzl", "sh_binary")
load("//bazel:shellcheck.bzl", "shellcheck_results")
load("//bazel:tree_files.bzl", "tree_files")
load("//bazel/tools:defs.bzl", "merge_data", "tool_attributes", "with_tools_test")

_RUNNER = "//bazel/lint:run-tool.sh"
_UPDATE = "//bazel/lint:update.sh"
_WITH_TOOLS = "//bazel/tools:with-tools.sh"
_CLI = "//tools/lintbaseline/cmd/lint-baseline"
_TREE = "//:tree"
_ATTRIBUTES = "//bazel/lint:gitattributes"
_INVENTORY = "//bazel/lint:tracked_paths"

# A graph-side superset, not a Git attribute parser. The path inventory lets
# Git verify that the content subset does not omit any file of the named class.
_CLASS_FILES = {
    "javascript": {"name_suffixes": [".js", ".jsx", ".mjs", ".cjs"]},
    "markdown": {"name_suffixes": [".md", ".mdx"]},
    "shell": {
        "directories": ["packages/daemon/docker"],
        "name_suffixes": [".sh", ".bash"],
        "parent_names": ["bin"],
        "paths": [
            "docs/site/media/broker/agent/bashrc",
            "packages/envoy/scripts/airlock/credential-helper",
            "packages/envoy/scripts/scrub-github-fixture",
            "packages/envoy/scripts/with-envoy-secrets",
        ],
    },
    "sql": {"name_suffixes": [".sql"]},
    "typescript": {"name_suffixes": [".ts", ".tsx", ".mts", ".cts"]},
    "yaml": {
        "name_suffixes": [".yaml", ".yml"],
        "paths": ["packages/daemon/docker/kubectl/in-cluster.kubeconfig"],
    },
}


def _lint_tracked_paths_impl(ctx):
    output = ctx.actions.declare_file(ctx.label.name + ".json")
    paths = [f.short_path for f in ctx.files.tree if f.is_source and not f.owner.workspace_name]
    ctx.actions.write(output, json.encode(sorted(paths)))
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]


lint_tracked_paths = rule(
    implementation = _lint_tracked_paths_impl,
    attrs = {"tree": attr.label(allow_files = True, mandatory = True)},
)


def _runfile(label):
    return "$(rlocationpath %s)" % label


def lint_baseline_test(name, tool, baseline, flags = "flags.txt", files_class = None, per_file = False, stage = False, config = None, module = None, packages = [], exclude = [], program = None, tools = [], data = [], forbid_level = None, tags = [], timeout = "moderate", size = None):
    """Run one linter against its list; `bazel run //<package>:<name>.update` rewrites it."""
    tools = list(tools)
    tree_tools = [t for t in tools if t in ["source_tree", "source_tree_git"]]
    if len(tree_tools) > 1 or (files_class != None and tree_tools == ["source_tree"]):
        fail("%s: files_class requires a Git source tree; name only one source tree tool" % name)
    if not tree_tools:
        tools.append("source_tree_git" if files_class != None else "source_tree")
    if module != None and "go" not in tools:
        tools.append("go")
    if (module != None or program != None or files_class != None) and "jq" not in tools:
        tools.append("jq")

    args = ["--tool", tool, "--flags", _runfile(flags), "--cli", _runfile(_CLI)]
    inputs = merge_data(data, [_CLI, flags] + ([config] if config != None else []))
    if files_class != None:
        args += ["--files-class", files_class, "--tracked", _runfile(_INVENTORY)]
        inputs = merge_data(inputs, [_ATTRIBUTES, _INVENTORY])
        if files_class in _CLASS_FILES:
            content = name + "_class_files"
            tree_files(name = content, srcs = [_TREE], **_CLASS_FILES[files_class])
            inputs = [label for label in inputs if native.package_relative_label(label) != Label(_TREE)] + [":" + content]
    if per_file:
        if tool != "shellcheck" or files_class != "shell" or stage:
            fail("%s: per_file requires ShellCheck over the shell class without staging" % name)
        reports = name + "_reports"
        # Only explicitly supplied data is eligible for -x. A target with no
        # sourced inputs keys each action on its file alone.
        extra = [label for label in data if native.package_relative_label(label) != Label(_TREE)]
        sources = None
        if extra:
            sources = ":" + name + "_sourced_files"
            native.filegroup(name = name + "_sourced_files", srcs = extra)
        shellcheck_results(name = reports, srcs = [":" + content], tree = _TREE, flags = flags, sources = sources)
        args += ["--per-file", "--results", "/".join([p for p in ["_main", native.package_name(), reports] if p])]
        inputs = merge_data(inputs, [":" + reports])
        tools = [t for t in tools if t != "shellcheck"]
    if stage:
        args.append("--stage")
    if config != None:
        args += ["--config", _runfile(config)]
    if module != None:
        args += ["--module", module]
    for p in packages:
        args += ["--package", p]
    for p in exclude:
        args += ["--exclude", p]
    if program != None:
        args += ["--program", program]
    update_name = name + ".update"
    with_tools_test(
        name = name,
        test = _RUNNER,
        tools = tools,
        args = args + ["--mode", "check", "--baseline", _runfile(baseline)] + (["--forbid-level", forbid_level] if forbid_level != None else []),
        data = merge_data(inputs, [baseline]),
        env = {"LINT_BASELINE_UPDATE_COMMAND": "bazel run //%s:%s" % (native.package_name(), update_name)},
        tags = ["block-network"] + tags,
        timeout = timeout,
        size = size,
    )

    # Use the same tool resolver and materialized inputs as the test. Only the
    # output baseline is a path in the developer's workspace.
    baseline_label = native.package_relative_label(baseline)
    baseline_path = (baseline_label.package + "/" if baseline_label.package else "") + baseline_label.name
    declared = tool_attributes(tools)
    sh_binary(
        name = update_name,
        srcs = [_UPDATE],
        args = [_runfile(_WITH_TOOLS), "LEGION_WRAPPED_TEST=" + _runfile(_RUNNER)] + [
            shell.quote(k + "=" + v) for k, v in sorted(declared.env.items())
        ] + ["--"] + args + ["--mode", "update", "--update-path", baseline_path],
        data = merge_data(inputs, [_WITH_TOOLS, _RUNNER] + declared.data),
        tags = ["manual"],
    )
