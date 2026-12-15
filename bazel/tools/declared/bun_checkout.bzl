"""The bun_checkout tool of with_tools_test (//bazel/tools:defs.bzl): the declared Bun install.

It holds //:bun_install_inputs and its publisher, //bazel/tools:bun-checkout.sh, which with-tools.sh
runs before the test and `bazel run //bazel/tools:publish_bun_checkout` runs from a workflow step.
"""

TOOL = struct(
    files = {
        "LEGION_BUN_CHECKOUT_INSTALL": "@bun_checkout//:install",
        "LEGION_BUN_CHECKOUT_TOOL": "//bazel/tools:bun-checkout.sh",
    },
    data = ["//:bun_install_inputs"],
)
