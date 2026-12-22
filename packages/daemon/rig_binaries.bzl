"""Collect the skill-scenario rig's Go test executables with the e2e tag."""

# The scripts a wrapped Go test's public executable runs (bazel/go/defs.bzl): the deadline and check
# wrappers, the with_tools_test of a part that names tools (bazel/tools/with-tools.sh) and the
# service runner of a part that starts services (bazel/go/service-test-run.sh). The rig calls each
# executable with test flags, which a wrapper reads as its own arguments, so a wrapper is refused.
_WRAPPERS = ["bazel/sh/deadline.sh", "bazel/go/wrapper.sh", "bazel/tools/with-tools.sh", "bazel/go/service-test-run.sh"]

def _rig_binaries_impl(ctx):
    output = ctx.actions.declare_directory(ctx.label.name)
    args = ctx.actions.args()
    args.add(output.path)
    inputs = []
    for target, name in ctx.attr.binaries.items():
        executable = target[DefaultInfo].files_to_run.executable
        if executable == None:
            fail("%s is not an executable" % target.label)
        wrappers = [f.short_path for f in target[DefaultInfo].default_runfiles.files.to_list() if f.short_path in _WRAPPERS]
        if wrappers:
            fail("%s is a wrapper (%s in its runfiles), not the Go test binary the rig calls with test flags: give the part deadline = 0, no check, no tools and services = []" % (target.label, ", ".join(wrappers)))
        inputs.append(executable)
        args.add(name)
        args.add(executable)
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
        "binaries": attr.label_keyed_string_dict(mandatory = True),
    },
)
