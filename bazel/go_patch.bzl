"""go_patched_library: a Go library compiled from a copy of its sources with a patch applied.

The patch applies to a copy of the library's sources and embedded files by bazel/control/defs.bzl's
apply_control, as a control patch does: a patch that needs fuzz, that names a file the library does
not hold, or that adds or removes a file, fails. The copy compiles as the library does: its own
GoInfo with the patched files in place of its own, against the archives of its dependencies that the
graph already holds.

controls.bzl's go_control_test holds the same compile step of its own. Every Go target's hash holds
bazel/control/defs.bzl, and every control's holds controls.bzl, so a step they shared with this file
would make each change here select them all in CI.
"""

load("@rules_go//go:def.bzl", "GoInfo", "go_context", "go_rule")
load("//bazel/control:defs.bzl", "apply_control")

def _go_patched_library_impl(ctx):
    info = ctx.attr.base[GoInfo]
    patched = apply_control(ctx, ctx.file.patch, info.srcs + info.embedsrcs)
    fields = {name: getattr(info, name) for name in dir(info) if name not in ("to_json", "to_proto")}
    fields.update(
        label = ctx.label,
        name = ctx.label.name,
        srcs = [patched[f] for f in info.srcs],
        embedsrcs = [patched[f] for f in info.embedsrcs],
        cover = depset(),
    )
    go_info = GoInfo(**fields)
    go = go_context(ctx, importpath = info.importpath, importmap = info.importmap)
    archive = go.archive(go, go_info)
    return [go_info, archive, DefaultInfo(files = depset([archive.data.export_file]))]

go_patched_library = go_rule(
    _go_patched_library_impl,
    attrs = {
        "base": attr.label(mandatory = True, providers = [GoInfo], doc = "The go_library the patch changes."),
        "patch": attr.label(
            mandatory = True,
            allow_single_file = [".patch"],
            doc = "The patch, its paths from the repository root behind a/ and b/.",
        ),
        "_go_context_data": attr.label(default = Label("@rules_go//:go_context_data")),
    },
    doc = "The Go library `base` with `patch` applied, under base's import path and with base's dependencies: a binary that links it in place of base runs the code the patch makes.",
)
