"""listener_variant: the listener linked from a shared main archive with one test's linker settings.

Each of the listener's test executables differs from the others only by main package variables
(x_defs). listener_variant links the archive of a go_binary built with the same tags and race mode
and no linker overrides, so the main package compiles once for each such program, not once for
each executable. It lives apart from test_groups.bzl, which holds only the test groups that
bazel/go/go_name_lists.py reads.
"""

load("@rules_go//go:def.bzl", "GoArchive", "go_context")
load("//bazel/go:variant.bzl", "go_variant_rule", "program_attr")

def _listener_variant_impl(ctx):
    base = ctx.attr.program[GoArchive]
    go = go_context(ctx, importpath = base.data.importpath, importmap = base.data.importmap)
    if base.source.mode != go.mode:
        fail("%s must use the same Go settings as %s" % (ctx.label, ctx.attr.program.label))
    if base.source.x_defs:
        fail("%s must not set linker definitions" % ctx.attr.program.label)
    for key, value in ctx.attr.x_defs.items():
        if not key.startswith("main.") or "$" in value:
            fail("%s needs a literal value for a main package variable: %s" % (ctx.label, key))
    fields = {field: getattr(base, field) for field in dir(base) if field not in ("to_json", "to_proto")}
    fields["x_defs"] = base.x_defs | ctx.attr.x_defs
    program = ctx.attr.program[DefaultInfo]
    original = program.files_to_run.executable
    extension = "." + original.extension if original.extension else ""
    executable = go.declare_file(go, path = ctx.label.name, ext = extension)
    go.link(
        go,
        archive = GoArchive(**fields),
        executable = executable,
        version_file = ctx.version_file,
        info_file = ctx.info_file,
    )
    runtime = [file for file in program.default_runfiles.files.to_list() if file != original]
    return [DefaultInfo(executable = executable, runfiles = ctx.runfiles(files = runtime).merge(base.runfiles))]

listener_variant = go_variant_rule(
    _listener_variant_impl,
    attrs = {
        "program": program_attr(doc = "The listener compiled with these build tags and no linker overrides."),
        "x_defs": attr.string_dict(mandatory = True),
    },
    executable = True,
    doc = "Link the shared listener archive with one test's main package variables.",
)
