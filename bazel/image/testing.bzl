"""tool_binary: the bsdtar or jq the rules of bazel/image run, from its toolchain, as one file.

A test that drives one of those rules' scripts with planted inputs runs it with the same binary the
rule's action runs, which it names by $(rlocationpath).
"""

_TOOLCHAINS = {
    "bsdtar": "@tar.bzl//tar/toolchain:type",
    "jq": "@aspect_bazel_lib//lib:jq_toolchain_type",
}

def _tool_binary_impl(ctx):
    toolchain = ctx.toolchains[_TOOLCHAINS[ctx.attr.tool]]
    binary = toolchain.tarinfo.binary if ctx.attr.tool == "bsdtar" else toolchain.jqinfo.bin
    return [DefaultInfo(files = depset([binary]), runfiles = ctx.runfiles([binary]))]

tool_binary = rule(
    implementation = _tool_binary_impl,
    attrs = {"tool": attr.string(mandatory = True, values = sorted(_TOOLCHAINS))},
    toolchains = _TOOLCHAINS.values(),
    doc = "The binary of the bsdtar or jq toolchain, as one file.",
)
