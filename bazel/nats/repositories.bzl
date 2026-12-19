"""Pinned nats-server release binaries for Linux runtime tests."""

_NATS_ARCH = {
    "aarch64": "arm64",
    "amd64": "amd64",
    "arm64": "arm64",
    "x86_64": "amd64",
}

def _nats_server_release_impl(rctx):
    arch = _NATS_ARCH.get(rctx.os.arch)
    if rctx.os.name != "linux" or not arch:
        fail("nats_server_release: no Linux release for %s on %s" % (rctx.os.name, rctx.os.arch))
    version = rctx.attr.version
    sha256 = rctx.attr.sha256_amd64 if arch == "amd64" else rctx.attr.sha256_arm64
    if not sha256:
        fail("nats_server_release: no tarball SHA-256 for %s on %s" % (version, arch))
    base = "nats-server-v%s-linux-%s" % (version, arch)
    rctx.download_and_extract(
        url = "https://github.com/nats-io/nats-server/releases/download/v%s/%s.tar.gz" % (version, base),
        sha256 = sha256,
        stripPrefix = base,
    )
    rctx.file("BUILD.bazel", "exports_files([\"nats-server\"])\n")

nats_server_release = repository_rule(
    implementation = _nats_server_release_impl,
    attrs = {
        "sha256_amd64": attr.string(mandatory = True),
        "sha256_arm64": attr.string(mandatory = True),
        "version": attr.string(mandatory = True),
    },
    doc = "The host's nats-server release binary, extracted from a SHA-256-pinned Linux tarball.",
)
