"""Read files from a single-platform OCI layout without running a container."""

load("@rules_pkg//pkg:mappings.bzl", "pkg_attributes", "pkg_files", "pkg_mkdirs")
load("@rules_pkg//pkg:tar.bzl", "pkg_tar")

_TAR = "@tar.bzl//tar/toolchain:type"
_JQ = "@aspect_bazel_lib//lib:jq_toolchain_type"

def _run_on_layout(ctx, script, out, arguments):
    tar = ctx.toolchains[_TAR]
    jq = ctx.toolchains[_JQ].jqinfo.bin
    image = ctx.attr.image[DefaultInfo]
    layout = ctx.file.image
    if not layout.is_directory:
        fail("%s needs an OCI layout directory" % ctx.label)
    ctx.actions.run_shell(
        command = 'bash "$@"',
        arguments = [script.path, tar.tarinfo.binary.path, jq.path, layout.path] + arguments,
        inputs = depset([script, layout], transitive = [image.default_runfiles.files]),
        outputs = [out],
        tools = depset([jq], transitive = [tar.default.files]),
        env = tar.tarinfo.default_env | {"PATH": "/usr/bin:/bin"},
        mnemonic = "OCIFile",
    )
    return [DefaultInfo(files = depset([out]))]

def _oci_file_impl(ctx):
    if not ctx.attr.path.startswith("/"):
        fail("%s needs an absolute path" % ctx.label)
    out = ctx.actions.declare_file(ctx.label.name)
    return _run_on_layout(ctx, ctx.file._read, out, [ctx.attr.path, out.path])

oci_file = rule(
    implementation = _oci_file_impl,
    attrs = {
        "image": attr.label(allow_single_file = True, mandatory = True),
        "path": attr.string(mandatory = True),
        "_read": attr.label(default = "//bazel/images:oci-file.sh", allow_single_file = True),
    },
    toolchains = [_TAR, _JQ],
)

def _oci_layer_files_impl(ctx):
    out = ctx.actions.declare_file(ctx.label.name + ".tar")
    return _run_on_layout(ctx, ctx.file._select, out, [out.path] + ctx.attr.paths)

oci_layer_files = rule(
    implementation = _oci_layer_files_impl,
    attrs = {
        "image": attr.label(
            allow_single_file = True,
            doc = "An OCI layout of one platform and one layer, such as a Debian base.",
            mandatory = True,
        ),
        "paths": attr.string_list(
            allow_empty = False,
            doc = "Patterns of the entries to keep, without a leading slash. A * also matches a slash, and a directory keeps what is under it.",
            mandatory = True,
        ),
        "_select": attr.label(default = "//bazel/images:oci-layer-files.sh", allow_single_file = True),
    },
    toolchains = [_TAR, _JQ],
    doc = "A layer with only the named entries of an image's one layer, each with its bytes, owner and mode.",
)

def _overlay_dpkg_status_impl(ctx):
    tar = ctx.toolchains[_TAR]
    out = ctx.actions.declare_file(ctx.label.name)
    ctx.actions.run_shell(
        command = """
set -euo pipefail
added=$(mktemp)
trap 'rm -f "$added"' EXIT
"$1" -xOf "$2" ./var/lib/dpkg/status > "$added"
# Replace an upgraded package's stanza rather than giving scanners two versions.
awk 'BEGIN {RS=""; ORS="\\n\\n"}
    { if (!match($0, /(^|\\n)Package: [^\\n]+/)) exit 1; name = substr($0, RSTART, RLENGTH); sub(/^\\n/, "", name) }
    FILENAME == ARGV[1] {added[name]=1; print; next}
    !(name in added) {print}' "$added" "$3" > "$4"
""",
        arguments = [tar.tarinfo.binary.path, ctx.file.added.path, ctx.file.base.path, out.path],
        inputs = [ctx.file.added, ctx.file.base],
        tools = tar.default.files,
        outputs = [out],
        env = tar.tarinfo.default_env | {"PATH": "/usr/bin:/bin"},
        mnemonic = "MergeDpkgStatus",
    )
    return [DefaultInfo(files = depset([out]))]

overlay_dpkg_status = rule(
    implementation = _overlay_dpkg_status_impl,
    attrs = {
        "added": attr.label(allow_single_file = True, mandatory = True),
        "base": attr.label(allow_single_file = True, mandatory = True),
    },
    toolchains = [_TAR],
)

def image_account(name, base, user, uid, home, owned_dirs, dir_mode = "0755"):
    """Add a non-login account and its owned directories without changing the base accounts."""
    for file in ["passwd", "group"]:
        oci_file(name = name + "_base_" + file, image = base, path = "/etc/" + file)
    passwd = name + ".passwd"
    group = name + ".group"
    native.genrule(
        name = name + "_account",
        srcs = [":" + name + "_base_passwd", ":" + name + "_base_group"],
        outs = [passwd, group],
        cmd = """
set -eu
awk -F: -v name='{user}' -v id='{uid}' '$$1 == name || $$3 == id {{exit 1}}' $(location :{name}_base_passwd) $(location :{name}_base_group)
cat $(location :{name}_base_passwd) > $(location :{passwd})
printf '%s\\n' '{user}:x:{uid}:{uid}::{home}:/usr/sbin/nologin' >> $(location :{passwd})
cat $(location :{name}_base_group) > $(location :{group})
printf '%s\\n' '{user}:x:{uid}:' >> $(location :{group})
""".format(name = name, user = user, uid = uid, home = home, passwd = passwd, group = group),
    )
    pkg_files(
        name = name + "_account_files",
        srcs = [passwd, group],
        attributes = pkg_attributes(mode = "0644", uid = 0, gid = 0),
        prefix = "etc",
        renames = {passwd: "passwd", group: "group"},
    )
    sources = [":" + name + "_account_files"]
    if owned_dirs:
        pkg_mkdirs(
            name = name + "_owned_dirs",
            attributes = pkg_attributes(mode = dir_mode, uid = uid, gid = uid),
            dirs = owned_dirs,
        )
        sources.append(":" + name + "_owned_dirs")
    pkg_tar(
        name = name,
        srcs = sources,
        create_parents = False,
    )
