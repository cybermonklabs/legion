"""tar_src: GNU tar's source as the worker image builds it, with its build system regenerated.

tar_src(name, orig, debian, apply_patches, patches, autoconf, automake) runs tar-src.sh, which
unpacks Ubuntu's two source files of tar, applies Ubuntu's series and this repository's patches,
regenerates the build system and the test suite with GNU autoconf and automake built from
`autoconf` and `automake` inside the action, and writes:
- `regen/tree`, the regenerated source;
- `regen/configure`, which runs that tree's configure in the tree.
The tar targets take the two as `lib_source`, so rules_foreign_cc's root is `regen`: its in-place
copy gives `$BUILD_TMPDIR/configure` and `$BUILD_TMPDIR/tree`, and configure runs in the tree.
make and m4 are rules_foreign_cc's toolchains', and bsdtar is tar.bzl's.
"""

_MAKE = "@rules_foreign_cc//toolchains:make_toolchain"
_M4 = "@rules_foreign_cc//toolchains:m4_toolchain"
_TAR = "@tar.bzl//tar/toolchain:type"

def _version(file):
    # Each tar source row's http_file names its file <version>/<file>.
    return file.dirname.rpartition("/")[2]

def _root(target):
    files = target[DefaultInfo].files.to_list()
    root = None
    for file in files:
        if root == None or root.startswith(file.dirname):
            root = file.dirname
    for file in files:
        if not file.dirname.startswith(root):
            fail("%s: %s is outside %s, the folder of its other files" % (target.label, file.path, root))
    return root

def _only_dir(files, attr):
    dirs = {file.dirname: True for file in files}
    if len(dirs) != 1:
        fail("%s's files are in %d folders, not one: %s" % (attr, len(dirs), ", ".join(dirs.keys())))
    return dirs.keys()[0]

def _tool(tool_info):
    return [target[DefaultInfo].files_to_run for target in tool_info.tools]

def _tar_src_impl(ctx):
    version = _version(ctx.file.orig)
    if _version(ctx.file.debian) != version:
        fail("the orig file's version is %s, but the debian file's is %s" % (version, _version(ctx.file.debian)))
    make = ctx.toolchains[_MAKE].data
    m4 = ctx.toolchains[_M4].data
    bsdtar = ctx.toolchains[_TAR]
    tree = ctx.actions.declare_directory("regen/tree")
    wrapper = ctx.actions.declare_file("regen/configure")
    ctx.actions.run_shell(
        command = 'sh "$@"',
        arguments = [
            ctx.file._script.path,
            tree.path,
            wrapper.path,
            version,
            ctx.file.orig.path,
            ctx.file.debian.path,
            ctx.file.apply_patches.path,
            _only_dir(ctx.files.patches, "patches"),
            _root(ctx.attr.autoconf),
            _root(ctx.attr.automake),
            make.path,
            m4.env["M4"],
            bsdtar.tarinfo.binary.path,
        ],
        inputs = depset(
            [ctx.file._script, ctx.file.orig, ctx.file.debian, ctx.file.apply_patches] + ctx.files.patches,
            transitive = [ctx.attr.autoconf[DefaultInfo].files, ctx.attr.automake[DefaultInfo].files, bsdtar.default.files],
        ),
        tools = _tool(make) + _tool(m4),
        outputs = [tree, wrapper],
        env = bsdtar.tarinfo.default_env | {"PATH": "/usr/bin:/bin"},
        mnemonic = "TarSrc",
        progress_message = "Regenerating GNU tar's build system for %{label}",
    )
    return [DefaultInfo(files = depset([tree, wrapper]))]

tar_src = rule(
    implementation = _tar_src_impl,
    attrs = {
        "apply_patches": attr.label(mandatory = True, allow_single_file = True, doc = "packages/daemon/docker/tar/apply-patches.sh."),
        "autoconf": attr.label(mandatory = True, allow_files = True, doc = "GNU autoconf's unpacked source, its configure at the top."),
        "automake": attr.label(mandatory = True, allow_files = True, doc = "GNU automake's unpacked source, its configure at the top."),
        "debian": attr.label(mandatory = True, allow_single_file = True, doc = "Ubuntu's debian.tar.xz of tar, named <version>/<file>."),
        "orig": attr.label(mandatory = True, allow_single_file = True, doc = "Ubuntu's orig.tar.xz of tar, named <version>/<file>."),
        "patches": attr.label(mandatory = True, allow_files = [".patch"], doc = "The patches apply-patches.sh applies after Ubuntu's series, in one folder."),
        "_script": attr.label(default = Label(":tar-src.sh"), allow_single_file = True),
    },
    toolchains = [_MAKE, _M4, _TAR],
    doc = "GNU tar's patched source with its build system and test suite regenerated, and a configure that runs in it.",
)
