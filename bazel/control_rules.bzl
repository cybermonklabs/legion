"""The rule classes of bazel/controls.bzl, which documents them and holds their macros.

They are apart from the macros so that this file loads only what they run. bazel-diff hashes each
target with its rule class's .bzl file and every file that file loads, so a load that only a macro
needs (bazel/go/services.bzl, bazel/sh/defs.bzl) would select every control on each edit to it.
Bazel names a rule class after its first assignment, so each private kind keeps its name; the
public names at the end let bazel/controls.bzl's macros load them. The file stays in package
//bazel: Bazel checks the visibility of a rule's private attributes from the package of its .bzl
file, and //bazel:control_run.sh is visible in //bazel.
"""

load("@rules_itest//:itest.bzl", "ServiceTestLauncherInfo")
load("@rules_go//go:def.bzl", "GoInfo", "go_context", "go_rule")
load("//bazel/control:defs.bzl", "apply_control")

ControlPatchInfo = provider(
    doc = "The control patch a control test applies: the one file its apply step reads.",
    fields = {"patch": "The patch File."},
)

def _go_control_test_impl(ctx):
    libraries = [ctx.attr.library] + ctx.attr.additional_libraries
    control = ctx.file.patch.basename.removesuffix(".patch")
    source_repo = ctx.attr.library.label.repo_name if ctx.attr.historical_source else ""
    if ctx.attr.historical_source and not source_repo:
        fail("%s: historical_source requires an external library" % ctx.label)
    if ctx.attr.historical_source and ctx.attr.additional_libraries:
        fail("%s: historical_source takes one library and no additional_libraries" % ctx.label)
    files = depset([f for lib in libraries for f in lib[GoInfo].srcs + lib[GoInfo].embedsrcs]).to_list()
    patched = apply_control(ctx, ctx.file.patch, files, source_repo = source_repo)
    archives = []
    for i, lib in enumerate(libraries):
        info = lib[GoInfo]
        fields = {name: getattr(info, name) for name in dir(info) if name not in ("to_json", "to_proto")}
        fields.update(
            label = ctx.label,
            name = "%s_%d" % (ctx.label.name, i) if i else ctx.label.name,
            srcs = [patched[f] for f in info.srcs],
            embedsrcs = [patched[f] for f in info.embedsrcs],
            cover = depset(),
        )
        go = go_context(ctx, importpath = info.importpath, importmap = info.importmap)
        archives.append(go.archive(go, GoInfo(**fields)).data.file)
    script = ctx.actions.declare_file(ctx.label.name + ".sh")
    ctx.actions.write(
        script,
        "#!/usr/bin/env bash\necho %s\n" % _quote("control %s: %s applies to %s and the mutant compiles" % (control, ctx.file.patch.short_path, ", ".join([str(lib.label) for lib in libraries]))),
        is_executable = True,
    )
    runfiles = ctx.runfiles(files = archives + [ctx.file.patch] + ctx.files.driver + ctx.files.data)
    return [DefaultInfo(executable = script, runfiles = runfiles), ControlPatchInfo(patch = ctx.file.patch)]

_go_control_test = go_rule(
    _go_control_test_impl,
    attrs = {
        "library": attr.label(mandatory = True, providers = [GoInfo], doc = "The go_library the patch mutates."),
        "additional_libraries": attr.label_list(providers = [GoInfo], doc = "Other Go packages the same patch also mutates."),
        "historical_source": attr.bool(doc = "Apply the control at its paths inside the external library's pinned historical source."),
        "patch": attr.label(
            mandatory = True,
            allow_single_file = [".patch"],
            doc = "The control's patch, its paths from the repository root behind a/ and b/; its name less .patch names the control in each message.",
        ),
        "driver": attr.label(
            mandatory = True,
            allow_single_file = True,
            doc = "The script that applies the patch, which the test does not read: a change to it selects the test.",
        ),
        "data": attr.label_list(
            allow_files = True,
            doc = "More files the test holds: the repository's pins (//:bazel_pins), as every test does, so a new Bazel runs it again.",
        ),
        "_go_context_data": attr.label(default = Label("@rules_go//:go_context_data")),
    },
    test = True,
    doc = "A control patch applied to a copy of each Go package it mutates, and each copy compiled.",
)

