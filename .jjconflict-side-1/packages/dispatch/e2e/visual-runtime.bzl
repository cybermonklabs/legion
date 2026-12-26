"""Extract the renderer that drew the visual baselines without starting a container."""

def _visual_runtime_impl(ctx):
    output = ctx.actions.declare_file(ctx.label.name + ".tar")
    ctx.actions.run_shell(
        command = 'exec python3 "$1" "$2" "$3"',
        arguments = [ctx.file._extract.path, ctx.file.image.path, output.path],
        inputs = [ctx.file._extract, ctx.file.image],
        outputs = [output],
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "VisualBrowserRuntime",
        progress_message = "Extracting the pinned Dispatch screenshot renderer",
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

visual_runtime = rule(
    implementation = _visual_runtime_impl,
    attrs = {
        "image": attr.label(allow_single_file = True, mandatory = True),
        "_extract": attr.label(default = ":e2e/visual-runtime.py", allow_single_file = True),
    },
    doc = "Extracts Chromium, its browser libraries and fonts from the pinned Playwright image.",
)
