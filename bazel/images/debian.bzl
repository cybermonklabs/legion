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

_MERGED_USR = "bin sbin lib lib32 lib64 libx32"

def _merged_usr_layer_impl(ctx):
    tar = ctx.toolchains["@tar.bzl//tar/toolchain:type"]
    layer = ctx.actions.declare_file(ctx.label.name + ".tar")
    ctx.actions.run_shell(
        command = r"""
set -euo pipefail
listing=$("$1" --format=mtree --options='!all,!use-set,type,link' -cf - "@$2")
rewrite=()
for dir in $4; do
    top=$(printf '%s\n' "$listing" | awk -v name="./$dir" '$1 == name')
    if [ -z "$top" ] || [[ "$top" == *" type=dir"* ]]; then
        exact=(-s "|^\(\./\)\{0,1\}$dir$|\1usr/$dir|S")
    elif [[ "$top" == *" type=link"* && "$top " == *" link=usr/$dir "* ]]; then
        exact=(-s "|^\(\./\)\{0,1\}$dir$||S")
    else
        echo "$2: $top is neither a directory nor the base's usr/$dir link" >&2
        exit 1
    fi
    # A hard link's target is a member name, which -s rewrites too, so the link follows it.
    rewrite+=(-s "|^\(\./\)\{0,1\}$dir/|\1usr/$dir/|S" "${exact[@]}")
done
"$1" -cf "$3" "${rewrite[@]}" "@$2"
""",
        arguments = [tar.tarinfo.binary.path, ctx.file.packages.path, layer.path, _MERGED_USR],
        inputs = [ctx.file.packages],
        tools = tar.default.files,
        outputs = [layer],
        env = tar.tarinfo.default_env | {"PATH": "/usr/bin:/bin"},
        mnemonic = "DebianMergedUsrLayer",
    )
    return [DefaultInfo(files = depset([layer]))]

_merged_usr_layer = rule(
    implementation = _merged_usr_layer_impl,
    attrs = {"packages": attr.label(allow_single_file = [".tar"], mandatory = True)},
    toolchains = ["@tar.bzl//tar/toolchain:type"],
)

def _merged_usr_test_impl(ctx):
    tar = ctx.toolchains["@tar.bzl//tar/toolchain:type"]
    run = ctx.actions.declare_file(ctx.label.name + ".sh")
    ctx.actions.write(
        output = run,
        content = "#!/usr/bin/env bash\nexec bash %s %s '%s' %s %s\n" % (
            ctx.file._check.short_path,
            tar.tarinfo.binary.short_path,
            _MERGED_USR,
            ctx.file.packages.short_path,
            " ".join([layer.short_path for layer in ctx.files.layers]),
        ),
        is_executable = True,
    )
    runfiles = ctx.runfiles(files = [ctx.file._check, ctx.file.packages] + ctx.files.layers, transitive_files = tar.default.files)
    return [DefaultInfo(executable = run, runfiles = runfiles)]

_merged_usr_test = rule(
    implementation = _merged_usr_test_impl,
    attrs = {
        "layers": attr.label_list(allow_files = True, mandatory = True),
        "packages": attr.label(allow_single_file = [".tar"], mandatory = True),
        "_check": attr.label(default = "//bazel/images:merged-usr-check.sh", allow_single_file = True),
    },
    toolchains = ["@tar.bzl//tar/toolchain:type"],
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
        name = name + "_packages_unmapped",
        deps = [":" + name + "_data"],
        create_parents = False,
    )

    # Package directories must not replace the merged-/usr symlinks in the base.
    _merged_usr_layer(
        name = name + "_packages",
        packages = ":" + name + "_packages_unmapped",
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
        packages = ":" + name + "_packages_unmapped",
    )
    return layers
