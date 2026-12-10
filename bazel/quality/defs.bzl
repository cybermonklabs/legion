"""Native standard-tool checks over explicit committed input projections.

QualityCheckInfo is binding evidence for graph consumers. It does not select
checks. The CI catalog remains the only check inventory.
"""

load("@bazel_skylib//lib:shell.bzl", "shell")
load("@platforms//host:constraints.bzl", "HOST_CONSTRAINTS")
load("//bazel/tools:defs.bzl", "tool_attributes")
load("//bazel/tools:runtime.bzl", "native_posix_argv", "native_posix_functions", "native_posix_receipt")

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
    "command": "The argv of the check's one registered native action; the pin policy compares it with the action Bazel reports.",
    "tool_commands": "The standard-tool commands the adapter runs, as the rule describes them, and the per-file projection field. Not a Bazel argv.",
    "environment": "Checker fixed variables, declared PATH source and private directories. No inheritance.",
    "action_environment": "Native action environment, without default shell environment.",
    "platform": "Required OS/CPU of the checker and its adapter.",
    "inputs": "Complete file depset of the check's registered native action.",
})

def quality_file(file):
    """A configured File identity; paths are execroot-relative, never preparation paths."""
    return {"path": file.path, "short_path": file.short_path, "owner": str(file.owner)}

def quality_configuration(ctx, platform):
    """Keep Bazel's configuration-bearing output root, not a guessed configuration name."""
    return {
        "bin_dir": ctx.bin_dir.path,
        "cpu": ctx.var.get("TARGET_CPU", ""),
        "compilation_mode": ctx.var.get("COMPILATION_MODE", ""),
        "platform": platform,
    }

def quality_tool(target, file, kind, resolution = None, runtime = []):
    """Build a tool role from the same configured targets/files that its action consumes."""
    targets = [target] + runtime
    files = depset([file], transitive = [
        depset(transitive = [dep[DefaultInfo].files, dep[DefaultInfo].default_runfiles.files])
        for dep in targets
    ])
    return struct(
        label = target.label,
        file = file,
        kind = kind,
        resolution = resolution[DefaultInfo].files.to_list()[0] if resolution else None,
        resolution_label = resolution.label if resolution else None,
        runtime = files,
        runtime_edges = [struct(
            label = dep.label,
            files = depset(transitive = [dep[DefaultInfo].files, dep[DefaultInfo].default_runfiles.files]),
        ) for dep in targets],
    )

def quality_binding(label, info, configuration, attrs):
    """Serialize QualityCheckInfo identically for an aspect or a rule's own context.

    Each role must also have a matching configured attribute edge. The aspect
    adds the payload's registered actions; the policy reads each role's input
    and use from the action whose argv is this command. Provider text alone is
    not evidence of a dependency or of use.
    """
    tools = {}
    labels = {}
    for role, tool in info.tools.items():
        labels[str(tool.label)] = True
        resolution_label = getattr(tool, "resolution_label", None)
        if resolution_label:
            labels[str(resolution_label)] = True
        runtime_edges = []
        for edge in getattr(tool, "runtime_edges", []):
            labels[str(edge.label)] = True
            runtime_edges.append({"label": str(edge.label), "files": sorted([file.path for file in edge.files.to_list()])})
        tools[role] = {
            "label": str(tool.label),
            "file": quality_file(tool.file),
            "kind": getattr(tool, "kind", ""),
            "resolution": quality_file(tool.resolution) if tool.resolution else None,
            "resolution_label": str(resolution_label) if resolution_label else None,
            "runtime": sorted([file.path for file in tool.runtime.to_list()]),
            "runtime_edges": runtime_edges,
        }
    edges = []
    for name in dir(attrs):
        value = getattr(attrs, name)
        targets = [value] if type(value) == "Target" else value if type(value) == "list" else value.keys() if type(value) == "dict" else []
        for target in targets:
            if type(target) == "Target" and str(target.label) in labels:
                edges.append({
                    "attribute": name,
                    "label": str(target.label),
                    "files": sorted([file.path for file in target[DefaultInfo].files.to_list()]),
                    "runtime": sorted([file.path for file in target[DefaultInfo].default_runfiles.files.to_list()]),
                })
    environment = info.environment
    return {
        "target": str(label),
        "configuration": configuration,
        "native": True,
        "schema_version": info.schema,
        "check": info.check,
        "projection": info.projection,
        "comparison": info.comparison,
        "missing_comparison": info.missing_comparison,
        "tools": tools,
        "edges": edges,
        "command": info.command,
        "tool_commands": {
            "argv": info.tool_commands.argv,
            "append_each": info.tool_commands.append_each,
            "projection": info.tool_commands.projection,
        },
        "environment": {
            "fixed": environment.fixed,
            "path_from": quality_file(environment.path_from) if environment.path_from else None,
            "private": environment.private,
            "inherit": environment.inherit,
        },
        "action_environment": info.action_environment,
        "platform": info.platform,
        "inputs": sorted([file.path for file in info.inputs.to_list()]),
    }