def _data_control_test_impl(ctx):
    source = ctx.file.source
    patched = apply_control(ctx, ctx.file.patch, [source])[source]
    script = ctx.actions.declare_file(ctx.label.name + ".sh")
    ctx.actions.write(
        script,
        "#!/usr/bin/env bash\necho %s\n" % _quote("control %s applies to %s" % (ctx.file.patch.short_path, source.short_path)),
        is_executable = True,
    )
    return [
        DefaultInfo(executable = script, runfiles = ctx.runfiles(files = [patched] + ctx.files._pins)),
        ControlPatchInfo(patch = ctx.file.patch),
    ]

data_control_test = rule(
    implementation = _data_control_test_impl,
    attrs = {
        "patch": attr.label(mandatory = True, allow_single_file = [".patch"]),
        "source": attr.label(mandatory = True, allow_single_file = True),
        "_pins": attr.label(default = "//:bazel_pins"),
    },
    test = True,
)

def _control_inventory_test_impl(ctx):
    roots = ctx.attr.roots
    held = sorted([f.short_path for f in ctx.files.patches])
    covered = {}
    problems = []
    for control in ctx.attr.controls:
        if ControlPatchInfo not in control:
            problems.append("%s names no patch its apply step reads: list a go_control_test, go_control_run_test or data_control_test" % control.label)
            continue
        covered.setdefault(control[ControlPatchInfo].patch.short_path, []).append(str(control.label))
    for path, controls in sorted(covered.items()):
        if len(controls) > 1:
            problems.append("%s: %d control tests apply it (%s); one does" % (path, len(controls), ", ".join(controls)))
    for path in held:
        if path in covered and path in ctx.attr.excluded:
            problems.append("%s: a control test applies it, and excluded names it too" % path)
        elif path not in covered and path not in ctx.attr.excluded:
            problems.append("%s: no control test applies it; add its control test, or name it in excluded with a reason" % path)
    for path in sorted(covered.keys()):
        if path not in held:
            problems.append("%s: a control test applies it, and the patches glob does not hold it" % path)
    for path in sorted(ctx.attr.excluded.keys()):
        if path not in held:
            problems.append("%s: excluded names it, and no such patch is under %s" % (path, ", ".join(roots)))
    if not held:
        problems.append("UNKNOWN: no patch found under %s, so no patch was checked" % ", ".join(roots))
    if problems:
        body = "".join(["echo %s >&2\n" % _quote(problem) for problem in problems]) + "exit 1\n"
    else:
        body = "echo %s\n" % _quote("%d control patches under %s: %d covered by a control test each, %d excluded with a reason" % (len(held), ", ".join(roots), len(covered), len(ctx.attr.excluded)))
    script = ctx.actions.declare_file(ctx.label.name + ".sh")
    ctx.actions.write(script, "#!/usr/bin/env bash\n" + body, is_executable = True)
    return [DefaultInfo(executable = script)]

def _quote(text):
    return "'" + text.replace("'", "'\\''") + "'"

control_inventory_test = rule(
    _control_inventory_test_impl,
    attrs = {
        "controls": attr.label_list(doc = "Each go_control_test, go_control_run_test or data_control_test. The run rule also checks the target's service, routing and environment attributes during analysis."),
        "patches": attr.label_list(allow_files = [".patch"], doc = "Every patch under roots."),
        "roots": attr.string_list(mandatory = True, doc = "The directories, from the repository root and ending in /, that hold control patches."),
        "excluded": attr.string_dict(doc = "Each patch under roots that no control test applies: its path, to the reason."),
    },
    test = True,
    doc = "Every patch under roots has one control test, or a reason it has none.",
)

