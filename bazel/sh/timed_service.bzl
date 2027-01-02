"""timed_service_test: a service launcher run under //bazel/sh:deadline.sh (bazel/sh/defs.bzl).

The file loads only rules_itest, so no edit of another .bzl file of this repository changes the
rule class's hash in bazel-diff. It stays in package //bazel/sh, whose deadline.sh its _deadline
attribute names.
"""

load("@rules_itest//:itest.bzl", "ServiceTestLauncherInfo")

def _timed_service_impl(ctx):
    ctx.actions.symlink(output = ctx.outputs.executable, target_file = ctx.executable._deadline)
    service = ctx.attr.service
    launcher = service[ServiceTestLauncherInfo]
    runfiles = ctx.runfiles(files = [launcher.launcher]).merge(service[DefaultInfo].default_runfiles)
    runfiles = runfiles.merge(ctx.attr._deadline[DefaultInfo].default_runfiles)
    return [DefaultInfo(runfiles = runfiles), RunEnvironmentInfo(
        environment = launcher.environment,
        inherited_environment = launcher.inherited_environment,
    )]

timed_service_test = rule(
    implementation = _timed_service_impl,
    test = True,
    attrs = {
        "service": attr.label(mandatory = True, providers = [ServiceTestLauncherInfo]),
        "data": attr.label_list(allow_files = True),
        "_deadline": attr.label(default = "//bazel/sh:deadline.sh", executable = True, cfg = "target", allow_single_file = True),
    },
)