def _input_path(file):
    path = file.short_path
    return path.split("/", 2)[2] if path.startswith("../") else path

def _quality_check_impl(ctx):
    runtime = ctx.toolchains["//bazel/tools:posix_runtime_type"]
    if runtime.programs["bash"] not in ctx.attr._shell[DefaultInfo].files.to_list():
        fail("lint action's shell edge differs from its resolved execution toolchain")
    if sorted([file.path for file in runtime.files.to_list()]) != sorted([file.path for file in ctx.attr._posix_files[DefaultInfo].files.to_list()]):
        fail("lint action's runtime files differ from its resolved execution toolchain")
    spec = ctx.actions.declare_file(ctx.label.name + ".spec.json")
    inputs = {_input_path(file): file.path for file in ctx.files.inputs}
    projection = {"census": "census.json", "shellcheck": "shellcheck.json"}[ctx.attr.check]
    commands = [[ctx.file.tool.path, "verify", "--policy", "policy", "--data", ctx.file.fixtures.path]] if ctx.file.fixtures else []
    if ctx.attr.check == "census":
        commands.append([ctx.file.tool.path, "test", "--parser", "json", "--policy", "policy", "--data", "census-markdown.json", projection])
        commands.append([ctx.file.bun.path, ctx.file.markdown_reader.path, projection, "census-markdown.json"])
    elif ctx.attr.check == "shellcheck":
        commands = [[ctx.file.tool.path, "--norc", "--severity=error", "--format=gcc", "--"]]
    spec_data = {
        "schema": 1,
        "check": ctx.attr.check,
        "projection": projection,
        "tool": ctx.file.tool.path,
        "resolution": ctx.file.resolution.path,
        "platform": ctx.attr.platform,
        "files": inputs,
        "policy": [file.path for file in ctx.files.policy],
        "fixtures": ctx.file.fixtures.path if ctx.file.fixtures else "",
    }
    extra_inputs = []
    if ctx.attr.check == "census":
        spec_data["markdown_reader"] = ctx.file.markdown_reader.path
        spec_data["bun"] = ctx.file.bun.path
        spec_data["bun_install"] = ctx.file.bun_install.path
        extra_inputs = (
            [ctx.file.markdown_reader, ctx.file.bun, ctx.file.bun_install] +
            ctx.files.bun_sources +
            ctx.files.js_runtime_bin +
            ctx.files.js_runtime_lib +
            ctx.files.js_runtime_files
        )
    ctx.actions.write(spec, json.encode_indent(spec_data, indent = "  ") + "\n")
    runfiles = ctx.runfiles(files = ctx.files.runtime + extra_inputs)
    for target in [ctx.attr.runner, ctx.attr.tool] + ctx.attr.runtime:
        runfiles = runfiles.merge(target[DefaultInfo].default_runfiles)
    result = ctx.actions.declare_file(ctx.label.name + ".result.json")
    script = ctx.actions.declare_file(ctx.label.name + ".check.sh")
    shell_argv = native_posix_argv(runtime, "bash")
    launcher_command = shell_argv + [ctx.executable.runner.path, "check", "--spec", spec.path, "--result", result.path]
    path_dirs = ["$PWD/" + runtime.programs["bash"].dirname]
    lib_dirs = ["$PWD/" + runtime.library_root.dirname]
    if ctx.file.js_runtime_bin:
        path_dirs.append("$PWD/" + ctx.file.js_runtime_bin.dirname)
    if ctx.file.js_runtime_lib:
        lib_dirs.append("$PWD/" + ctx.file.js_runtime_lib.dirname)
    # Only these configured bin/ and lib/ directories are searchable, including
    # after the launcher changes directories. Programs, libraries and platform
    # identity are declared inputs.
    ctx.actions.write(script, """
%s
export PATH="%s"
export LD_LIBRARY_PATH="%s"
scratch="$PWD/%s.work"
trap 'native_rm -rf "$scratch"' EXIT HUP INT TERM
native_mkdir -p "$scratch/home" "$scratch/tmp"
export HOME="$scratch/home" TMPDIR="$scratch/tmp"
%s
""" % (
        native_posix_functions(runtime),
        ":".join(path_dirs),
        ":".join(lib_dirs),
        result.path,
        " ".join([shell.quote(arg) for arg in launcher_command]),
    ))
    files = depset(
        [spec, script, ctx.executable.runner, ctx.file.tool] +
        ctx.files.inputs + ctx.files.policy + ctx.files.fixtures +
        ctx.files.resolution + ctx.files.runtime + extra_inputs,
        transitive = [runfiles.files, runtime.files],
    )
    action_environment = {"PATH": "", "LANG": "C", "LC_ALL": "C", "NO_COLOR": "1"}
    environment = struct(
        fixed = action_environment,
        path_from = runtime.programs["bash"],
        private = ["HOME", "TMPDIR"],
        inherit = [],
    )
    command = shell_argv + ["-euo", "pipefail", script.path]
    ctx.actions.run(
        executable = runtime.loader if "bash" in runtime.dynamic else runtime.programs["bash"],
        arguments = command[1:],
        inputs = files,
        outputs = [result],
        env = action_environment,
        use_default_shell_env = False,
        toolchain = "//bazel/tools:posix_runtime_type",
        mnemonic = "NativeLint",
        progress_message = "Checking %s with declared %s" % (ctx.label, ctx.attr.role),
    )
    executable = ctx.actions.declare_file(ctx.label.name)
    ctx.actions.write(executable, native_posix_receipt(runtime, result), is_executable = True)
    tools = {
        ctx.attr.role: quality_tool(ctx.attr.tool, ctx.file.tool, "release", resolution = ctx.attr.resolution, runtime = ctx.attr.runtime),
        "adapter": quality_tool(ctx.attr.runner, ctx.executable.runner, "first_party"),
        "shell": quality_tool(ctx.attr._shell, runtime.programs["bash"], "runtime", runtime = [ctx.attr._posix_files]),
    }
    if ctx.attr.check == "census":
        tools["bun"] = quality_tool(ctx.attr.bun, ctx.file.bun, "bun", runtime = [ctx.attr.bun_install, ctx.attr.js_runtime_files])
    return [
        DefaultInfo(executable = executable, runfiles = ctx.runfiles(files = [result] + ctx.files._pins, transitive_files = runtime.files)),
        QualityCheckInfo(
            schema = 1,
            check = ctx.attr.check,
            projection = str(ctx.attr.inputs.label),
            comparison = {"census": "B", "shellcheck": "S"}[ctx.attr.check],
            missing_comparison = "incomplete" if ctx.attr.check == "shellcheck" else "fallback_class_set",
            tools = tools,
            command = command,
            tool_commands = struct(argv = [launcher_command] + commands, append_each = "selected[].path" if ctx.attr.check == "shellcheck" else "", projection = projection),
            environment = environment,
            action_environment = action_environment,
            platform = ctx.attr.platform,
            inputs = files,
        ),
    ]

