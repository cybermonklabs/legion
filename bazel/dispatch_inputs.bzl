"""Workspace files that fetch an older Dispatch release's build inputs from source."""

DISPATCH_RELEASE_RECIPE_FILES = {
    "downloader": Label("//bazel/go:module-proxy.sh"),
    "finalizer": Label("//bazel/bun:finalize-cyclic-bins.mjs"),
    "install_tar": Label("//packages/envoy/scripts:release-install-tar.sh"),
    "optional_check": Label("//bazel/bun:check-optional-packages.mjs"),
    "pinned": Label("//bazel/tools:go-module-pinned.sh"),
    "script": Label("//packages/envoy/scripts:release-source.sh"),
}
