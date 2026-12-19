"""gcloud_install: the worker image's Google Cloud SDK, as one layer.

gcloud_install(name, archive, components) runs gcloud-install.sh, with the bsdtar of tar.bzl's
toolchain, over `archive`, the SDK's release archive, and `components`, the components listing of
that release, which its install.sh reads in place of the channel's. It writes `<name>.tar.gz`, the
layer of /opt/google-cloud-sdk installed, configured and byte-compiled, and the two licence files
the notices read, as the output groups `sdk_license` and `python_license`. The action reads no
network.
"""

_TAR = "@tar.bzl//tar/toolchain:type"

def _gcloud_install_impl(ctx):
    bsdtar = ctx.toolchains[_TAR]
    layer = ctx.actions.declare_file(ctx.label.name + ".tar.gz")
    sdk_license = ctx.actions.declare_file(ctx.label.name + ".LICENSE")
    python_license = ctx.actions.declare_file(ctx.label.name + ".python-LICENSE.txt")
    ctx.actions.run_shell(
        command = 'bash "$@"',
        arguments = [
            ctx.file._script.path,
            bsdtar.tarinfo.binary.path,
            ctx.file.archive.path,
            ctx.file.components.path,
            layer.path,
            sdk_license.path,
            python_license.path,
        ],
        inputs = [ctx.file._script, ctx.file.archive, ctx.file.components],
        tools = bsdtar.default.files,
        outputs = [layer, sdk_license, python_license],
        env = bsdtar.tarinfo.default_env | {"PATH": "/usr/bin:/bin"},
        mnemonic = "GcloudInstall",
        progress_message = "Installing the Google Cloud SDK of %{label}",
    )
    return [
        DefaultInfo(files = depset([layer])),
        OutputGroupInfo(
            python_license = depset([python_license]),
            sdk_license = depset([sdk_license]),
        ),
    ]

gcloud_install = rule(
    implementation = _gcloud_install_impl,
    attrs = {
        "archive": attr.label(mandatory = True, allow_single_file = True, doc = "The SDK's release archive, google-cloud-sdk/ at its top."),
        "components": attr.label(mandatory = True, allow_single_file = True, doc = "The components listing of the archive's release."),
        "_script": attr.label(default = Label(":gcloud-install.sh"), allow_single_file = True),
    },
    toolchains = [_TAR],
    doc = "The layer of /opt/google-cloud-sdk, installed from archive with no network.",
)
