"""Fetch the locked Debian additions to an OCI base."""

load("@rules_distroless//apt:defs.bzl", "dpkg_status")
load("@rules_distroless//distroless:defs.bzl", "cacerts")
load("@rules_pkg//pkg:tar.bzl", "pkg_tar")
load(":oci_files.bzl", "oci_file", "overlay_dpkg_status")

_ARCHES = {
    "amd64": "@platforms//cpu:x86_64",
    "arm64": "@platforms//cpu:aarch64",
}

def _debian_image_debs_impl(ctx):
    locked = json.decode(ctx.read(ctx.attr.lock))[ctx.attr.arch]
    data = []
    controls = []
    ca = None
    for deb in locked:
        name = deb["name"]
        archive = name + ".deb"
        ctx.download(deb["urls"], archive, sha256 = deb["sha256"])
        ctx.extract(archive, name)
        ctx.delete(archive)
        members = ctx.path(name).readdir()
        for prefix, manifest in [("data.tar", data), ("control.tar", controls)]:
            matches = [name + "/" + entry.basename for entry in members if entry.basename.startswith(prefix)]
            if len(matches) != 1:
                fail("%s %s: expected one %s member, got %s" % (name, deb["version"], prefix, matches))
            manifest.append(matches[0])
        if name == "ca-certificates":
            ca = data[-1]
    if ca == None:
        fail("%s %s: ca-certificates is missing from the image lock" % (ctx.attr.lock, ctx.attr.arch))
    ctx.file("BUILD.bazel", "\n".join([
        'package(default_visibility = ["//visibility:public"])',
        'filegroup(name = "data", srcs = %s)' % repr(data),
        'filegroup(name = "controls", srcs = %s)' % repr(controls),
        'filegroup(name = "ca", srcs = %s)' % repr([ca]),
    ]) + "\n")

debian_image_debs = repository_rule(
    implementation = _debian_image_debs_impl,
    attrs = {
        "arch": attr.string(mandatory = True, values = _ARCHES.keys()),
        "lock": attr.label(allow_single_file = True, mandatory = True),
    },
)

def _merged_usr_layer_impl(ctx):
    tar = ctx.toolchains["@tar.bzl//tar/toolchain:type"]
    layer = ctx.actions.declare_file(ctx.label.name + ".tar")
    ctx.actions.run_shell(
        command = r"""
set -euo pipefail
tar=$1
layer=$2
shift 2
rewrite=(-s '|^\./||S')
for dir in bin sbin lib lib32 lib64 libx32; do
    rewrite+=(
        -s "|^$dir/|usr/$dir/|S"
        -s "|^$dir$|usr/$dir|S"
    )
done
archives=()
for package in "$@"; do
    archives+=("@$package")
done
"$tar" -cf "$layer" "${rewrite[@]}" "${archives[@]}"
""",
        arguments = [tar.tarinfo.binary.path, layer.path] + [package.path for package in ctx.files.packages],
        inputs = ctx.files.packages,
        tools = tar.default.files,
        outputs = [layer],
        env = tar.tarinfo.default_env,
        mnemonic = "DebianMergedUsrLayer",
    )
    return [DefaultInfo(files = depset([layer]))]

_merged_usr_layer = rule(
    implementation = _merged_usr_layer_impl,
    attrs = {"packages": attr.label(allow_files = True, mandatory = True)},
    toolchains = ["@tar.bzl//tar/toolchain:type"],
)

def debian_layers(name, base, repos):
    """Make the package payload, trust bundle and combined dpkg status layers."""
    for target in ["data", "controls", "ca"]:
        native.alias(
            name = name + "_" + target,
            actual = select({constraint: "@" + repos[arch] + "//:" + target for arch, constraint in _ARCHES.items()}),
        )

    # Normalize before combining packages so the layer has one header per canonical path.
    _merged_usr_layer(
        name = name + "_packages_mapped",
        packages = ":" + name + "_data",
    )
    pkg_tar(
        name = name + "_packages",
        deps = [":" + name + "_packages_mapped"],
        create_parents = False,
    )
    cacerts(
        name = name + "_cacerts",
        package = ":" + name + "_ca",
    )
    dpkg_status(
        name = name + "_added_status",
        controls = [":" + name + "_controls"],
    )
    oci_file(
        name = name + "_base_status",
        image = base,
        path = "/var/lib/dpkg/status",
    )
    overlay_dpkg_status(
        name = name + "_status",
        base = ":" + name + "_base_status",
        added = ":" + name + "_added_status",
    )
    pkg_tar(
        name = name + "_metadata",
        files = {":" + name + "_status": "var/lib/dpkg/status"},
        mode = "0644",
        create_parents = False,
    )
    return [":" + name + suffix for suffix in ["_packages", "_cacerts", "_metadata"]]
