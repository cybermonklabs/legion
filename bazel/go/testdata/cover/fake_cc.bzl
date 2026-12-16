"""fake_cc_toolchain_config: a C toolchain for analysis only; nothing runs its tools."""

load("@rules_cc//cc:cc_toolchain_config_lib.bzl", "tool_path")
load("@rules_cc//cc:defs.bzl", "CcToolchainConfigInfo")
load("@rules_cc//cc/common:cc_common.bzl", "cc_common")

_TOOLS = ["gcc", "ld", "ar", "cpp", "gcov", "nm", "objdump", "strip"]

def _fake_cc_toolchain_config_impl(ctx):
    return cc_common.create_cc_toolchain_config_info(
        ctx = ctx,
        toolchain_identifier = "cover-test-binary-fake-" + ctx.label.name,
        host_system_name = "local",
        target_system_name = "local",
        target_cpu = "k8",
        target_libc = "unknown",
        compiler = "gcc",
        abi_version = "unknown",
        abi_libc_version = "unknown",
        tool_paths = [tool_path(name = name, path = ctx.attr.bin + "/" + name) for name in _TOOLS],
    )

fake_cc_toolchain_config = rule(
    implementation = _fake_cc_toolchain_config_impl,
    attrs = {
        "bin": attr.string(mandatory = True, doc = "The directory of the tools the toolchain names."),
    },
    provides = [CcToolchainConfigInfo],
)