_LIBRARY_SETTING = "//bazel/control:library"
_PATCH_SETTING = "//bazel/control:patch"

def _mutant_transition_impl(_settings, attr):
    return {
        _LIBRARY_SETTING: "" if attr.data_override else attr.library,
        _PATCH_SETTING: "//bazel/control:no_patch" if attr.data_override else attr.patch_label,
    }

_mutant_transition = transition(
    implementation = _mutant_transition_impl,
    inputs = [],
    outputs = [_LIBRARY_SETTING, _PATCH_SETTING],
)

_TestInvocationInfo = provider(fields = ["args", "env", "services", "tags"])

_GO_WRAPPER = "bazel/go/wrapper.sh"
_CASE_CAP_TAG = "go-case-cap"
_CASE_CAP_ENV_PREFIXES = ("LEGION_CASE_CAP", "LEGION_GO_RIG_CASE_CAP")
_REFUSED_WRAPPER_OPTIONS = ("--tagged", "--check", "--native")

def _wrapper_args(label, args):
    """args without a leading --shard; fail on a wrapper option a control cannot keep."""
    if args[:1] == ["--shard"]:
        args = args[3:]
    if args[:1] and args[0] in _REFUSED_WRAPPER_OPTIONS:
        fail("%s: control runner cannot invoke a tagged, checked or tools wrapper" % label)
    return args

_ControlRunInfo = provider(fields = ["name", "test"])

def _test_invocation_impl(_target, ctx):
    attr = ctx.rule.attr
    kind = ctx.rule.kind
    tags = getattr(attr, "tags", [])
    if kind == "timed_service_test":
        service = attr.service
        inner = service[_TestInvocationInfo]
        return [_TestInvocationInfo(
            args = [attr.args[0], service[ServiceTestLauncherInfo].launcher.short_path] + inner.args,
            env = inner.env,
            services = inner.services,
            tags = tags,
        )]
    service_invocation = kind in ("service_test", "service_test_binary")
    if not service_invocation and kind not in ("go_test", "go_test_binary", "sh_test"):
        fail("%s: control runner cannot invoke a %s" % (ctx.label, kind))
    args = [
        ctx.expand_location(arg, targets = attr.data).replace("$$", "$")
        for arg in attr.args
    ]
    if service_invocation:
        args = _wrapper_args(ctx.label, args)
    if kind == "sh_test":
        paths = [file.short_path for src in attr.srcs for file in src[DefaultInfo].files.to_list()]
        if "bazel/tools/with-tools.sh" in paths:
            fail("%s: control runner cannot invoke a tagged, checked or tools wrapper" % ctx.label)
        if paths == ["bazel/sh/deadline.sh"] and len(args) >= 2:
            if args[1] == "bazel/tools/with-tools.sh":
                fail("%s: control runner cannot invoke a tagged, checked or tools wrapper" % ctx.label)
            if args[1] == _GO_WRAPPER:
                args = args[:2] + _wrapper_args(ctx.label, args[2:])
        elif _GO_WRAPPER in paths:
            args = _wrapper_args(ctx.label, args)
    return [_TestInvocationInfo(
        args = args,
        env = getattr(attr, "env", {}),
        services = sorted([str(service.label) for service in getattr(attr, "services", [])]),
        tags = tags,
    )]

_test_invocation = aspect(
    implementation = _test_invocation_impl,
    attr_aspects = ["service"],
)

def _one_target(value):
    return value[0] if type(value) == "list" else value

def _compare(ctx, test, field, declared, actual):
    if declared != actual:
        fail("%s: %s differs from %s (repeat the test's %s)" % (ctx.label, field, test.label, field))

def _placement_tags(tags):
    return sorted([tag for tag in tags if tag not in ("manual", "nightly-harness-control", _CASE_CAP_TAG) and not tag.startswith(("deadline:", "part-of:"))])