_quality_check_test = rule(
    implementation = _quality_check_impl,
    test = True,
    attrs = {
        "check": attr.string(mandatory = True, values = ["census", "shellcheck"]),
        "inputs": attr.label(mandatory = True, allow_files = True),
        "tool": attr.label(mandatory = True, allow_single_file = True, cfg = "exec"),
        "resolution": attr.label(mandatory = True, allow_single_file = True, cfg = "exec"),
        "runtime": attr.label_list(allow_files = True, cfg = "exec"),
        "policy": attr.label_list(allow_files = True),
        "fixtures": attr.label(allow_single_file = True),
        "markdown_reader": attr.label(default = "//tools/bazelci/cmd/lint-inputs:census-markdown.ts", allow_single_file = True),
        "bun": attr.label(allow_single_file = True, cfg = "exec"),
        "bun_install": attr.label(allow_single_file = True),
        "bun_sources": attr.label_list(allow_files = True),
        "js_runtime_bin": attr.label(allow_single_file = True, cfg = "exec"),
        "js_runtime_lib": attr.label(allow_single_file = True, cfg = "exec"),
        "js_runtime_files": attr.label(allow_files = True, cfg = "exec"),
        "role": attr.string(mandatory = True),
        "platform": attr.string(mandatory = True),
        "runner": attr.label(default = "//tools/bazelci/cmd/lint-inputs", executable = True, cfg = "exec"),
        "_pins": attr.label(default = "//:bazel_pins"),
        "_shell": attr.label(default = "@native_posix_runtime//:bash", allow_single_file = True, cfg = "exec"),
        "_posix_files": attr.label(default = "@native_posix_runtime//:files", cfg = "exec"),
    },
    toolchains = ["//bazel/tools:posix_runtime_type"],
)

def quality_check(name, check, inputs, policy = [], fixtures = None, **kwargs):
    """Execute Conftest or ShellCheck with the shared tool_attributes binding."""
    role = "shellcheck" if check == "shellcheck" else "conftest"
    held = tool_attributes([role] + (["bun"] if check == "census" else []))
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
        bun = held.native_tools["bun"].executable if check == "census" else None,
        bun_install = "@bun_deps//:install.tar" if check == "census" else None,
        bun_sources = ["//:package.json", "//:bun.lock", "//:.bun-version", "//patches:tree"] if check == "census" else [],
        js_runtime_bin = "@native_bun_runtime//:bin/.root" if check == "census" else None,
        js_runtime_lib = "@native_bun_runtime//:lib/.root" if check == "census" else None,
        js_runtime_files = "@native_bun_runtime//:files" if check == "census" else None,
        role = role,
        platform = _host_platform(),
        exec_compatible_with = HOST_CONSTRAINTS,
        **kwargs
    )

# Conftest reads YAML and JSON itself. Only the two non-JSON language sources
# need normalization: Conftest's JSONNET parser and Go's own work-file command.
_PIN_ENV = {
    "PATH": "",
    "LANG": "C",
    "LC_ALL": "C",
    "TZ": "UTC",
    "NO_COLOR": "1",
    "GOENV": "off",
    "GOTOOLCHAIN": "local",
    "GOTELEMETRY": "off",
    "GOWORK": "off",
    "GOPROXY": "off",
    "GOSUMDB": "off",
    "GOMAXPROCS": "2",
}

