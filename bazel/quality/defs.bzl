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

# The tool manifest gate (.github/scripts/check-ci-tools.sh) as one native action: the declared
# Bash of the execution platform runs the gate's own entry with the configured jv and Conftest
# executables as its --jv and --conftest arguments, and every other program it starts (jq, base64,
# find, cp, env, mktemp) comes from the runtime's declared bin/, the one directory of PATH.
# These programs link to the host's programs in /usr/bin or /bin. The gate needs GNU find
# (-xtype) and GNU base64 (-w0), so it refuses on a host whose find and base64 are not GNU's,
# as macOS's BSD ones are not.
# The action inherits no environment and keeps HOME and TMPDIR private; its inputs are the tree
# the gate scans and reads, the tools, their resolution records and the runtime. Its exit status
# is the verdict, and the test prints the gate's log.
_GATE_ENV = {"PATH": "", "LANG": "C", "LC_ALL": "C", "NO_COLOR": "1"}

def _ci_tools_check_impl(ctx):
    runtime = ctx.toolchains["//bazel/tools:posix_runtime_type"]
    if runtime.programs["bash"] not in ctx.attr._shell[DefaultInfo].files.to_list():
        fail("manifest gate's shell edge differs from its resolved execution toolchain")
    if sorted([file.path for file in runtime.files.to_list()]) != sorted([file.path for file in ctx.attr._posix_files[DefaultInfo].files.to_list()]):
        fail("manifest gate's runtime files differ from its resolved execution toolchain")
    tools = {role: target for target, role in ctx.attr.tools.items()}
    resolutions = {role: target for target, role in ctx.attr.resolutions.items()}
    jv = tools["jv"][DefaultInfo].files.to_list()[0]
    conftest = tools["conftest"][DefaultInfo].files.to_list()[0]
    log = ctx.actions.declare_file(ctx.label.name + ".log")
    script = ctx.actions.declare_file(ctx.label.name + ".check.sh")
    shell_argv = native_posix_argv(runtime, "bash")
    gate = shell_argv + [ctx.file.entry.path, "--jv", jv.path, "--conftest", conftest.path]
    ctx.actions.write(script, """
%s
export PATH="$PWD/%s"
export LD_LIBRARY_PATH="$PWD/%s"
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
        runtime.programs["bash"].dirname,
        runtime.library_root.dirname,
        log.path,
        " ".join([shell.quote(arg) for arg in gate]),
        shell.quote(log.path),
        shell.quote(log.path),
    ))
    inputs = depset(
        [script, ctx.file.entry],
        transitive = [ctx.attr.tree[DefaultInfo].files, runtime.files] + [
            target[DefaultInfo].files
            for target in resolutions.values()
        ] + [
            depset(transitive = [target[DefaultInfo].files, target[DefaultInfo].default_runfiles.files])
            for target in tools.values()
        ],
    )
    command = shell_argv + ["-euo", "pipefail", script.path]
    ctx.actions.run(
        executable = runtime.loader if "bash" in runtime.dynamic else runtime.programs["bash"],
        arguments = command[1:],
        inputs = inputs,
        outputs = [log],
        env = _GATE_ENV,
        use_default_shell_env = False,
        toolchain = "//bazel/tools:posix_runtime_type",
        mnemonic = "NativeCiToolsGate",
        progress_message = "Checking %{label} with declared jv and Conftest",
    )
    executable = ctx.actions.declare_file(ctx.label.name)
    ctx.actions.write(executable, native_posix_receipt(runtime, log), is_executable = True)
    return [
        DefaultInfo(
            executable = executable,
            files = depset([executable, log]),
            runfiles = ctx.runfiles(files = [log], transitive_files = runtime.files),
        ),
        QualityCheckInfo(
            schema = 1,
            check = "ci_tools",
            projection = str(ctx.attr.tree.label),
            comparison = "none",
            missing_comparison = "not_applicable",
            tools = {
                "jv": quality_tool(tools["jv"], jv, "release", resolution = resolutions["jv"]),
                "conftest": quality_tool(tools["conftest"], conftest, "release", resolution = resolutions["conftest"]),
                "shell": quality_tool(ctx.attr._shell, runtime.programs["bash"], "runtime", runtime = [ctx.attr._posix_files]),
            },
            command = command,
            tool_commands = struct(argv = [gate], append_each = "", projection = ""),
            environment = struct(fixed = _GATE_ENV, path_from = runtime.programs["bash"], private = ["HOME", "TMPDIR"], inherit = []),
            action_environment = _GATE_ENV,
            platform = ctx.attr.platform,
            inputs = inputs,
        ),
    ]

_ci_tools_check_test = rule(
    implementation = _ci_tools_check_impl,
    test = True,
    attrs = {
        "entry": attr.label(mandatory = True, allow_single_file = True),
        "tree": attr.label(mandatory = True, allow_files = True),
        "tools": attr.label_keyed_string_dict(mandatory = True, allow_files = True, cfg = "exec"),
        "resolutions": attr.label_keyed_string_dict(mandatory = True, allow_files = True, cfg = "exec"),
        "platform": attr.string(mandatory = True),
        "_shell": attr.label(default = "@native_posix_runtime//:bash", allow_single_file = True, cfg = "exec"),
        "_posix_files": attr.label(default = "@native_posix_runtime//:files", cfg = "exec"),
    },
    toolchains = ["//bazel/tools:posix_runtime_type"],
)

def ci_tools_check(name, entry, tree, **kwargs):
    """The manifest gate `entry` over `tree`, with jv and Conftest from tool_attributes alone."""
    held = tool_attributes(["jv", "conftest"])
    _ci_tools_check_test(
        name = name,
        entry = entry,
        tree = tree,
        tools = {held.native_tools[role].executable: role for role in ["jv", "conftest"]},
        resolutions = {held.native_tools[role].resolution: role for role in ["jv", "conftest"]},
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
        bun_lock.path,
        go_root,
        runtime.library_root.dirname,
        " ".join([shell.quote(arg) for arg in parse_command]),
        shell.quote(bun_lock.path),
        " ".join([shell.quote(arg) for arg in work_command]),
        shell.quote(go_work.path),
        " ".join([shell.quote(arg) for arg in sdk_command]),
        shell.quote(sdk.path),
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
        conftest.path,
        "test",
        "--combine",
        "--no-color",
        "--output",
        "json",
        "--namespace",
        "native_tool_pins",
        "--policy",
        ctx.file.policy.path,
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
        shell.quote(log.path),
        shell.quote(log.path),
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
        progress_message = "Checking native tool integrity and all nine configured bindings",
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
    roles = ["actionlint", "conftest", "golangci_lint", "jv", "shellcheck", "go", "gofmt", "bun", "biome"] + additional_tools
    held = tool_attributes(roles)
    unbound = [role for role in roles if role not in held.native_tools]
    if unbound:
        fail("tool_pins_check: %s has no native binding (a resolution or native_kind in bazel/tools/defs.bzl's TOOLS)" % ", ".join(unbound))
    _tool_pins_test(
        name = name,
        bindings = bindings,
        tools = {tool.executable: role for role, tool in held.native_tools.items()},
        resolutions = {tool.resolution: role for role, tool in held.native_tools.items() if tool.resolution},
        platform = _host_platform(),
        exec_compatible_with = HOST_CONSTRAINTS,
        **kwargs
    )
