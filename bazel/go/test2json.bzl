"""go_test2json: the test2json command of the Go SDK go.work selects, built from that SDK's source.

A Go test's check (bazel/go/defs.bzl, `check`) converts the test's log, the output of a test binary
rules_go ran with -test.v=test2json, to test2json events with it. The SDK holds no prebuilt
test2json (go1.27.3's pkg/tool has none), so `go tool test2json` builds one before it runs it, into
the go command's build cache: in a test, whose cache is empty, about 20 s and 280 MB of memory a
run. Here one action builds it and Bazel keeps the binary, so a check that holds this target in its
data runs it from its runfiles and runs no go command.

The action runs the SDK's go with that SDK as GOROOT, a build cache in a temporary directory of its
own, no module proxy (cmd/test2json builds from the SDK's own source and vendored modules), no go
env file, workspace or toolchain switch, and builds for the target platform without cgo and with
-trimpath, so the binary depends on the SDK alone.
"""

_BUILD = """set -eu
go=$PWD/$1 goroot=$PWD/$2 out=$PWD/$3
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cd "$tmp"
export HOME="$tmp" GOROOT="$goroot" GOCACHE="$tmp/cache" GOPATH="$tmp/path" GOENV=off GOFLAGS='' \\
  GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off
"$go" build -trimpath -o "$out" cmd/test2json
"""

def _go_test2json_impl(ctx):
    toolchain = ctx.toolchains["@rules_go//go:toolchain"]
    sdk = toolchain.sdk
    binary = ctx.actions.declare_file(ctx.label.name)
    ctx.actions.run_shell(
        outputs = [binary],
        inputs = depset([sdk.root_file, sdk.package_list], transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers]),
        tools = [sdk.go],
        command = _BUILD,
        arguments = [sdk.go.path, sdk.root_file.dirname, binary.path],
        env = {
            "CGO_ENABLED": "0",
            "GOARCH": toolchain.default_goarch,
            "GOOS": toolchain.default_goos,
        },
        # PATH, for mktemp and rm; env's variables are set over it.
        use_default_shell_env = True,
        mnemonic = "GoTest2json",
        progress_message = "Building the Go SDK's test2json %{label}",
    )
    return [DefaultInfo(executable = binary, files = depset([binary]), runfiles = ctx.runfiles(files = [binary]))]

go_test2json = rule(
    implementation = _go_test2json_impl,
    executable = True,
    toolchains = ["@rules_go//go:toolchain"],
    doc = "The Go SDK's test2json, built from that SDK's source for the target platform.",
)
