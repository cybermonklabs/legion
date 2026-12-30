"""cipherd_release: the auth service of an earlier commit of main, built once from its pinned source.

A test of a rollout runs it on the tables that this tree's migrations made. The build reaches no
network: the commit's source and its Go modules come from a dispatch_release_sources release."""

load("//packages/envoy/scripts:release_builds.bzl", "DispatchReleaseSourceInfo", "UNPACK_RELEASE")

_BUILD = """
set -euo pipefail
archive=$PWD/$1
out=$PWD/$2
go=$(readlink -f "$3")
bun=$(readlink -f "$4")
shift 4
work=$out.work
trap 'chmod -R u+w "$work"; rm -rf "$work"' EXIT
mkdir -p "$work/src" "$work/tmp" "$work/home"
""" + UNPACK_RELEASE + """
tar -xf "$release/source.tar" -C "$work/src"
export GOPROXY="file://$release/goproxy" GOSUMDB=off GOENV=off GOTOOLCHAIN=local CGO_ENABLED=0
export GOPATH="$work/go" GOCACHE="$work/cache" TMPDIR="$work/tmp" HOME="$work/home" GOFLAGS='-trimpath -modcacherw'
"$go" -C "$work/src/packages/envoy" build -buildvcs=false -o "$out" "$@" ./cmd/cipherd
"""

def _resources(_os, _inputs_size):
    return {"cpu": 2, "memory": 3000}

def _cipherd_release_impl(ctx):
    source = ctx.attr.source[DispatchReleaseSourceInfo]
    if source.commit != ctx.attr.commit:
        fail("%s: source pins %s, want %s" % (ctx.label, source.commit, ctx.attr.commit))
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    output = ctx.actions.declare_file(ctx.label.name)
    ctx.actions.run_shell(
        command = _BUILD,
        arguments = [source.archive.path, output.path, sdk.go.path, ctx.file._bun.path] + ctx.attr.flags,
        inputs = depset(
            [ctx.file._bun, sdk.go, sdk.root_file, sdk.package_list],
            transitive = [source.files, sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        outputs = [output],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"block-network": "1"},
        mnemonic = "CipherdRelease",
        progress_message = "Building the auth service at " + source.commit,
        resource_set = _resources,
    )
    return [DefaultInfo(executable = output, files = depset([output]), runfiles = ctx.runfiles([output]))]

cipherd_release = rule(
    implementation = _cipherd_release_impl,
    executable = True,
    attrs = {
        "commit": attr.string(mandatory = True, doc = "The commit that source has to pin."),
        "flags": attr.string_list(doc = "The flags of go build."),
        "recipe": attr.label(),
        "source": attr.label(mandatory = True, providers = [DispatchReleaseSourceInfo], doc = "The pinned release repository's :release target."),
        "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
    },
    toolchains = ["@rules_go//go:toolchain"],
)
