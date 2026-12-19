"""omp_home: Oh My Pi's first run in the worker image, as one layer.

omp_home(name, omp, plugins) runs omp-home.sh, with the bsdtar of tar.bzl's toolchain, over `omp`,
the Oh My Pi binary the image ships, and `plugins`, the archive of the Oh My Pi plugins' install. It
writes `<name>.tar.gz`, the layer of what Oh My Pi's plugin link and first config read leave under
/home/legion, and, as the output group `cpu`, `<name>.cpu.txt`: the model and AVX2 flag of the
processor the action ran on, and the native module it extracted, which must be the AVX2 one the
image ships.
"""

_TAR = "@tar.bzl//tar/toolchain:type"

def _omp_home_impl(ctx):
    bsdtar = ctx.toolchains[_TAR]
    layer = ctx.actions.declare_file(ctx.label.name + ".tar.gz")
    cpu = ctx.actions.declare_file(ctx.label.name + ".cpu.txt")
    ctx.actions.run_shell(
        command = 'bash "$@"',
        arguments = [
            ctx.file._script.path,
            bsdtar.tarinfo.binary.path,
            ctx.file.omp.path,
            ctx.file.plugins.path,
            layer.path,
            cpu.path,
        ],
        inputs = [ctx.file._script, ctx.file.omp, ctx.file.plugins],
        tools = bsdtar.default.files,
        outputs = [layer, cpu],
        env = bsdtar.tarinfo.default_env | {"PATH": "/usr/bin:/bin"},
        mnemonic = "OmpHome",
        progress_message = "Running Oh My Pi's first run for %{label}",
    )
    return [
        DefaultInfo(files = depset([layer])),
        OutputGroupInfo(cpu = depset([cpu])),
    ]

omp_home = rule(
    implementation = _omp_home_impl,
    attrs = {
        "omp": attr.label(mandatory = True, allow_single_file = True, doc = "The Oh My Pi binary the image ships."),
        "plugins": attr.label(mandatory = True, allow_single_file = True, doc = "The archive of the Oh My Pi plugins' install, node_modules/ at its top."),
        "_script": attr.label(default = Label(":omp-home.sh"), allow_single_file = True),
    },
    toolchains = [_TAR],
    doc = "The layer of /home/legion as Oh My Pi's first run leaves it, with the AVX2 native module.",
)
