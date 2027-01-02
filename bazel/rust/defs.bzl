"""program_test: a test that runs a test program, which another target builds, with the test's own arguments.

Several test targets can then share one program, which is compiled and linked once: each target starts it with a filter
that lets in its own tests alone, so each still has a process of its own. The program's target carries no tag of the
tests, so its compile may run wherever Bazel sends other compiles; a tag such as `no-remote` holds only for the test.
"""

def _program_test_impl(ctx):
    ctx.actions.symlink(output = ctx.outputs.executable, target_file = ctx.executable.program, is_executable = True)
    return [
        DefaultInfo(runfiles = ctx.attr.program[DefaultInfo].default_runfiles),
        ctx.attr.program[RunEnvironmentInfo],
    ]

program_test = rule(
    implementation = _program_test_impl,
    test = True,
    attrs = {
        "program": attr.label(mandatory = True, executable = True, cfg = "target", doc = "The test program, with its runfiles."),
    },
    doc = "Runs a test program that another target builds, with the arguments of this target.",
)
