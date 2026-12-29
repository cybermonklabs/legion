"""static_binaries: one directory of Go binaries, each built with cgo off, under the names a caller
runs them by.

A test that runs prebuilt Go programs from one directory (the Dispatch browser suite's harness
takes the server, the broker's commands and natsd from DISPATCH_E2E_BROKER_BIN_DIR) names this
target in its data, so a change to any package one of them imports reaches the test, and the
test's key holds the binaries' bytes. Each go_binary, or go_test whose binary a test runs as a
program, is built in a configuration with @rules_go//go/config:pure set, as `CGO_ENABLED=0 go
build` builds: the binary links no C library, so one built on a runner runs in a job's container
too, whichever wrote it to the remote cache.
"""

def _pure_impl(settings, attr):
    return {
        "@rules_go//go/config:pure": True,
        "@rules_go//go/config:tags": sorted(depset(settings["@rules_go//go/config:tags"] + attr.configuration_tags).to_list()),
    }

_pure = transition(
    implementation = _pure_impl,
    inputs = ["@rules_go//go/config:tags"],
    outputs = ["@rules_go//go/config:pure", "@rules_go//go/config:tags"],
)

def _static_binaries_impl(ctx):
    output = ctx.actions.declare_directory(ctx.label.name)
    args = ctx.actions.args()
    args.add(output.path)
    executables = []
    named = {}
    for target, name in ctx.attr.binaries.items():
        executable = target[DefaultInfo].files_to_run.executable
        if executable == None or "/" in name:
            fail("%s: %s must be one executable, named %r with no /" % (ctx.label, target.label, name))
        if name in named:
            fail("%s: %s and %s are both named %r; the second would replace the first" % (ctx.label, named[name], target.label, name))
        named[name] = target.label
        executables.append(executable)
        args.add(name)
        args.add(executable)
    ctx.actions.run_shell(
        command = 'out=$1; shift; mkdir -p "$out"; while [ "$#" -gt 0 ]; do cp -- "$2" "$out/$1"; shift 2; done',
        arguments = [args],
        inputs = executables,
        outputs = [output],
        mnemonic = "StaticBinaries",
        progress_message = "Collecting the static Go binaries of %{label}",
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

static_binaries = rule(
    implementation = _static_binaries_impl,
    attrs = {
        "binaries": attr.label_keyed_string_dict(
            mandatory = True,
            doc = "Each go_binary or go_test, and the file name its binary takes in the directory.",
        ),
        "configuration_tags": attr.string_list(
            doc = "Additional Go build tags of each binary. A third-party package takes only those that docs/testing/running-tests-with-bazel.md says reach it.",
        ),
        "_allowlist_function_transition": attr.label(
            default = "@bazel_tools//tools/allowlists/function_transition_allowlist",
        ),
    },
    cfg = _pure,
    doc = "A directory of the binaries, each built with cgo off and named as given.",
)