def _tool_pins_impl(ctx):
    runtime = ctx.toolchains["//bazel/tools:posix_runtime_type"]
    if runtime.programs["bash"] not in ctx.attr._shell[DefaultInfo].files.to_list():
        fail("pin action's shell edge differs from its resolved execution toolchain")
    if sorted([file.path for file in runtime.files.to_list()]) != sorted([file.path for file in ctx.attr._posix_files[DefaultInfo].files.to_list()]):
        fail("pin action's runtime files differ from its resolved execution toolchain")
    tools = {role: target for target, role in ctx.attr.tools.items()}
    resolutions = {role: target for target, role in ctx.attr.resolutions.items()}
    conftest = tools["conftest"][DefaultInfo].files.to_list()[0]
    go = tools["go"][DefaultInfo].files.to_list()[0]
    go_root = ctx.file.go_root.dirname
    prefix = ctx.label.name + ".inputs/"
    bun_lock = ctx.actions.declare_file(prefix + "bun.lock.v1.json")
    go_work = ctx.actions.declare_file(prefix + "go.work.v1.json")
    sdk = ctx.actions.declare_file(prefix + "go-sdk.v1.json")
    module_lock = ctx.actions.declare_file(prefix + "MODULE.bazel.lock.json")
    bun_version = ctx.actions.declare_file(prefix + "bun-version.yaml")
    ctx.actions.symlink(output = module_lock, target_file = ctx.file.module_lock)
    ctx.actions.symlink(output = bun_version, target_file = ctx.file.bun_version)
    normalize = ctx.actions.declare_file(prefix + "normalize.sh")
    parse_command = [conftest.path, "parse", "--parser", "jsonnet", ctx.file.bun_lock.path]
    work_command = native_posix_argv(runtime, "go", go) + ["work", "edit", "-json", ctx.file.go_work.path]
    sdk_command = native_posix_argv(runtime, "go", go) + ["env", "-json", "GOVERSION", "GOHOSTOS", "GOHOSTARCH"]
    ctx.actions.write(normalize, """
%s
scratch="$PWD/%s.work"
trap 'native_rm -rf "$scratch"' EXIT HUP INT TERM
native_mkdir -p "$scratch/home" "$scratch/tmp"
export HOME="$scratch/home" TMPDIR="$scratch/tmp"
export GOROOT="$PWD/%s"
export LD_LIBRARY_PATH="$PWD/%s"
%s > %s
%s > %s
%s > %s
""" % (
        native_posix_functions(runtime),
        bun_lock.path, go_root, runtime.library_root.dirname,
        " ".join([shell.quote(arg) for arg in parse_command]), shell.quote(bun_lock.path),
        " ".join([shell.quote(arg) for arg in work_command]), shell.quote(go_work.path),
        " ".join([shell.quote(arg) for arg in sdk_command]), shell.quote(sdk.path),
    ))
    shell_argv = native_posix_argv(runtime, "bash")
    language_inputs = depset(
        [normalize, conftest, go, ctx.file.go_root, ctx.file.bun_lock, ctx.file.go_work],
        transitive = [runtime.files, tools["conftest"][DefaultInfo].default_runfiles.files, tools["go"][DefaultInfo].default_runfiles.files],
    )
    ctx.actions.run(
        executable = runtime.loader if "bash" in runtime.dynamic else runtime.programs["bash"],
        arguments = shell_argv[1:] + ["-euo", "pipefail", normalize.path],
        inputs = language_inputs,
        outputs = [bun_lock, go_work, sdk],
        env = _PIN_ENV,
        use_default_shell_env = False,
        toolchain = "//bazel/tools:posix_runtime_type",
        mnemonic = "NativePinLanguageInputs",
    )
    contract = ctx.actions.declare_file(prefix + "pin-inputs.v1.json")
    self_binding = ctx.actions.declare_file(prefix + "self-bindings.v1.json")
    log = ctx.actions.declare_file(prefix + "conftest.log")
    documents = {
        "manifest": ctx.file.manifest.path,
        "module_lock": module_lock.path,
        "consumer_bindings": ctx.file.bindings.path,
        "self_bindings": self_binding.path,
        "package": ctx.file.package_json.path,
        "bun_lock": bun_lock.path,
        "bun_version": bun_version.path,
        "go_work": go_work.path,
        "go_sdk": sdk.path,
    }
    resolution_files = {role: target[DefaultInfo].files.to_list()[0] for role, target in resolutions.items()}
    expected_tools = {
        role: {
            "label": str(target.label),
            "file": quality_file(target[DefaultInfo].files.to_list()[0]),
            "resolution": resolution_files[role].path if role in resolution_files else None,
        }
        for role, target in tools.items()
    }
    expected_tools["shell"] = {
        "label": str(ctx.attr._shell.label),
        "file": quality_file(runtime.programs["bash"]),
        "resolution": None,
    }
    ctx.actions.write(contract, json.encode_indent({
        "schema": "legion.pin-inputs.v1",
        "schema_version": 1,
        "platform": ctx.attr.platform,
        "configuration": quality_configuration(ctx, ctx.attr.platform),
        "manifest_label": str(ctx.attr.manifest.label),
        "documents": documents,
        "resolutions": {role: file.path for role, file in resolution_files.items()},
        "expected_tools": expected_tools,
        "policy": [file.path for file in ctx.files.policy],
    }, indent = "  ") + "\n")
    command = [
        conftest.path, "test", "--combine", "--no-color", "--output", "json",
        "--namespace", "native_tool_pins",
        "--policy", ctx.file.policy.path,
        contract.path,
    ] + documents.values() + [file.path for file in resolution_files.values()]
    script = ctx.actions.declare_file(prefix + "check.sh")
    ctx.actions.write(script, """
%s
scratch="$PWD/%s.work"
trap 'native_rm -rf "$scratch"' EXIT HUP INT TERM
native_mkdir -p "$scratch/home" "$scratch/tmp"
export HOME="$scratch/home" TMPDIR="$scratch/tmp"
status=0
%s > %s 2>&1 || status=$?
native_cat %s
exit "$status"
""" % (
        native_posix_functions(runtime),
        log.path,
        " ".join([shell.quote(arg) for arg in command]),
        shell.quote(log.path), shell.quote(log.path),
    ))
    inputs = depset(
        [script, contract, self_binding, bun_lock, go_work, sdk, module_lock, bun_version] +
        ctx.files.manifest + ctx.files.package_json + ctx.files.bun_lock + ctx.files.go_work +
        ctx.files.go_root + ctx.files.policy + ctx.files.bindings + ctx.files.patches +
        resolution_files.values(),
        transitive = [runtime.files, ctx.attr.bindings[DefaultInfo].default_runfiles.files] + [
            depset(transitive = [target[DefaultInfo].files, target[DefaultInfo].default_runfiles.files])
            for target in tools.values()
        ],
    )
    environment = struct(fixed = _PIN_ENV, path_from = None, private = ["HOME", "TMPDIR"], inherit = [])
    info = QualityCheckInfo(
        schema = 1,
        check = "tool_pins",
        projection = str(ctx.attr.bindings.label),
        comparison = "none",
        missing_comparison = "not_applicable",
        tools = {
            "conftest": quality_tool(tools["conftest"], conftest, "release", resolution = resolutions["conftest"]),
            "go": quality_tool(tools["go"], go, "go_sdk", runtime = [ctx.attr.go_root]),
            "shell": quality_tool(ctx.attr._shell, runtime.programs["bash"], "runtime", runtime = [ctx.attr._posix_files]),
        },
        command = shell_argv + ["-euo", "pipefail", script.path],
        tool_commands = struct(argv = [parse_command, work_command, sdk_command, command], append_each = "", projection = contract.path),
        environment = environment,
        action_environment = _PIN_ENV,
        platform = ctx.attr.platform,
        inputs = inputs,
    )
    # This document describes THIS rule context. consumer_bindings never visits
    # this target, so neither it nor an aspect result depends on the pin verdict.
    # It carries no registered actions: the final action reads this document, so
    # it cannot describe that action. Only this record keeps the policy's
    # rule-context exception; every payload is held to its registered action.
    ctx.actions.write(self_binding, json.encode_indent({
        "schema": "legion.consumer-bindings.v1",
        "schema_version": 1,
        "origin": "rule_context",
        "targets": [quality_binding(ctx.label, info, quality_configuration(ctx, ctx.attr.platform), ctx.attr)],
    }, indent = "  ") + "\n")
    ctx.actions.run(
        executable = runtime.loader if "bash" in runtime.dynamic else runtime.programs["bash"],
        arguments = shell_argv[1:] + ["-euo", "pipefail", script.path],
        inputs = inputs,
        outputs = [log],
        env = _PIN_ENV,
        use_default_shell_env = False,
        toolchain = "//bazel/tools:posix_runtime_type",
        mnemonic = "NativeToolPins",
        progress_message = "Checking native tool integrity and all eight configured bindings",
    )
    executable = ctx.actions.declare_file(ctx.label.name)
    ctx.actions.write(executable, native_posix_receipt(runtime, log), is_executable = True)
    return [
        DefaultInfo(
            executable = executable,
            files = depset([executable, log]),
            runfiles = ctx.runfiles(files = [log] + ctx.files._pins, transitive_files = runtime.files),
        ),
        OutputGroupInfo(pin_inputs = depset(
            [contract, self_binding, bun_lock, go_work, sdk, module_lock, bun_version, ctx.file.bindings] +
            resolution_files.values(),
        )),
        info,
    ]

