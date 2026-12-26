"""Expose the system Python that LEGION_PLATFORM fingerprints for CI."""

def _python_impl(ctx):
    python = ctx.which("python3")
    if python == None:
        fail("the test platform must provide python3")
    ctx.watch(python.realpath)
    ctx.symlink(python.realpath, "python3")
    ctx.file("BUILD.bazel", 'exports_files(["python3"], visibility = ["//visibility:public"])')

platform_python = repository_rule(
    implementation = _python_impl,
    environ = ["PATH"],
    local = True,
)
