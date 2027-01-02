"""Run a content scan over the workspace sources and publish only its report to tests."""

def _tree_scan_impl(ctx):
    if not ctx.files.srcs:
        fail("%s: no files to scan" % ctx.label)
    srcs = ctx.attr.srcs[DefaultInfo].files
    report = ctx.actions.declare_file(ctx.label.name + ".tsv")
    files = ctx.actions.args()
    files.add_all(srcs)
    files.use_param_file("@%s", use_always = True)
    files.set_param_file_format("multiline")
    ctx.actions.run(
        executable = ctx.file._python,
        arguments = [ctx.file.scan.path, report.path, files],
        inputs = depset([ctx.file.scan, ctx.file._python], transitive = [srcs, ctx.attr._python_files[DefaultInfo].files]),
        outputs = [report],
        mnemonic = "ScanWorkspaceSources",
        execution_requirements = {"block-network": "1"},
    )
    return [DefaultInfo(files = depset([report]), runfiles = ctx.runfiles(files = [report]))]

tree_scan = rule(
    implementation = _tree_scan_impl,
    attrs = {
        "scan": attr.label(allow_single_file = [".py"], mandatory = True),
        "srcs": attr.label(mandatory = True),
        "_python": attr.label(default = "@python_3_11//:python3", allow_single_file = True, cfg = "exec"),
        "_python_files": attr.label(default = "@python_3_11//:files", cfg = "exec"),
    },
)
