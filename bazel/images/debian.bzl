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
    rules = [
        'load(%r, "debian_package_tar")' % str(Label("//bazel/images:debian.bzl")),
        'package(default_visibility = ["//visibility:public"])',
    ]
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
            member = matches[0]

            # Ubuntu ships Zstandard members, which rules_pkg does not accept.
            # Normalize data and control members to a common format, including
            # ca-certificates' payload.
            if member.endswith(".tar.zst"):
                target = name + "_" + prefix.split(".")[0]
                rules.append("debian_package_tar(name = %r, src = %r)" % (target, member))
                member = ":" + target
            manifest.append(member)
        if name == "ca-certificates":
            ca = data[-1]
    if ca == None:
        fail("%s %s: ca-certificates is missing from the image lock" % (ctx.attr.lock, ctx.attr.arch))
    ctx.file("BUILD.bazel", "\n".join(rules + [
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

_TAR = "@tar.bzl//tar/toolchain:type"

def _debian_package_tar_impl(ctx):
    tar = ctx.toolchains[_TAR]
    archive = ctx.actions.declare_file(ctx.label.name + ".tar")
    ctx.actions.run_shell(
        command = 'bash "$@"',
        arguments = [ctx.file._script.path, tar.tarinfo.binary.path, ctx.file.src.path, archive.path],
        inputs = [ctx.file._script, ctx.file.src],
        tools = tar.default.files,
        outputs = [archive],
        env = tar.tarinfo.default_env | {"PATH": "/usr/bin:/bin"},
        mnemonic = "DebianPackageTar",
    )
    return [DefaultInfo(files = depset([archive]))]

debian_package_tar = rule(
    implementation = _debian_package_tar_impl,
    attrs = {
        "src": attr.label(allow_single_file = [".tar.zst"], mandatory = True),
        "_script": attr.label(default = Label("//bazel/images:debian-tar.sh"), allow_single_file = True),
    },
    toolchains = [_TAR],
    doc = "Normalize a Debian package's Zstandard member to a nonempty uncompressed tar.",
)

def _merged_usr_layer_impl(ctx):
    tar = ctx.toolchains[_TAR]
    layer = ctx.actions.declare_file(ctx.label.name + ".tar")
    ctx.actions.run_shell(
        command = 'bash "$@"',
        arguments = [ctx.file._script.path, tar.tarinfo.binary.path, ctx.file.packages.path, layer.path],
        inputs = [ctx.file._script, ctx.file.packages],
        tools = tar.default.files,
        outputs = [layer],
        env = tar.tarinfo.default_env | {"PATH": "/usr/bin:/bin"},
        mnemonic = "DebianMergedUsrLayer",
    )
    return [DefaultInfo(files = depset([layer]))]

_merged_usr_layer = rule(
    implementation = _merged_usr_layer_impl,
    attrs = {
        "packages": attr.label(allow_single_file = [".tar"], mandatory = True),
        "_script": attr.label(default = "//bazel/images:merged-usr-layer.sh", allow_single_file = True),
    },
    toolchains = [_TAR],
)

def debian_layers(name, base, repos):
    """Make the package payload, trust bundle and combined dpkg status layers."""
    for target in ["data", "controls", "ca"]:
        native.alias(
            name = name + "_" + target,
            actual = select({constraint: "@" + repos[arch] + "//:" + target for arch, constraint in _ARCHES.items()}),
        )
    pkg_tar(
        name = name + "_packages_unmapped",
        deps = [":" + name + "_data"],
        create_parents = False,
    )
    _merged_usr_layer(
        name = name + "_packages_mapped",
        packages = ":" + name + "_packages_unmapped",
    )

    # The move into usr/ can repeat a path, which Docker refuses in a layer; pkg_tar keeps the first entry of each.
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
