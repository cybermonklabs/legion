"""Workspace files used when Bazel assembles an older Dispatch release from source."""

DISPATCH_RELEASE_RECIPE_FILES = {
    "downloader": Label("//bazel/go:module-proxy.sh"),
    "finalizer": Label("//bazel/bun:finalize-cyclic-bins.mjs"),
    "install_tar": Label("//packages/envoy/scripts:release-install-tar.sh"),
    "pinned": Label("//bazel/tools:go-module-pinned.sh"),
}
