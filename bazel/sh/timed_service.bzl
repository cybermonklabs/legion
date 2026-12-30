"""timed_service_test: a service launcher with an optional deadline and command report.

The file loads only rules_itest. The calling macro supplies any deadline and report scripts as
attributes, so their macro definitions stay out of the rule class's bazel-diff hash.
"""

load("@rules_itest//:itest.bzl", "ServiceTestLauncherInfo")

def _timed_service_impl(ctx):
    service = ctx.attr.service
    launcher = service[ServiceTestLauncherInfo]
    runfiles = ctx.runfiles(files = [launcher.launcher]).merge(service[DefaultInfo].default_runfiles)
    environment = dict(launcher.environment)
    runner = launcher.launcher
    if ctx.executable.deadline_runner:
        runner = ctx.executable.deadline_runner
        runfiles = runfiles.merge(ctx.attr.deadline_runner[DefaultInfo].default_runfiles)
        if ctx.file.result_runner:
            runfiles = runfiles.merge(ctx.runfiles(files = [ctx.file.result_runner]))
            environment["LEGION_COMMAND_CASE"] = ctx.workspace_name + "/" + ctx.file.result_runner.short_path
    ctx.actions.symlink(output = ctx.outputs.executable, target_file = runner)
    return [DefaultInfo(runfiles = runfiles), RunEnvironmentInfo(
        environment = environment,
        inherited_environment = launcher.inherited_environment,
    )]

timed_service_test = rule(
    implementation = _timed_service_impl,
    test = True,
    attrs = {
        "service": attr.label(mandatory = True, providers = [ServiceTestLauncherInfo]),
        "deadline_runner": attr.label(executable = True, cfg = "target", allow_single_file = True),
        "result_runner": attr.label(allow_single_file = True),
        "data": attr.label_list(allow_files = True),
    },
)
