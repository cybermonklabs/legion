"""The Debian packages of an image, as layers over a pulled base: apt_set, deb_index, deb_layer and
dpkg_db.

rules_distroless 0.9.4 resolves a set from a dated snapshot, and its hub's `:flat` is the data tars
with a dpkg status of the set's own packages, which over a base would replace the base's status.
These rules read the set the closure patch's packages.bzl lists instead
(bazel/patches/rules_distroless-closure-packages.patch), with any rows of debs fetched outside the
resolver, and compute what the base already holds from the base's own status:

- apt_set(name, packages, pgdg_rows, target_compatible_with) makes the one target each apt
  consumer reads, a deb_index. `packages` is a packages.bzl's PACKAGES, keyed by Debian
  architecture; `pgdg_rows`, keyed the same way, lists repositories of plain deb rows, each with a
  `:data` and a `:control` target, by label alone: a row's name and version are its control's, so
  a row's version has one home, its fetch, and moving it needs no edit here. The target picks the
  target platform's packages, amd64 for x86_64 and arm64 for arm64, and is Linux's alone; a set
  of one architecture names that CPU in `target_compatible_with`, so another CPU skips the target
  rather than finding no packages for it.
- deb_index writes index.tsv (name, version, data tar, control tar; sorted by name) and returns it
  with every tar. Its two dicts key each data tar and each control tar by the same value, so no
  position pairs them, and its action fails, naming the labels, on a control whose package is not
  its value's, a value one dict alone holds, a control of another architecture and a name twice
  (deb-index.sh).
- deb_layer(name, apt_set, base_status, path_filters, modes, modes_file): the data tars of the
  packages the base does not hold at their version, merged-/usr rewritten and path-filtered
  (deb-layer.sh).
- dpkg_db(name, apt_set, base_status): the dpkg status and info files an install of those packages
  over the base leaves (dpkg-db.sh).

`base_status` and `path_filters` are files of the base, read with base_file (defs.bzl). Each action
runs the bsdtar of tar.bzl's toolchain.
"""

_TAR = "@tar.bzl//tar/toolchain:type"

# Each Debian architecture an image builds for, and the CPU of its Bazel platforms.
CPUS = {
    "amd64": "@platforms//cpu:x86_64",
    "arm64": "@platforms//cpu:arm64",
}

def _cpu_select(values):
    """A select over the CPU of each Debian architecture values is keyed by."""
    unknown = [architecture for architecture in values if architecture not in CPUS]
    if unknown:
        fail("architectures %s have no CPU here; these rules know %s" % (unknown, sorted(CPUS)))
    return select({CPUS[architecture]: value for architecture, value in values.items()})

def _run(ctx, script, arguments, inputs, outputs, mnemonic):
    bsdtar = ctx.toolchains[_TAR]
    ctx.actions.run_shell(
        command = 'bash "$@"',
        arguments = [script.path, bsdtar.tarinfo.binary.path] + arguments,
        inputs = depset([script], transitive = [inputs]),
        tools = bsdtar.default.files,
        outputs = outputs,
        env = bsdtar.tarinfo.default_env | {"PATH": "/usr/bin:/bin"},
        mnemonic = mnemonic,
        progress_message = "%s %%{label}" % mnemonic,
    )

def _deb_index_impl(ctx):
    lines = []
    for side, entries in (("data", ctx.attr.datas), ("control", ctx.attr.controls)):
        for target, value in entries.items():
            files = target.files.to_list()
            if len(files) != 1:
                fail("deb_index %s: %s gives %d files, and a %s tar is one" % (ctx.label, target.label, len(files), side))
            lines.append("\t".join([side, value, str(target.label), files[0].path]))
    manifest = ctx.actions.declare_file(ctx.label.name + ".manifest")
    ctx.actions.write(manifest, "\n".join(lines) + "\n")
    index = ctx.actions.declare_file(ctx.label.name + "/index.tsv")
    tars = depset(transitive = [t.files for t in list(ctx.attr.datas) + list(ctx.attr.controls)])
    _run(
        ctx,
        ctx.file._script,
        [ctx.attr.architecture, manifest.path, index.path],
        depset([manifest], transitive = [tars]),
        [index],
        "DebIndex",
    )
    return [
        DefaultInfo(files = depset([index], transitive = [tars])),
        OutputGroupInfo(index = depset([index])),
    ]

deb_index = rule(
    implementation = _deb_index_impl,
    attrs = {
        "architecture": attr.string(mandatory = True, doc = "The Debian architecture of the set; a control may also be all."),
        "controls": attr.label_keyed_string_dict(allow_files = True, doc = "Each control tar, by the value of its data tar."),
        "datas": attr.label_keyed_string_dict(allow_files = True, doc = "Each data tar, by `<name> <version>`, or `row:<label>` for a row."),
        "_script": attr.label(default = Label("//bazel/image:deb-index.sh"), allow_single_file = True),
    },
    toolchains = [_TAR],
    doc = "index.tsv of a set of Debian packages, each control checked against its data tar's value.",
)

