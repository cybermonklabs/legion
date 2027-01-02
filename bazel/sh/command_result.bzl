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
