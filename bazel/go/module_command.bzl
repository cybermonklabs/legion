"""go_module_command: a main package of a Go module this repository does not build, at the release
a go.mod of this repository pins, built in one action as go_sdk_command builds the SDK's commands.

A test that runs an upstream program whose release publishes no binary (the NATS chart's config
reloader, nats-io/nack's cmd/nats-server-config-reloader) names this target, so Bazel keeps the
binary and the test runs it from its runfiles, and no test runs `go install` with the runner's go.
The program builds alone, with no workspace, at the versions its go.mod and go.sum pin: the
module's own requirements, not this repository's go.work, so its build is the one
`go install <package>@<version>` makes, and nothing in the workspace moves with it.

The action runs the SDK rules_go selects for go.work, with that SDK as GOROOT, a build and module
cache in a temporary directory of its own, no go env file, workspace or toolchain switch, and
modules from `proxy` alone: a go_module_proxy (bazel/go/module_proxy.bzl) of the same go.mod and
go.sum, the tree of the modules they pin, verified against their sums. It builds for the target
platform without cgo and with -trimpath, with the build tags and -X values the release's own build
gives (gotags, x_defs), so the binary depends on the SDK and those pinned modules alone.
"""

_BUILD = """set -eu
go=$PWD/$1 goroot=$PWD/$2 proxy=$PWD/$3 out=$PWD/$4 package=$5 tags=$6 ldflags=$7
version_module=$8 version_out=${9:+$PWD/$9}
shift 9
tmp=$(mktemp -d)
trap 'chmod -R u+w "$tmp"; rm -rf "$tmp"' EXIT
cp -- "$@" "$tmp/"
cd "$tmp"
export HOME="$tmp" GOROOT="$goroot" GOCACHE="$tmp/cache" GOMODCACHE="$tmp/mod" GOPATH="$tmp/path" \\
  GOENV=off GOFLAGS='-mod=readonly -modcacherw' GOWORK=off GOTOOLCHAIN=local \\
  GOPROXY="file://$proxy" GOSUMDB=off
if [ -n "$version_module" ]; then
  "$go" list -m -f '{{.Version}}' "$version_module" > "$version_out"
fi
"$go" build -trimpath -tags "$tags" -ldflags "$ldflags" -o "$out" "$package"
"""

def _go_module_command_impl(ctx):
    toolchain = ctx.toolchains["@rules_go//go:toolchain"]
    sdk = toolchain.sdk
    names = sorted([src.basename for src in ctx.files.srcs])
    if names != ["go.mod", "go.sum"]:
        fail("go_module_command %s: srcs are one go.mod and its go.sum, not %s" % (ctx.label, names))
    binary = ctx.actions.declare_file(ctx.label.name)
    version_out = ctx.outputs.version_out
    if bool(version_out) != bool(ctx.attr.version_module):
        fail("go_module_command %s: version_module and version_out must be set together" % ctx.label)
    ldflags = " ".join(["-X %s=%s" % (name, value) for name, value in sorted(ctx.attr.x_defs.items())])
    ctx.actions.run_shell(
        outputs = [binary] + ([version_out] if version_out else []),
        inputs = depset(ctx.files.srcs + ctx.files.proxy + [sdk.root_file, sdk.package_list], transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers]),
        tools = [sdk.go],
        command = _BUILD,
        arguments = [
            sdk.go.path,
            sdk.root_file.dirname,
            ctx.file.proxy.path,
            binary.path,
            ctx.attr.package,
            ",".join(ctx.attr.gotags),
            ldflags,
            ctx.attr.version_module,
            version_out.path if version_out else "",
        ] + [src.path for src in ctx.files.srcs],
        env = {
            "CGO_ENABLED": "0",
            "GOARCH": toolchain.default_goarch,
            "GOOS": toolchain.default_goos,
        },
        # PATH, for mktemp, cp, chmod and rm; env's variables are set over it.
        use_default_shell_env = True,
        mnemonic = "GoModuleCommand",
        progress_message = "Building %s %%{label}" % ctx.attr.package,
    )
    return [DefaultInfo(executable = binary, files = depset([binary]), runfiles = ctx.runfiles(files = [binary]))]

go_module_command = rule(
    implementation = _go_module_command_impl,
    attrs = {
        "gotags": attr.string_list(doc = "The build tags the release's own build gives."),
        "package": attr.string(mandatory = True, doc = "The main package to build, by import path, a package of a module go.mod requires."),
        "proxy": attr.label(allow_single_file = True, mandatory = True, doc = "The go_module_proxy of srcs: the only source of the modules the build reads."),
        "srcs": attr.label_list(allow_files = True, mandatory = True, doc = "The go.mod that pins the package's module and its go.sum."),
        "version_module": attr.string(doc = "The module whose selected version the action writes to version_out, if set."),
        "version_out": attr.output(doc = "The selected version of version_module, as printed by go list -m."),
        "x_defs": attr.string_dict(doc = "The -X values the release's own build gives, by variable."),
    },
    executable = True,
    toolchains = ["@rules_go//go:toolchain"],
    doc = "A main package of an upstream Go module at the release a go.mod pins, built for the target platform.",
)
