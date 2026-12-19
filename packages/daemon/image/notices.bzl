"""image_notices: the worker image's THIRD_PARTY_NOTICES.

image_notices(name, files) runs notices.sh, with scripts/assemble-third-party-notices.sh, the bsdtar
of tar.bzl's toolchain and the version of the target's Python toolchain, the CPython azure-cli's
environment runs on, over `files`: each key is a target that gives one file, and its value the name
notices.sh reads that file by. It writes `<name>`, the notices file.
"""

_TAR = "@tar.bzl//tar/toolchain:type"
_PYTHON = "@rules_python//python:toolchain_type"

def _image_notices_impl(ctx):
    bsdtar = ctx.toolchains[_TAR]
    info = ctx.toolchains[_PYTHON].py3_runtime.interpreter_version_info
    out = ctx.actions.declare_file(ctx.label.name)
    args = ctx.actions.args()
    args.add_all([ctx.file._script, ctx.file._assemble, bsdtar.tarinfo.binary])
    args.add("%s.%s.%s" % (info.major, info.minor, info.micro))
    args.add(out)
    inputs = [ctx.file._script, ctx.file._assemble]
    for target, name in ctx.attr.files.items():
        files = target[DefaultInfo].files.to_list()
        if len(files) != 1:
            fail("image_notices %s: %s gives %d files, and the input %s takes one" % (ctx.label, target.label, len(files), name))
        args.add("%s=%s" % (name, files[0].path))
        inputs.append(files[0])
    ctx.actions.run_shell(
        command = 'bash "$@"',
        arguments = [args],
        inputs = inputs,
        tools = bsdtar.default.files,
        outputs = [out],
        env = bsdtar.tarinfo.default_env | {"PATH": "/usr/bin:/bin"},
        mnemonic = "ImageNotices",
        progress_message = "Assembling the notices of %{label}",
    )
    return [DefaultInfo(files = depset([out]))]

image_notices = rule(
    implementation = _image_notices_impl,
    attrs = {
        "files": attr.label_keyed_string_dict(mandatory = True, allow_files = True, doc = "Each input, by the name notices.sh reads it by."),
        "_assemble": attr.label(default = Label("//scripts:assemble-third-party-notices.sh"), allow_single_file = True),
        "_script": attr.label(default = Label(":notices.sh"), allow_single_file = True),
    },
    toolchains = [_TAR, _PYTHON],
    doc = "The worker image's THIRD_PARTY_NOTICES, every text it assembles a declared input.",
)
