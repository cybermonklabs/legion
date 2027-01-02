"""The license file of the Go SDK selected from the root go.mod."""

load("@go_host_compatible_sdk_label//:defs.bzl", "HOST_COMPATIBLE_SDK")

def _go_sdk_license_impl(ctx):
    root = ctx.path(ctx.attr.sdk_root).dirname
    ctx.file("LICENSE", ctx.read(root.get_child("LICENSE")), executable = False)
    ctx.file("BUILD.bazel", 'exports_files(["LICENSE"])\n')

go_sdk_license = repository_rule(
    implementation = _go_sdk_license_impl,
    attrs = {
        "sdk_root": attr.label(default = HOST_COMPATIBLE_SDK.same_package_label("ROOT"), allow_single_file = True),
    },
)
