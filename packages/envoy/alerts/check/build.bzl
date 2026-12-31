"""Build the expression tests with the go command, whose binaries name the module versions they link."""

_BUILD = """\
set -euo pipefail
go=$PWD/$1 goroot=$PWD/$2 src=$PWD/$3 proxy=$PWD/$4 out=$PWD/$5
work=$(mktemp -d "${TMPDIR:-/tmp}/alert-check-build.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
mkdir "$work/home"
cp -RL -- "$src" "$work/src"
export HOME="$work/home" GOROOT="$goroot" GOCACHE="$work/cache" GOMODCACHE="$work/mod" GOPATH="$work/path" \\
  GOENV=off GOFLAGS=-modcacherw GOTOOLCHAIN=local GOWORK=off GOPROXY="file://$proxy" GOSUMDB=off
export XDG_CONFIG_HOME="$HOME/.config"
mkdir -p "$XDG_CONFIG_HOME/go/telemetry"
echo off > "$XDG_CONFIG_HOME/go/telemetry/mode"
cd "$work/src/packages/envoy/alerts/check"
"$go" test -c -p=2 -buildvcs=false -mod=readonly -trimpath -o "$out" .
"""

def _resources(_os, _inputs_size):
    return {"cpu": 1, "memory": 1024}

def _alert_check_binary_impl(ctx):
    toolchain = ctx.toolchains["@rules_go//go:toolchain"]
    sdk = toolchain.sdk
    binary = ctx.actions.declare_file(ctx.label.name)
    ctx.actions.run_shell(
        command = _BUILD,
        arguments = [sdk.go.path, sdk.root_file.dirname, ctx.file.sources.path, ctx.file.proxy.path, binary.path],
        inputs = depset(
            [ctx.file.sources, ctx.file.proxy, sdk.go, sdk.root_file, sdk.package_list],
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        outputs = [binary],
        env = {
            "CGO_ENABLED": "0",
            "GOARCH": toolchain.default_goarch,
            "GOMAXPROCS": "2",
            "GOOS": toolchain.default_goos,
            "PATH": "/usr/bin:/bin",
        },
        resource_set = _resources,
        mnemonic = "GoAlertCheckBinary",
        progress_message = "Building the alert expression checks %{label}",
    )
    return [DefaultInfo(files = depset([binary]), runfiles = ctx.runfiles(files = [binary]))]

alert_check_binary = rule(
    implementation = _alert_check_binary_impl,
    attrs = {
        "proxy": attr.label(allow_single_file = True, mandatory = True),
        "sources": attr.label(allow_single_file = True, mandatory = True),
    },
    toolchains = ["@rules_go//go:toolchain"],
)
