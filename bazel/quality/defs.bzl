"""Native standard-tool checks over explicit committed input projections.

QualityCheckInfo is binding evidence for graph consumers. It does not select
checks. The CI catalog remains the only check inventory.
"""

load("@platforms//host:constraints.bzl", "HOST_CONSTRAINTS")
load("//bazel/tools:defs.bzl", "tool_attributes")

def _host_platform():
    """Normalize Bazel's detected host constraints to the checker's OS/CPU spelling."""
    host = {Label(constraint).package: Label(constraint).name for constraint in HOST_CONSTRAINTS}
    os = {"linux": "linux", "osx": "darwin"}.get(host.get("os"))
    cpu = {"x86_64": "amd64", "aarch64": "arm64"}.get(host.get("cpu"))
    if not os or not cpu:
        fail("native quality checks require Linux or macOS on amd64 or arm64; Bazel detected %s" % HOST_CONSTRAINTS)
    return os + "-" + cpu

QualityCheckInfo = provider(fields = {
    "schema": "Metadata schema version.",
    "check": "Payload identity, not a membership marker.",
    "projection": "Declared input projection label.",
    "comparison": "B for census, S for ShellCheck.",
    "missing_comparison": "fallback_class_set, incomplete or not_applicable.",
    "tools": "Actual configured executable labels, files, resolution and runtime closure.",
    "command": "Configured native adapter executable and exact arguments.",
    "tool_commands": "Standard-tool argv arrays and the per-file projection field, when applicable.",
    "environment": "Checker fixed variables, declared PATH source and private directories. No inheritance.",
    "action_environment": "Native action environment, without default shell environment.",
    "platform": "Required OS/CPU of the checker and its adapter.",
    "inputs": "Complete declared file depset.",
})

def _runfile(file):
    path = file.short_path
    return path[3:] if path.startswith("../") else "_main/" + path

def _input_path(file):
    path = file.short_path
    return path.split("/", 2)[2] if path.startswith("../") else path

