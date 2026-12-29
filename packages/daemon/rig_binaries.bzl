"""Collect the Go test executables of the skill-scenario rig.

By hand, label-texts.sh makes them with go test -c -tags e2e. The daemon's program then carries no order
of the API contract entries, which the one collected here does (rig_binary, internal/daemon/BUILD.bazel)."""

load("@rules_go//go:def.bzl", "GoArchive")

_WRAPPERS = ["bazel/sh/deadline.sh", "bazel/go/wrapper.sh", "bazel/tools/with-tools.sh", "bazel/go/service-test-run.sh"]

def _executable(target):
    executable = target[DefaultInfo].files_to_run.executable
    if executable == None:
        fail("%s is not an executable" % target.label)
    wrappers = [f.short_path for f in target[DefaultInfo].default_runfiles.files.to_list() if f.short_path in _WRAPPERS]
    if wrappers:
        fail("%s is a wrapper (%s in its runfiles), not the Go test binary the rig calls with test flags: use the inner Go test" % (target.label, ", ".join(wrappers)))
    return executable

def _untagged(ctx, target, name):
    """An empty file that exists only while no Go source of target in this repository names e2e."""
    sources = depset([
        f
        for package in target[GoArchive].transitive.to_list()
        if not package.label.workspace_name
        for f in package.srcs
        if f.is_source and f.extension == "go"
    ]).to_list()
    if not sources:
        fail("%s holds no Go source of this repository, so nothing shows that it needs no e2e tag" % target.label)
    listing = ctx.actions.declare_file("%s.%s.sources" % (ctx.label.name, name))
    ctx.actions.write(listing, "".join([f.path + "\n" for f in sources]))
    checked = ctx.actions.declare_file("%s.%s.untagged" % (ctx.label.name, name))
    ctx.actions.run(
        executable = ctx.executable._untagged_sources,
        arguments = ["e2e", name, listing.path, checked.path],
        inputs = sources + [listing],
        outputs = [checked],
        mnemonic = "RigUntaggedSources",
    )
    return checked

def _rig_binaries_impl(ctx):
    output = ctx.actions.declare_directory(ctx.label.name)
    args = ctx.actions.args()
    args.add(output.path)
    inputs = []
    for target, name in ctx.attr.binaries.items() + ctx.attr.untagged_binaries.items():
        executable = _executable(target)
        inputs.append(executable)
        args.add(name)
        args.add(executable)
    inputs.extend([_untagged(ctx, target, name) for target, name in ctx.attr.untagged_binaries.items()])
    ctx.actions.run_shell(
        command = 'out=$1; shift; mkdir -p "$out"; while [ "$#" -gt 0 ]; do cp -- "$2" "$out/$1"; shift 2; done',
        arguments = [args],
        inputs = inputs,
        outputs = [output],
        mnemonic = "RigTestBinaries",
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

rig_binaries = rule(
    implementation = _rig_binaries_impl,
    attrs = {
        "binaries": attr.label_keyed_string_dict(
            doc = "The executables with the names the rig gives them.",
        ),
        "untagged_binaries": attr.label_keyed_string_dict(
            doc = "Executables compiled without the e2e tag, the same code while no source of theirs names it: the build fails once one does.",
            providers = [GoArchive],
        ),
        "_untagged_sources": attr.label(
            default = "//packages/daemon:untagged-sources.sh",
            allow_single_file = True,
            cfg = "exec",
            executable = True,
        ),
    },
)
