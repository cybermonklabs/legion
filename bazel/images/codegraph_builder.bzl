"""Package the CodeGraph bases worker as a Linux amd64 OCI image."""

load("@rules_distroless//apt:defs.bzl", "dpkg_status")
load("@rules_oci//oci:defs.bzl", "oci_image")
load("@rules_pkg//pkg:mappings.bzl", "pkg_attributes", "pkg_files")
load("@rules_pkg//pkg:tar.bzl", "pkg_tar")
load("//bazel/go:static_binaries.bzl", "static_binaries")
load(":debian.bzl", "debian_layers")
load(":go_notices.bzl", "go_notices")
load(":oci_files.bzl", "image_account", "overlay_dpkg_status")

_BASE = "@base_debian_trixie_slim_linux_amd64"
_HOME = "/home/codegraph"

def codegraph_builder_image(name, binary):
    """Package the builder, its secrets broker client, and its system runtime."""
    runtime = name + "_runtime"
    layers = debian_layers(runtime, _BASE, {
        "amd64": "envoy_merge_window_debs_amd64",
        "arm64": "envoy_merge_window_debs_arm64",
    })
    dpkg_status(
        name = name + "_zstd_status",
        controls = ["@codegraph_builder_zstd//:control.tar.xz"],
    )
    overlay_dpkg_status(
        name = name + "_dpkg_status",
        base = ":" + runtime + "_status",
        added = ":" + name + "_zstd_status",
    )
    pkg_tar(
        name = name + "_zstd",
        create_parents = False,
        deps = ["@codegraph_builder_zstd//:data.tar.xz"],
        files = {":" + name + "_dpkg_status": "var/lib/dpkg/status"},
        mode = "0644",
    )
    image_account(
        name = name + "_user",
        base = _BASE,
        user = "codegraph",
        uid = 10001,
        home = _HOME,
        owned_dirs = [_HOME.lstrip("/")],
    )
    binaries = {
        binary: "codegraph-bases",
        "//packages/envoy/cmd/cipher": "agent-secrets",
    }
    static_binaries(name = name + "_bin", binaries = binaries)
    pkg_files(
        name = name + "_executable",
        srcs = [":" + name + "_bin"],
        renames = {":" + name + "_bin": "usr/local/bin"},
        attributes = pkg_attributes(mode = "0755", uid = 0, gid = 0),
    )
    go_notices(
        name = name + "_notices",
        binaries = list(binaries),
        collector = "//scripts:go-third-party-notices.sh",
        module = "packages/envoy",
        srcs = ["//:go_work", "//tools:pinned_go_licenses"],
    )
    pkg_files(
        name = name + "_notice_files",
        srcs = [":" + name + "_notices"],
        renames = {":" + name + "_notices": "usr/share/doc/legion/THIRD_PARTY_NOTICES"},
        attributes = pkg_attributes(mode = "0644", uid = 0, gid = 0),
    )
    pkg_tar(
        name = name + "_application",
        srcs = [":" + name + "_executable", ":" + name + "_notice_files"],
        create_parents = False,
    )
    oci_image(
        name = name,
        base = _BASE,
        entrypoint = ["/usr/local/bin/codegraph-bases"],
        env = {"HOME": _HOME, "SSL_CERT_FILE": "/etc/ssl/certs/ca-certificates.crt"},
        labels = {"org.opencontainers.image.source": "https://github.com/cybermonklabs/legion"},
        tars = layers[:-1] + [":" + name + suffix for suffix in ["_zstd", "_user", "_application"]],
        target_compatible_with = ["@platforms//cpu:x86_64", "@platforms//os:linux"],
        user = "10001:10001",
    )
