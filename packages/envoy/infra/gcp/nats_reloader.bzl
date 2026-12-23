def _nats_reloader_impl(ctx):
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    out = ctx.actions.declare_file("nats-server-config-reloader")
    ctx.actions.run_shell(
        command = """
set -eu
root=$PWD
out=$root/$1
module=$(dirname "$2")
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$module"
env GOENV=off GOFLAGS=-modcacherw GOWORK=off GOTOOLCHAIN=local CGO_ENABLED=0 \\
    GOCACHE="$work/build" GOMODCACHE="$work/modules" GOPATH="$work/gopath" \\
    GOPROXY="file://$root/$3" GOSUMDB=off \\
    "$root/$4" build -mod=readonly -trimpath -buildvcs=false -o "$out" github.com/nats-io/nack/cmd/nats-server-config-reloader
""",
        arguments = [out.path, ctx.files.module[0].path, ctx.file.proxy.path, sdk.go.path],
        inputs = depset(
            ctx.files.module + [ctx.file.proxy, sdk.go, sdk.root_file, sdk.package_list],
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        outputs = [out],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"block-network": "1"},
        mnemonic = "NatsConfigReloader",
    )
    return [DefaultInfo(files = depset([out]))]

nats_reloader = rule(
    implementation = _nats_reloader_impl,
    attrs = {
        "module": attr.label(allow_files = True, mandatory = True),
        "proxy": attr.label(allow_single_file = True, mandatory = True),
    },
    toolchains = ["@rules_go//go:toolchain"],
)