def _quality_check_impl(ctx):
    executable = ctx.actions.declare_file(ctx.label.name)
    ctx.actions.symlink(output = executable, target_file = ctx.executable.runner, is_executable = True)
    spec = ctx.actions.declare_file(ctx.label.name + ".spec.json")
    inputs = {_input_path(file): file.path for file in ctx.files.inputs}
    projection = {"census": "census.json", "shellcheck": "shellcheck.json", "census_policy": ""}[ctx.attr.check]
    commands = [[ctx.file.tool.path, "verify", "--policy", "policy", "--data", ctx.file.fixtures.path]] if ctx.file.fixtures else []
    if ctx.attr.check == "census":
        commands.append([ctx.file.tool.path, "test", "--parser", "json", "--policy", "policy", "--data", "census-markdown.json", projection])
    elif ctx.attr.check == "shellcheck":
        commands = [[ctx.file.tool.path, "--norc", "--severity=error", "--format=gcc", "--"]]
    ctx.actions.write(spec, json.encode_indent({
        "schema": 1,
        "check": ctx.attr.check,
        "projection": projection,
        "tool": ctx.file.tool.path,
        "resolution": ctx.file.resolution.path,
        "platform": ctx.attr.platform,
        "files": inputs,
        "policy": [file.path for file in ctx.files.policy],
        "fixtures": ctx.file.fixtures.path if ctx.file.fixtures else "",
    }, indent = "  ") + "\n")
    runfiles = ctx.runfiles(files = [spec] + ctx.files.inputs + ctx.files.policy + ctx.files.fixtures + ctx.files.resolution + ctx.files.runtime)
    for target in [ctx.attr.runner, ctx.attr.tool] + ctx.attr.runtime:
        runfiles = runfiles.merge(target[DefaultInfo].default_runfiles)
    runfiles = runfiles.merge(ctx.runfiles(files = [ctx.file.tool]))
    files = depset([spec, ctx.executable.runner, ctx.file.tool] + ctx.files.inputs + ctx.files.policy + ctx.files.fixtures + ctx.files.resolution + ctx.files.runtime, transitive = [runfiles.files])
    environment = struct(
        fixed = {"LANG": "C", "LC_ALL": "C", "NO_COLOR": "1"},
        path_from = ctx.file.tool,
        private = ["HOME", "TMPDIR"],
        inherit = [],
    )
    result = ctx.actions.declare_file(ctx.label.name + ".result.json")
    ctx.actions.run(
        executable = ctx.executable.runner,
        arguments = ["check", "--spec", spec.path, "--result", result.path],
        inputs = files,
        tools = [ctx.attr.runner[DefaultInfo].files_to_run],
        outputs = [result],
        env = {"PATH": "", "LANG": "C", "LC_ALL": "C"},
        use_default_shell_env = False,
        mnemonic = "NativeLint",
        progress_message = "Checking %s with declared %s" % (ctx.label, ctx.attr.role),
    )
    test_runfiles = ctx.runfiles(files = [result]).merge(ctx.attr.runner[DefaultInfo].default_runfiles)
    return [
        DefaultInfo(executable = executable, runfiles = test_runfiles),
        RunEnvironmentInfo(environment = {"LINT_CHECK_RESULT": _runfile(result)}),
        QualityCheckInfo(
            schema = 1,
            check = ctx.attr.check,
            projection = str(ctx.attr.inputs.label) if ctx.attr.inputs else "",
            comparison = {"census": "B", "shellcheck": "S", "census_policy": "none"}[ctx.attr.check],
            missing_comparison = "incomplete" if ctx.attr.check == "shellcheck" else "fallback_class_set" if ctx.attr.check == "census" else "not_applicable",
            tools = {
                ctx.attr.role: struct(label = ctx.attr.tool.label, file = ctx.file.tool, resolution = ctx.file.resolution, runtime = ctx.attr.tool[DefaultInfo].default_runfiles.files),
                "adapter": struct(label = ctx.attr.runner.label, file = ctx.executable.runner, resolution = None, runtime = ctx.attr.runner[DefaultInfo].default_runfiles.files),
            },
            command = [ctx.executable.runner.path, "check", "--spec", spec.path, "--result", result.path],
            tool_commands = struct(argv = commands, append_each = "selected[].path" if ctx.attr.check == "shellcheck" else "", projection = projection),
            environment = environment,
            action_environment = {"PATH": "", "LANG": "C", "LC_ALL": "C"},
            platform = ctx.attr.platform,
            inputs = files,
        ),
    ]

_quality_check_test = rule(
    implementation = _quality_check_impl,
    test = True,
    attrs = {
        "check": attr.string(mandatory = True, values = ["census", "shellcheck", "census_policy"]),
        "inputs": attr.label(allow_files = True),
        "tool": attr.label(mandatory = True, allow_single_file = True, cfg = "exec"),
        "resolution": attr.label(mandatory = True, allow_single_file = True, cfg = "exec"),
        "runtime": attr.label_list(allow_files = True, cfg = "exec"),
        "policy": attr.label_list(allow_files = True),
        "fixtures": attr.label(allow_single_file = True),
        "role": attr.string(mandatory = True),
        "platform": attr.string(mandatory = True),
        "runner": attr.label(default = "//tools/bazelci/cmd/lint-inputs", executable = True, cfg = "exec"),
    },
)

def quality_check(name, check, inputs = None, policy = [], fixtures = None, **kwargs):
    """Execute Conftest or ShellCheck with the shared tool_attributes binding."""
    role = "shellcheck" if check == "shellcheck" else "conftest"
    held = tool_attributes([role])
    tool = held.native_tools[role]
    _quality_check_test(
        name = name,
        check = check,
        inputs = inputs,
        policy = policy,
        fixtures = fixtures,
        tool = tool.executable,
        resolution = tool.resolution,
        runtime = held.data,
        role = role,
        platform = _host_platform(),
        exec_compatible_with = HOST_CONSTRAINTS,
        **kwargs
    )
