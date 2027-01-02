load("@bazel_skylib//lib:shell.bzl", "shell")

COMMAND_RESULT = "//bazel/sh:command-result.sh"
COMMAND_RESULT_ATTRS = {"_command_result": attr.label(default = Label(COMMAND_RESULT), allow_single_file = True)}

def _runfile(ctx, file):
    path = file.short_path
    return path[3:] if path.startswith("../") else ctx.workspace_name + "/" + path

def command_result(ctx, runner, runfiles = None):
    wrapper = ctx.file._command_result
    executable = ctx.actions.declare_file(ctx.label.name + ".command-result.sh")
    ctx.actions.write(
        executable,
        '#!/usr/bin/env bash\nexec "${TEST_SRCDIR:?}/"%s %s "$@"\n' % (shell.quote(_runfile(ctx, wrapper)), shell.quote(_runfile(ctx, runner))),
        is_executable = True,
    )
    files = ctx.runfiles(files = [wrapper, runner])
    if runfiles != None:
        files = files.merge(runfiles)
    return DefaultInfo(executable = executable, runfiles = files)

def _command_rule_test_impl(ctx):
    test = ctx.attr.command
    result = command_result(ctx, ctx.executable.command, test[DefaultInfo].default_runfiles)

    # The command's own environment (its env and env_inherit): a shell test reads its data paths there.
    return [result, test[RunEnvironmentInfo]] if RunEnvironmentInfo in test else [result]

_command_rule_test = rule(
    implementation = _command_rule_test_impl,
    attrs = {"command": attr.label(executable = True, cfg = "target", mandatory = True)} | COMMAND_RESULT_ATTRS,
    test = True,
)

def command_rule_test(test, name, tags = [], size = None, timeout = None, target_compatible_with = [], **kwargs):
    attributes = dict(size = size, timeout = timeout, target_compatible_with = target_compatible_with)
    test(name = name + "_command", tags = tags + ["manual"], **(attributes | kwargs))
    _command_rule_test(name = name, command = ":" + name + "_command", tags = tags, **attributes)