_tool_pins_test = rule(
    implementation = _tool_pins_impl,
    test = True,
    attrs = {
        "bindings": attr.label(mandatory = True, allow_single_file = True),
        "tools": attr.label_keyed_string_dict(mandatory = True, allow_files = True, cfg = "exec"),
        "resolutions": attr.label_keyed_string_dict(mandatory = True, allow_files = True, cfg = "exec"),
        "manifest": attr.label(default = "//:.github/ci-tools.yaml", allow_single_file = True),
        "module_lock": attr.label(default = "//:MODULE.bazel.lock", allow_single_file = True),
        "package_json": attr.label(default = "//:package.json", allow_single_file = True),
        "bun_lock": attr.label(default = "//:bun.lock", allow_single_file = True),
        "bun_version": attr.label(default = "//:.bun-version", allow_single_file = True),
        "go_work": attr.label(default = "//:go.work", allow_single_file = True),
        "go_root": attr.label(default = "//bazel/tools:go_root", allow_single_file = True, cfg = "exec"),
        "patches": attr.label_list(default = ["//patches:tree"], allow_files = True),
        "policy": attr.label(default = "//rules/conftest/tool-pins:native_tool_pins.rego", allow_single_file = True),
        "platform": attr.string(mandatory = True),
        "_pins": attr.label(default = "//:bazel_pins"),
        "_shell": attr.label(default = "@native_posix_runtime//:bash", allow_single_file = True, cfg = "exec"),
        "_posix_files": attr.label(default = "@native_posix_runtime//:files", cfg = "exec"),
    },
    toolchains = ["//bazel/tools:posix_runtime_type"],
)

