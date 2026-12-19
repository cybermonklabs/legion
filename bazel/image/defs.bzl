"""base_file: one file of an image, as its layers leave it.

A rule that builds on a pulled base image reads some of the base's own files: its dpkg status, its
dpkg path filters, its accounts. No rule of rules_oci reads a file out of an image, so base_file
extracts one: `image` is a target whose one output is the OCI layout of one platform's image (a
pull's repository, which rules_oci's alias picks for the target platform, or an oci_image), and
`path` the file's absolute path. The action reads the layers in the manifest's order with the
bsdtar of tar.bzl's toolchain, applies each layer's whiteouts to the layers below it, and fails,
naming the path, when no layer leaves a regular file there (bazel/image/base-file.sh).
"""

_TAR = "@tar.bzl//tar/toolchain:type"
_JQ = "@aspect_bazel_lib//lib:jq_toolchain_type"

def _base_file_impl(ctx):
    layouts = ctx.files.image
    if len(layouts) != 1 or not layouts[0].is_directory:
        fail("base_file %s: %s must give one directory, an OCI layout, and gives %s" % (ctx.label, ctx.attr.image.label, [f.short_path for f in layouts]))
    if not ctx.attr.path.startswith("/"):
        fail("base_file %s: path %r is not absolute" % (ctx.label, ctx.attr.path))
    bsdtar = ctx.toolchains[_TAR]
    jq = ctx.toolchains[_JQ].jqinfo.bin
    out = ctx.actions.declare_file(ctx.label.name)
    ctx.actions.run_shell(
        command = 'bash "$@"',
        arguments = [ctx.file._script.path, bsdtar.tarinfo.binary.path, jq.path, layouts[0].path, ctx.attr.path, out.path],
        inputs = layouts + [ctx.file._script],
        tools = depset([jq], transitive = [bsdtar.default.files]),
        outputs = [out],
        env = bsdtar.tarinfo.default_env | {"PATH": "/usr/bin:/bin"},
        mnemonic = "BaseFile",
        progress_message = "Reading %s out of %s for %%{label}" % (ctx.attr.path, ctx.attr.image.label),
    )
    return [DefaultInfo(files = depset([out]))]

base_file = rule(
    implementation = _base_file_impl,
    attrs = {
        "image": attr.label(mandatory = True, allow_files = True, doc = "A target whose one output is one platform's OCI layout."),
        "path": attr.string(mandatory = True, doc = "The file's absolute path in the image."),
        "_script": attr.label(default = Label("//bazel/image:base-file.sh"), allow_single_file = True),
    },
    toolchains = [_TAR, _JQ],
    doc = "The file at path in image, as the image's layers leave it.",
)