def apt_set(name, packages, pgdg_rows = {}, target_compatible_with = [], **kwargs):
    """The deb_index of a packages.bzl's PACKAGES and of rows, for the target platform's CPU.

    Args:
      name: the target's name.
      packages: PACKAGES of a dependency set's packages.bzl, keyed by Debian architecture.
      pgdg_rows: the label of each row's repository, keyed by Debian architecture; each holds a
        `:data` and a `:control` target.
      target_compatible_with: the constraints the target holds beside Linux, such as the one CPU
        whose architecture packages holds.
      **kwargs: passed to deb_index.
    """
    unknown = [architecture for architecture in pgdg_rows if architecture not in packages]
    if unknown:
        fail("apt_set %s: pgdg_rows has architectures %s that packages has not" % (name, unknown))
    datas = {}
    controls = {}
    for architecture, entries in packages.items():
        datas[architecture] = {entry["data"]: entry["name"] + " " + entry["version"] for entry in entries}
        controls[architecture] = {entry["control"]: entry["name"] + " " + entry["version"] for entry in entries}
        for row in pgdg_rows.get(architecture, []):
            label = native.package_relative_label(row)
            datas[architecture][label.same_package_label("data")] = "row:" + str(label)
            controls[architecture][label.same_package_label("control")] = "row:" + str(label)
    deb_index(
        name = name,
        architecture = _cpu_select({architecture: architecture for architecture in packages}),
        controls = _cpu_select(controls),
        datas = _cpu_select(datas),
        target_compatible_with = ["@platforms//os:linux"] + target_compatible_with,
        **kwargs
    )

def _digits(text, allowed):
    return text != "" and all([c in allowed for c in text.elems()])

def _is_mode(value):
    """Whether value is `<octal mode>`, of three or four digits, or `<octal mode> <uid>:<gid>`."""
    mode, space, owner = value.partition(" ")
    if len(mode) not in (3, 4) or not _digits(mode, "01234567"):
        return False
    uid, _, gid = owner.partition(":")
    return not space or (_digits(uid, "0123456789") and _digits(gid, "0123456789"))

def _deb_layer_impl(ctx):
    index = [f for f in ctx.files.apt_set if f.basename == "index.tsv"]
    if len(index) != 1:
        fail("deb_layer %s: %s gives no one index.tsv; name an apt_set" % (ctx.label, ctx.attr.apt_set.label))
    modes = ctx.actions.declare_file(ctx.label.name + ".modes")
    lines = []
    for path, value in sorted(ctx.attr.modes.items()):
        if not _is_mode(value):
            fail("deb_layer %s: modes gives %s %r; give `<octal mode>`, of three or four digits, or `<octal mode> <uid>:<gid>` with numeric ids" % (ctx.label, path, value))
        lines.append("%s\t%s\n" % (path, value))
    ctx.actions.write(modes, "".join(lines))
    out = ctx.actions.declare_file(ctx.label.name + ".tar.gz")
    filters = ctx.file.path_filters
    modes_file = ctx.file.modes_file
    _run(
        ctx,
        ctx.file._script,
        [index[0].path, ctx.file.base_status.path, filters.path if filters else "-", modes.path, modes_file.path if modes_file else "-", out.path],
        depset([ctx.file.base_status, modes] + ([filters] if filters else []) + ([modes_file] if modes_file else []), transitive = [ctx.attr.apt_set[DefaultInfo].files]),
        [out],
        "DebLayer",
    )
    return [DefaultInfo(files = depset([out]))]

deb_layer = rule(
    implementation = _deb_layer_impl,
    attrs = {
        "apt_set": attr.label(mandatory = True, doc = "The apt_set whose packages the layer holds."),
        "base_status": attr.label(mandatory = True, allow_single_file = True, doc = "The base's /var/lib/dpkg/status."),
        "modes": attr.string_dict(doc = "By absolute path, the mode the layer gives that path in place of its package's, `<octal mode>` of three or four digits, or that mode and an owner and group, `<octal mode> <uid>:<gid>` with numeric ids; a value of another form fails. rules_distroless runs no install script, so modes gives a path what its package's install script would, such as by chown or dpkg-statoverride."),
        "modes_file": attr.label(allow_single_file = True, doc = "A file of `<absolute path>\\t<octal mode>` and `<absolute path>\\t<octal mode> <uid>:<gid>` lines, and blank ones, each applied as modes applies its entry. It holds the modes a build computes, such as a group id an install script's addgroup picked, since a relock rewrites lock files and refresh outputs and never a BUILD file. The action reads it, so a line of another form fails the action, naming its number, and a path the file names twice or modes names too fails it, naming the path."),
        "path_filters": attr.label(allow_single_file = True, doc = "The base's dpkg path filters, such as /etc/dpkg/dpkg.cfg.d/docker."),
        "_script": attr.label(default = Label("//bazel/image:deb-layer.sh"), allow_single_file = True),
    },
    toolchains = [_TAR],
    doc = "A layer of the data of every package of apt_set that the base does not hold at its version.",
)

def _dpkg_db_impl(ctx):
    index = [f for f in ctx.files.apt_set if f.basename == "index.tsv"]
    if len(index) != 1:
        fail("dpkg_db %s: %s gives no one index.tsv; name an apt_set" % (ctx.label, ctx.attr.apt_set.label))
    out = ctx.actions.declare_file(ctx.label.name + ".tar.gz")
    _run(
        ctx,
        ctx.file._script,
        [index[0].path, ctx.file.base_status.path, out.path],
        depset([ctx.file.base_status], transitive = [ctx.attr.apt_set[DefaultInfo].files]),
        [out],
        "DpkgDb",
    )
    return [DefaultInfo(files = depset([out]))]

dpkg_db = rule(
    implementation = _dpkg_db_impl,
    attrs = {
        "apt_set": attr.label(mandatory = True, doc = "The apt_set whose packages the database records."),
        "base_status": attr.label(mandatory = True, allow_single_file = True, doc = "The base's /var/lib/dpkg/status."),
        "_script": attr.label(default = Label("//bazel/image:dpkg-db.sh"), allow_single_file = True),
    },
    toolchains = [_TAR],
    doc = "A layer of the dpkg status and info files an install of apt_set's packages over the base leaves.",
)