def tool_pins_check(name, bindings = "//bazel/quality:consumer_bindings", additional_tools = [], **kwargs):
    """Run all required bindings; integrations add their real tool_attributes roles, never a subset."""
    held = tool_attributes(["actionlint", "conftest", "golangci_lint", "shellcheck", "go", "gofmt", "bun", "biome"] + additional_tools)
    _tool_pins_test(
        name = name,
        bindings = bindings,
        tools = {tool.executable: role for role, tool in held.native_tools.items()},
        resolutions = {tool.resolution: role for role, tool in held.native_tools.items() if tool.resolution},
        platform = _host_platform(),
        exec_compatible_with = HOST_CONSTRAINTS,
        **kwargs
    )

_PAYLOAD_ENV = {
    "PATH": "",
    "LANG": "C",
    "LC_ALL": "C",
    "NO_COLOR": "1",
    "DO_NOT_TRACK": "1",
    "CGO_ENABLED": "0",
    "GOENV": "off",
    "GOFLAGS": "-mod=readonly",
    "GOPROXY": "off",
    "GOSUMDB": "off",
    "GOTOOLCHAIN": "local",
    "GOTELEMETRY": "off",
    "GOMAXPROCS": "2",
    "GIT_CONFIG_NOSYSTEM": "1",
    "GIT_CONFIG_GLOBAL": "/dev/null",
    "GIT_CONFIG_SYSTEM": "/dev/null",
    "GIT_ATTR_NOSYSTEM": "1",
    "GIT_NO_LAZY_FETCH": "1",
    "GIT_TERMINAL_PROMPT": "0",
    "GIT_OPTIONAL_LOCKS": "0",
    "LEGION_RUN_FUZZ_ITERS": "2000",
    "LEGION_KEPT_PROPERTY_RUNS": "8",
}

