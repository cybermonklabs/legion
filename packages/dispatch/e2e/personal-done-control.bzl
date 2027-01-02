def _control_settings(_settings, attr):
    return {
        "//bazel/control:library": attr.library,
        "//bazel/control:patch": attr.patch,
    }

_control = transition(
    implementation = _control_settings,
    inputs = [],
    outputs = ["//bazel/control:library", "//bazel/control:patch"],
)

def _control_binary(ctx):
    targets = ctx.attr.binary
    target = targets[0] if type(targets) == "list" else targets
    files = target[DefaultInfo].files.to_list()
    if len(files) != 1:
        fail("%s: one executable or binary directory required" % ctx.label)
    source = files[0]
    member = ctx.attr.member
    if source.is_directory != bool(member):
        fail("%s: name an executable member only for a binary directory" % ctx.label)
    executable = ctx.actions.declare_file(ctx.label.name)
    ctx.actions.run_shell(
        command = "cp -- \"$1\" \"$2\" && chmod +x \"$2\"",
        arguments = [source.path + ("/" + member if member else ""), executable.path],
        env = {"PATH": "/usr/bin:/bin"},
        inputs = [source],
        outputs = [executable],
    )
    return [DefaultInfo(files = depset([executable]), runfiles = ctx.runfiles(files = [executable]))]

personal_done_control_binary = rule(
    implementation = _control_binary,
    attrs = {
        "binary": attr.label(cfg = _control, mandatory = True),
        "library": attr.string(mandatory = True),
        "member": attr.string(),
        "patch": attr.string(mandatory = True),
        "_allowlist_function_transition": attr.label(default = "@bazel_tools//tools/allowlists/function_transition_allowlist"),
    },
)

_WrapperInputs = provider(fields = ["data", "env", "tags"])

def _wrapper_inputs_impl(_target, ctx):
    return [_WrapperInputs(
        data = [dep.label for dep in getattr(ctx.rule.attr, "data", [])],
        env = getattr(ctx.rule.attr, "env", {}),
        tags = getattr(ctx.rule.attr, "tags", []),
    )]

_wrapper_inputs = aspect(implementation = _wrapper_inputs_impl)

def _check_wrapper_inventory(ctx):
    rig = ctx.attr.rig
    errors = []
    if "ci-inner" in rig[_WrapperInputs].tags:
        errors.append("%s is a directly invoked fixture, not a ci-inner wrapper" % rig.label)
    for wrapper in ctx.attr.wrappers:
        inputs = wrapper[_WrapperInputs]
        if rig.label not in inputs.data:
            errors.append("%s does not declare the daemon fixture %s" % (wrapper.label, rig.label))
        configured = inputs.env.get("BUN_RUNNER_RUNFILE_ONLY_PERSONAL_DONE_DAEMON", "")
        if configured != ("$(rlocationpath //%s:%s)" % (rig.label.package, rig.label.name)):
            errors.append("%s does not resolve the runfile for %s" % (wrapper.label, rig.label))
    return [AnalysisTestResultInfo(success = not errors, message = "\n".join(errors))]

personal_done_wrapper_inventory_test = rule(
    implementation = _check_wrapper_inventory,
    analysis_test = True,
    attrs = {
        "rig": attr.label(aspects = [_wrapper_inputs], mandatory = True),
        "wrappers": attr.label_list(aspects = [_wrapper_inputs], mandatory = True),
    },
    test = True,
)
