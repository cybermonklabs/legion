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

_TAR = "@tar.bzl//tar/toolchain:type"

# The top-level directories the bookworm and trixie bases link into /usr.
_MERGED_USR = "bin sbin lib lib64"

def _merged_usr_tar_impl(ctx):
    tar = ctx.toolchains[_TAR]
    out = ctx.actions.declare_file(ctx.label.name + ".tar")
    ctx.actions.run_shell(
        command = 'bash "$@"',
        arguments = [ctx.file._move.path, tar.tarinfo.binary.path, _MERGED_USR, ctx.file.src.path, out.path],
        inputs = [ctx.file._move, ctx.file.src],
        tools = tar.default.files,
        outputs = [out],
        env = tar.tarinfo.default_env | {"PATH": "/usr/bin:/bin"},
        mnemonic = "MergedUsrTar",
    )
    return [DefaultInfo(files = depset([out]))]

_merged_usr_tar = rule(
    implementation = _merged_usr_tar_impl,
    attrs = {
        "src": attr.label(allow_single_file = [".tar"], mandatory = True),
        "_move": attr.label(default = "//bazel/images:merged-usr.sh", allow_single_file = True),
    },
    toolchains = [_TAR],
)

def _merged_usr_test_impl(ctx):
    tar = ctx.toolchains[_TAR]
    run = ctx.actions.declare_file(ctx.label.name + ".sh")
    ctx.actions.write(
        output = run,
        content = "#!/usr/bin/env bash\nexec bash %s %s '%s' %s\n" % (
            ctx.file._check.short_path,
            tar.tarinfo.binary.short_path,
            _MERGED_USR,
            " ".join([layer.short_path for layer in ctx.files.layers]),
        ),
        is_executable = True,
    )
    runfiles = ctx.runfiles(files = [ctx.file._check] + ctx.files.layers, transitive_files = tar.default.files)
    return [DefaultInfo(executable = run, runfiles = runfiles)]

_merged_usr_test = rule(
    implementation = _merged_usr_test_impl,
    attrs = {
        "layers": attr.label_list(allow_files = True, mandatory = True),
        "_check": attr.label(default = "//bazel/images:merged-usr-check.sh", allow_single_file = True),
    },
    toolchains = [_TAR],
    test = True,
)

def debian_layers(name, base, repos):
    """Make the package payload, trust bundle and combined dpkg status layers."""
    for target in ["data", "controls", "ca"]:
        native.alias(
            name = name + "_" + target,
            actual = select({constraint: "@" + repos[arch] + "//:" + target for arch, constraint in _ARCHES.items()}),
        )
    pkg_tar(
        name = name + "_debian_paths",
        deps = [":" + name + "_data"],
        create_parents = False,
    )
    _merged_usr_tar(
        name = name + "_packages",
        src = ":" + name + "_debian_paths",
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
    layers = [":" + name + suffix for suffix in ["_packages", "_cacerts", "_metadata"]]
    _merged_usr_test(
        name = name + "_merged_usr_test",
        size = "small",
        layers = layers,
    )
    return layers