def _native_payload_impl(ctx):
    runtime = ctx.toolchains["//bazel/tools:posix_runtime_type"]
    if runtime.programs["bash"] not in ctx.attr._shell[DefaultInfo].files.to_list():
        fail("payload shell differs from its execution toolchain")
    if sorted([file.path for file in runtime.files.to_list()]) != sorted([file.path for file in ctx.attr._posix_files[DefaultInfo].files.to_list()]):
        fail("payload runtime differs from its execution toolchain")
    targets = {role: target for target, role in ctx.attr.tools.items()}
    resolutions = {role: target for target, role in ctx.attr.resolutions.items()}
    tools = {role: target[DefaultInfo].files.to_list()[0] for role, target in targets.items()}
    spec = ctx.actions.declare_file(ctx.label.name + ".spec.json")
    log = ctx.actions.declare_file(ctx.label.name + ".log")
    report = ctx.actions.declare_file(ctx.label.name + ".junit.xml") if ctx.attr.check == "guides" else None
    commands = {
        "biome": [[tools["bun"].path, "--version"], [tools["node"].path, tools["biome"].path, "check", ".", "--colors=off", "--max-diagnostics=none"]] if ctx.attr.check == "biome" else [],
        "gofmt": [[tools["gofmt"].path, "-l", "packages/daemon", "tools", "packages/pi-legion/scripts/skill-scenarios/daemon-pane.go", "packages/pi-legion/scripts/skill-scenarios/testdata/daemon-pane_test.go", ".github/scripts/ci_citations_code.go"]] if ctx.attr.check == "gofmt" else [],
        "boundary": [
            [tools["dispatch_modules"].path, "check"],
            [tools["dispatch_modules"].path, "check", "--exact"],
            [tools["dispatch_modules"].path, "prove", "--golangci-lint", tools["golangci_lint"].path, "--expected-version"],
            [tools["dispatch_modules"].path, "patterns"],
            [tools["golangci_lint"].path, "run", "-c", ".golangci-boundaries.yml"],
            [tools["go"].path, "list", "-e", "-json", "-deps"],
        ] if ctx.attr.check == "boundary" else [],
        "actionlint": [[tools["actionlint"].path, "-config-file", ".github/actionlint.yaml", "-shellcheck=" + tools["shellcheck"].path, "-pyflakes=", "-verbose"]] if ctx.attr.check == "actionlint" else [],
        "guides": [[tools["bun"].path, "test", "scripts/semantic-line-breaks.guides.test.ts", "--reporter=junit", "--reporter-outfile=" + report.path]] if report else [],
    }[ctx.attr.check]
    ctx.actions.write(spec, json.encode_indent({
        "schema": 1,
        "check": ctx.attr.check,
        "shell": runtime.programs["bash"].path,
        # A generated wrapper's interpreter line: the configured platform shell's own path, as
        # native_posix_receipt names it, since gVisor reads at most about 125 bytes of a #! line and
        # the runfiles path of bin/bash in a sandbox is longer.
        "system_shell": runtime.system_shell,
        "files": {_input_path(file): file.path for file in ctx.files.inputs + ctx.files.data},
        "tools": {role: file.path for role, file in tools.items()},
        "resolutions": {role: target[DefaultInfo].files.to_list()[0].path for role, target in resolutions.items()},
        "bun_install": ctx.file.bun_install.path if ctx.file.bun_install else "",
        "biome_native": ctx.file.biome_native.path if ctx.file.biome_native else "",
        "modules": ctx.file.modules.path if ctx.file.modules else "",
        "report": report.path if report else "",
    }, indent = "  ") + "\n")
    script = ctx.actions.declare_file(ctx.label.name + ".check.sh")
    shell_argv = native_posix_argv(runtime, "bash")
    launcher = shell_argv + [ctx.executable.runner.path, "payload", spec.path]
    fixed = dict(_PAYLOAD_ENV)
    if ctx.attr.check == "actionlint":
        fixed["SHELLCHECK_OPTS"] = "--severity=warning"
    path_dirs = ["$PWD/" + runtime.programs["bash"].dirname]
    lib_dirs = ["$PWD/" + runtime.library_root.dirname]
    if ctx.file.js_runtime_bin:
        path_dirs.append("$PWD/" + ctx.file.js_runtime_bin.dirname)
    if ctx.file.js_runtime_lib:
        lib_dirs.append("$PWD/" + ctx.file.js_runtime_lib.dirname)
    ctx.actions.write(script, """
%s
export PATH="%s"
export LD_LIBRARY_PATH="%s"
scratch="$PWD/%s.work"
trap 'native_rm -rf "$scratch"' EXIT HUP INT TERM
native_mkdir -p "$scratch/home" "$scratch/tmp"
export HOME="$scratch/home" TMPDIR="$scratch/tmp"
status=0
%s > %s 2>&1 || status=$?
native_cat %s
exit "$status"
""" % (native_posix_functions(runtime), ":".join(path_dirs), ":".join(lib_dirs), log.path, " ".join([shell.quote(arg) for arg in launcher]), shell.quote(log.path), shell.quote(log.path)))
    js_runtime_deps = [ctx.attr.js_runtime_files] if ctx.attr.js_runtime_files else []
    dependencies = ctx.attr.runtime + ctx.attr.data + targets.values() + resolutions.values() + [ctx.attr.runner] + js_runtime_deps
    files = depset(
        [script, spec, ctx.executable.runner] +
        ctx.files.inputs + ctx.files.bun_install + ctx.files.biome_native +
        ctx.files.modules + ctx.files.sdk_identity +
        ctx.files.js_runtime_bin + ctx.files.js_runtime_lib + ctx.files.js_runtime_files,
        transitive = [runtime.files] + [depset(transitive = [target[DefaultInfo].files, target[DefaultInfo].default_runfiles.files]) for target in dependencies],
    )
    command = shell_argv + ["-euo", "pipefail", script.path]
    ctx.actions.run(
        executable = runtime.loader if "bash" in runtime.dynamic else runtime.programs["bash"],
        arguments = command[1:],
        inputs = files,
        outputs = [log] + ([report] if report else []),
        env = fixed,
        use_default_shell_env = False,
        toolchain = "//bazel/tools:posix_runtime_type",
        mnemonic = "NativeLint",
        progress_message = "Checking %s with declared native tools" % ctx.label,
    )
    executable = ctx.actions.declare_file(ctx.label.name)
    ctx.actions.write(executable, native_posix_receipt(runtime, log), is_executable = True)
    bindings = {
        role: quality_tool(target, tools[role], ctx.attr.kinds[role], resolution = resolutions.get(role), runtime = ctx.attr.runtime + [ctx.attr._posix_files] + js_runtime_deps)
        for role, target in targets.items()
    }
    bindings["adapter"] = quality_tool(ctx.attr.runner, ctx.executable.runner, "first_party", runtime = [ctx.attr._posix_files])
    bindings["shell"] = quality_tool(ctx.attr._shell, runtime.programs["bash"], "runtime", runtime = [ctx.attr._posix_files])
    return [
        DefaultInfo(executable = executable, files = depset([executable, log] + ([report] if report else [])), runfiles = ctx.runfiles(files = [log] + ctx.files._pins, transitive_files = runtime.files)),
        QualityCheckInfo(
            schema = 1,
            check = ctx.attr.check,
            projection = str(ctx.attr.inputs.label),
            comparison = "P" if ctx.attr.check == "boundary" else "none",
            missing_comparison = "not_applicable",
            tools = bindings,
            command = command,
            tool_commands = struct(argv = [launcher] + commands, append_each = "workflow paths" if ctx.attr.check == "actionlint" else "prove --expected-version reads resolutions.golangci_lint.version; lint appends patterns" if ctx.attr.check == "boundary" else "", projection = "boundary.json" if ctx.attr.check == "boundary" else "tree.tar"),
            environment = struct(fixed = fixed, path_from = runtime.programs["bash"], private = ["HOME", "TMPDIR", "GOCACHE", "GOMODCACHE", "GOPATH", "BUN_INSTALL_CACHE_DIR"], inherit = []),
            action_environment = fixed,
            platform = ctx.attr.platform,
            inputs = files,
        ),
    ]

