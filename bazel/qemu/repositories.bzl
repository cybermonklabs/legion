"""qemu_plugin_header: QEMU's qemu-plugin.h at the pin packages.lock.json's plugin_header holds, the
header //bazel/qemu:insnwin builds the plugin against. The pin is that file's alone, which a remote
test's pod is to read too (the runner change theorem-labs/agent-infra#13936), so the Bazel build
and the pod build the plugin against one header."""

def _qemu_plugin_header_impl(rctx):
    header = json.decode(rctx.read(rctx.attr.lock))["plugin_header"]
    rctx.download(url = header["urls"], output = "qemu-plugin.h", sha256 = header["sha256"])
    rctx.file("BUILD.bazel", "exports_files([\"qemu-plugin.h\"], visibility = [\"//visibility:public\"])\n")

qemu_plugin_header = repository_rule(
    implementation = _qemu_plugin_header_impl,
    attrs = {
        "lock": attr.label(default = "//bazel/qemu:packages.lock.json", allow_single_file = True),
    },
    doc = "QEMU's qemu-plugin.h at packages.lock.json's plugin_header pin, checked by its sha256.",
)
