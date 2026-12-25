"""go_patched_library: a Go library compiled from a copy of its sources with a patch applied.

patched_go_archive is the one apply-and-compile step of a patched Go library, which
go_patched_library and controls.bzl's go_control_test share. The patch applies to a copy of the
library's sources and embedded files, each at its path from the repository root, with the pinned
GNU patch (@patch) as `patch --batch --forward --fuzz=0 -p1`: no fuzz, so no hunk that `git apply`
refuses builds, and no reversal of a patch the library already holds. A patch that names a file the
library does not hold, or that adds or removes a file, fails, and so does a library with a file of
another repository, which a patch from the repository root cannot name. The copy compiles as the
library does: its own GoInfo with the patched files in place of its own, against the archives of
its dependencies that the graph already holds.
"""

load("@rules_go//go:def.bzl", "GoInfo", "go_context", "go_rule")
load("//bazel/control:defs.bzl", "apply_patch")

PATCH_ATTRS = {
    "_go_context_data": attr.label(default = Label("@rules_go//:go_context_data")),
    "_patch": attr.label(default = Label("@patch//:patch"), allow_single_file = True, cfg = "exec"),
}

def patched_go_archive(ctx, base, patch, who):
    """The Go library `base` compiled from a copy of its files with `patch` applied.

    The calling rule holds PATCH_ATTRS, and the copy goes under a directory of its target's name.

    Args:
      ctx: the calling rule's context.
      base: the go_library Target the patch changes.
      patch: the patch File, its paths from the repository root behind a/ and b/.
      who: the name each refusal of the apply opens with.

    Returns:
      The copy's GoInfo and its GoArchive.
    """
    info = base[GoInfo]
    patched = apply_patch(
        ctx,
        patch,
        info.srcs + info.embedsrcs,
        who = who,
        output_dir = ctx.label.name,
        tool = ctx.file._patch,
        tool_runfiles = ctx.attr._patch[DefaultInfo].default_runfiles.files,
        mnemonic = "GoPatch",
        progress_message = "%s: applying %s to a copy of %s" % (who, patch.short_path, base.label),
    )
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
    return go_info, go.archive(go, go_info)

def _go_patched_library_impl(ctx):
    go_info, archive = patched_go_archive(ctx, ctx.attr.base, ctx.file.patch, str(ctx.label))
    return [go_info, archive, DefaultInfo(files = depset([archive.data.export_file]))]

go_patched_library = go_rule(
    _go_patched_library_impl,
    attrs = PATCH_ATTRS | {
        "base": attr.label(mandatory = True, providers = [GoInfo], doc = "The go_library the patch changes."),
        "patch": attr.label(
            mandatory = True,
            allow_single_file = [".patch"],
            doc = "The patch, its paths from the repository root behind a/ and b/.",
        ),
    },
    doc = "The Go library `base` with `patch` applied (patched_go_archive), under base's import path and with base's dependencies: a binary that links it in place of base runs the code the patch plants.",
)