_native_payload_test = rule(
    implementation = _native_payload_impl,
    test = True,
    attrs = {
        "check": attr.string(mandatory = True, values = ["biome", "gofmt", "boundary", "actionlint", "guides"]),
        "inputs": attr.label(mandatory = True, allow_files = True),
        "tools": attr.label_keyed_string_dict(mandatory = True, allow_files = True, cfg = "exec"),
        "resolutions": attr.label_keyed_string_dict(allow_files = True, cfg = "exec"),
        "kinds": attr.string_dict(mandatory = True),
        "runtime": attr.label_list(allow_files = True, cfg = "exec"),
        "data": attr.label_list(allow_files = True),
        "bun_install": attr.label(allow_single_file = True),
        "biome_native": attr.label(allow_single_file = True, cfg = "exec"),
        "js_runtime_bin": attr.label(allow_single_file = True, cfg = "exec"),
        "js_runtime_lib": attr.label(allow_single_file = True, cfg = "exec"),
        "js_runtime_files": attr.label(allow_files = True, cfg = "exec"),
        "modules": attr.label(allow_single_file = True),
        "sdk_identity": attr.label(allow_single_file = True),
        "platform": attr.string(mandatory = True),
        "runner": attr.label(default = "//tools/bazelci/cmd/lint-inputs", executable = True, cfg = "exec"),
        "_pins": attr.label(default = "//:bazel_pins"),
        "_shell": attr.label(default = "@native_posix_runtime//:bash", allow_single_file = True, cfg = "exec"),
        "_posix_files": attr.label(default = "@native_posix_runtime//:files", cfg = "exec"),
    },
    toolchains = ["//bazel/tools:posix_runtime_type"],
)

def native_payload_check(name, check, **kwargs):
    """Run the retained check against the complete committed H snapshot."""
    roles = {"biome": ["biome", "bun", "node"], "gofmt": ["gofmt"], "boundary": ["go", "golangci_lint"], "actionlint": ["actionlint", "shellcheck"], "guides": ["bun"]}[check]
    held = tool_attributes(roles)
    tools = {tool.executable: role for role, tool in held.native_tools.items()}
    kinds = {role: tool.kind for role, tool in held.native_tools.items()}
    if check == "boundary":
        tools["//packages/envoy/cmd/dispatch-modules"] = "dispatch_modules"
        kinds["dispatch_modules"] = "first_party"
    js_runtime = "@native_biome_runtime" if check == "biome" else "@native_bun_runtime" if check == "guides" else None
    _native_payload_test(
        name = name,
        check = check,
        inputs = "@lint_inputs//:tree",
        tools = tools,
        resolutions = {tool.resolution: role for role, tool in held.native_tools.items() if tool.resolution},
        kinds = kinds,
        runtime = held.data,
        data = (["//:bun_frozen_install_inputs"] if check in ["biome", "guides"] else []) + (["@lint_inputs//:boundary"] if check == "boundary" else []),
        bun_install = "@bun_deps//:install.tar" if check in ["biome", "guides"] else None,
        biome_native = "@bun_deps//:biome_native" if check == "biome" else None,
        js_runtime_bin = js_runtime + "//:bin/.root" if js_runtime else None,
        js_runtime_lib = js_runtime + "//:lib/.root" if js_runtime else None,
        js_runtime_files = js_runtime + "//:files" if js_runtime else None,
        modules = "@go_modules//:gomodcache.tar.gz" if check == "boundary" else None,
        sdk_identity = "@go_modules//:sdk.json" if check == "boundary" else None,
        platform = _host_platform(),
        exec_compatible_with = HOST_CONSTRAINTS,
        **kwargs
    )