def _declared_env(env):
    return {key: value for key, value in env.items() if key != "GO_TEST_RUN_FROM_BAZEL" and not key.startswith(_CASE_CAP_ENV_PREFIXES)}

def _control_run_impl(ctx):
    test = _one_target(ctx.attr.test)
    info = test[DefaultInfo]
    invocation = test[_TestInvocationInfo]
    actual_env = test[RunEnvironmentInfo] if RunEnvironmentInfo in test else RunEnvironmentInfo(environment = {}, inherited_environment = [])
    _compare(ctx, test, "tags", _placement_tags(ctx.attr.tags), _placement_tags(invocation.tags))
    _compare(ctx, test, "services", sorted(ctx.attr.service_labels), invocation.services)
    _compare(ctx, test, "env", ctx.attr.expected_env, _declared_env(invocation.env))
    _compare(ctx, test, "env_inherit", sorted(ctx.attr.expected_env_inherit), sorted(actual_env.inherited_environment))
    if invocation.services and ctx.attr.data_override_env in invocation.env:
        fail("%s: %s is in %s's env, which its service runner sets again after this control exports the patched file; declare the clean file under another key" % (ctx.label, ctx.attr.data_override_env, test.label))

    patch = ctx.file.patch
    control = patch.basename.removesuffix(".patch")
    exe = info.files_to_run.executable
    if not exe:
        fail("%s: %s has no executable test" % (ctx.label, test.label))
    script = ctx.actions.declare_file(ctx.label.name + ".sh")
    runfiles = [exe, ctx.file._runner, patch] + ctx.files._pins
    body = "#!/usr/bin/env bash\nset -euo pipefail\ncd \"$TEST_SRCDIR/$TEST_WORKSPACE\"\nunset GO_TEST_WRAP_TESTV XML_OUTPUT_FILE TESTBRIDGE_TEST_ONLY\nexport GO_TEST_RUN_FROM_BAZEL=1\n"
    if ctx.file.data_override:
        src = ctx.file.data_override
        patched = apply_control(ctx, patch, [src])[src]
        runfiles.append(patched)
        body += "export %s=\"$PWD/\"%s\n" % (ctx.attr.data_override_env, _quote(patched.short_path))
    args = [ctx.file._runner.short_path, control, ctx.attr.run_line, ctx.attr.message, exe.short_path] + invocation.args + ctx.attr.test_args
    body += "exec bash %s\n" % " ".join([_quote(arg) for arg in args])
    ctx.actions.write(script, body, is_executable = True)
    return [
        DefaultInfo(executable = script, runfiles = ctx.runfiles(files = runfiles).merge(info.default_runfiles)),
        RunEnvironmentInfo(environment = actual_env.environment, inherited_environment = actual_env.inherited_environment),
        ControlPatchInfo(patch = patch),
        _ControlRunInfo(name = control, test = test.label),
    ]

_CONTROL_RUN_ATTRS = {
    "library": attr.string(mandatory = True),
    "patch": attr.label(mandatory = True, allow_single_file = [".patch"]),
    "patch_label": attr.string(mandatory = True),
    "test": attr.label(mandatory = True, cfg = _mutant_transition, aspects = [_test_invocation]),
    "test_args": attr.string_list(),
    "run_line": attr.string(mandatory = True),
    "message": attr.string(mandatory = True),
    "data_override": attr.label(allow_single_file = True),
    "data_override_env": attr.string(),
    "service_labels": attr.string_list(),
    "expected_env": attr.string_dict(),
    "expected_env_inherit": attr.string_list(),
    "_runner": attr.label(default = "//bazel:control_run.sh", allow_single_file = True),
    "_pins": attr.label(default = "//:bazel_pins"),
    "_allowlist_function_transition": attr.label(default = "@bazel_tools//tools/allowlists/function_transition_allowlist"),
}

_go_control_run_test = rule(
    implementation = _control_run_impl,
    attrs = _CONTROL_RUN_ATTRS,
    test = True,
)

