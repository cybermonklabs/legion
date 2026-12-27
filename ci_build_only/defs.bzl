"""A test that builds its targets as `bazel build` does, and runs none of them."""

def _impl(ctx):
    script = ctx.actions.declare_file(ctx.label.name + ".sh")
    ctx.actions.write(script, "#!/bin/sh\nexit 0\n", is_executable = True)
    built = []
    for target in ctx.attr.targets:
        info = target[DefaultInfo]
        built.append(info.files)
        for runfiles in [info.default_runfiles, info.data_runfiles]:
            if runfiles:
                built.append(runfiles.files)
    return [DefaultInfo(executable = script, files = depset([script], transitive = built))]

built_test = rule(
    implementation = _impl,
    attrs = {"targets": attr.label_list(allow_files = True, mandatory = True)},
    test = True,
)
