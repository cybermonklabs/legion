"""go_sdk_command: a command of the Go SDK go.work selects, built from that SDK's source.

The SDK ships no prebuilt test2json (go1.27.3's pkg/tool has none), so `go tool test2json` builds
one before it runs it, into the go command's build cache: in a test, whose cache is empty, about
20 s and 280 MB of memory a run. A Go test's check (bazel/go/defs.bzl, `check`) converts the test's
log, the output of a test binary rules_go ran with -test.v=test2json, to test2json events with
//bazel/go:test2json instead. The gofmt tool (bazel/tools/defs.bzl) is //bazel/tools:gofmt, the
SDK's gofmt built the same way, which a target names rather than the runner's gofmt. Here one
action builds each command and Bazel keeps the binary, so a target that holds it runs it from its
runfiles and runs no go command.

The action runs the SDK's go with that SDK as GOROOT, a build cache in a temporary directory of its
own, no module proxy (the SDK's commands build from its own source and vendored modules), no go
env file, workspace or toolchain switch, and builds for the target platform without cgo and with
-trimpath, so the binary depends on the SDK alone.
"""

_BUILD = """set -eu
go=$PWD/$1 goroot=$PWD/$2 out=$PWD/$3 command=$4
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cd "$tmp"
export HOME="$tmp" GOROOT="$goroot" GOCACHE="$tmp/cache" GOPATH="$tmp/path" GOENV=off GOFLAGS='' \\
  GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off
"$go" build -trimpath -o "$out" "$command"
"""

def _go_sdk_command_impl(ctx):
    toolchain = ctx.toolchains["@rules_go//go:toolchain"]
    sdk = toolchain.sdk
    binary = ctx.actions.declare_file(ctx.label.name)
    ctx.actions.run_shell(
        outputs = [binary],
        inputs = depset([sdk.root_file, sdk.package_list], transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers]),
        tools = [sdk.go],
        command = _BUILD,
        arguments = [sdk.go.path, sdk.root_file.dirname, binary.path, ctx.attr.command],
        # PATH for mktemp and rm, a constant, as bazel/go/module_proxy.bzl's action has it: the
        # client's PATH would key the action on the runner's directories.
        env = {
            "CGO_ENABLED": "0",
            "GOARCH": toolchain.default_goarch,
            "GOOS": toolchain.default_goos,
            "PATH": "/usr/bin:/bin",
        },
        mnemonic = "GoSdkCommand",
        progress_message = "Building the Go SDK's %s %%{label}" % ctx.attr.command,
    )
    return [DefaultInfo(executable = binary, files = depset([binary]), runfiles = ctx.runfiles(files = [binary]))]

go_sdk_command = rule(
    implementation = _go_sdk_command_impl,
    attrs = {
        "command": attr.string(mandatory = True, doc = "The SDK's package to build, such as cmd/test2json."),
    },
    executable = True,
    toolchains = ["@rules_go//go:toolchain"],
    doc = "A command of the Go SDK, built from that SDK's source for the target platform.",
)