_go_control_run = rule(
    implementation = _control_run_impl,
    attrs = _CONTROL_RUN_ATTRS | {
        "control_size": attr.string(),
        "control_timeout": attr.string(),
    },
    executable = True,
)

def _control_must_fail_impl(ctx):
    inner = ctx.attr.control
    info = inner[DefaultInfo]
    control = inner[_ControlRunInfo].name
    script = ctx.actions.declare_file(ctx.label.name + ".sh")
    ctx.actions.write(script, """#!/usr/bin/env bash
set -euo pipefail
cd "$TEST_SRCDIR/$TEST_WORKSPACE"
status=0
log=$(%s 2>&1) || status=$?
printf '%%s\\n' "$log"
[[ $status != 0 ]] && grep -Fxq -- %s <<<"$log"
""" % (_quote(info.files_to_run.executable.short_path), _quote("control %s: the test passed against the mutant" % control)), is_executable = True)
    return [
        DefaultInfo(executable = script, runfiles = ctx.runfiles(files = [info.files_to_run.executable]).merge(info.default_runfiles)),
        inner[RunEnvironmentInfo],
    ]

_control_must_fail_test = rule(
    implementation = _control_must_fail_impl,
    attrs = {"control": attr.label(mandatory = True, providers = [_ControlRunInfo])},
    test = True,
)

def _unrun(held, ran):
    return ["%s: only an apply or compile test applies it, and no test runs its mutant: add its go_control_run_test" % path for path in held if path not in ran]

def _control_run_inventory_test_impl(ctx):
    held = sorted([f.short_path for f in ctx.files.patches])
    ran = {}
    for run in ctx.attr.runs:
        ran.setdefault(run[ControlPatchInfo].patch.short_path, []).append(str(run.label))
    problems = _unrun(held, ran)
    for path in sorted(ran.keys()):
        if path not in held:
            problems.append("%s: a run test applies it, and the patches do not hold it" % path)
    if not held:
        problems.append("UNKNOWN: no patch found under %s, so no patch was checked" % ", ".join(ctx.attr.roots))
    planted = ctx.attr.roots[0] + "planted-with-no-run-test.patch"
    caught = _unrun(held + [planted], ran)
    if planted in held or planted in ran or len([line for line in caught if line.startswith(planted + ": ")]) != 1:
        problems.append("UNKNOWN: the check did not refuse the planted patch %s, which no test runs" % planted)
    if problems:
        body = "".join(["echo %s >&2\n" % _quote(problem) for problem in problems]) + "exit 1\n"
    else:
        body = "echo %s\necho %s\n" % (
            _quote("%d control patches under %s: each run against its mutant by %d run tests" % (len(held), ", ".join(ctx.attr.roots), len(ctx.attr.runs))),
            _quote("planted patch refused: " + [line for line in caught if line.startswith(planted + ": ")][0]),
        )
    script = ctx.actions.declare_file(ctx.label.name + ".sh")
    ctx.actions.write(script, "#!/usr/bin/env bash\n" + body, is_executable = True)
    return [DefaultInfo(executable = script)]

control_run_inventory_test = rule(
    implementation = _control_run_inventory_test_impl,
    attrs = {
        "runs": attr.label_list(mandatory = True, providers = [_ControlRunInfo, ControlPatchInfo], doc = "Each go_control_run_test of the patches."),
        "patches": attr.label_list(mandatory = True, allow_files = [".patch"], doc = "Every control patch under roots."),
        "roots": attr.string_list(mandatory = True, doc = "The directories of the patches, each ending in /."),
    },
    test = True,
    doc = "Every patch under roots has a go_control_run_test, which runs its mutant, not only an apply or compile test. A planted patch that no test runs must be refused, or the test fails.",
)

go_control_test_rule = _go_control_test
go_control_run_test_rule = _go_control_run_test
go_control_run_rule = _go_control_run
control_must_fail_test_rule = _control_must_fail_test
