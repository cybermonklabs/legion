"""go_module_command: a command that a pinned Go module builds, as a build action.

A module under tools/pinned holds one tool's release and every module the tool links in its
go.mod and go.sum. This rule builds the tool's package from that module with the SDK rules_go
selects for go.work, its modules read from the module's own GOPROXY=file:// tree
(bazel/go/module_proxy.bzl) and from nothing else, GOWORK=off as the module is built alone, and
cgo off, so no C compiler of the host is read. It also writes the version that `go list -m` gives
the module named by `module` there, the release a check holds the tool to. The action reads no
network, and its key holds the module's files, the tree and the SDK.
"""

_SCRIPT = """\
set -euo pipefail
go=$PWD/$1 proxy=$PWD/$2 out=$PWD/$3 version_out=$PWD/$4 module=$5 package=$6
shift 6
work=$(mktemp -d "${TMPDIR:-/tmp}/go-module-command.XXXXXX")
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT
mkdir -p "$work/src" "$work/home"
for src in "$@"; do cp "$src" "$work/src/"; done
export GOROOT="${go%/bin/go}" GOPROXY="file://$proxy" GOSUMDB=off GONOSUMDB= GONOPROXY= GOPRIVATE= \\
  GOINSECURE= GOENV=off GOWORK=off GOFLAGS= GOTOOLCHAIN=local CGO_ENABLED=0 HOME="$work/home" \\
  GOMODCACHE="$work/modcache" GOCACHE="$work/cache" GOPATH="$work/path"
cd "$work/src"
"$go" list -m -f '{{.Version}}' "$module" > "$version_out"
"$go" build -trimpath -buildvcs=false -o "$out" "$package"
"""

def _go_module_command_impl(ctx):
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    proxy = ctx.file.proxy
    for src in ctx.files.srcs:
        if src.basename not in ("go.mod", "go.sum"):
            fail("go_module_command %s: %s is no go.mod or go.sum" % (ctx.label, src.short_path))
    if sorted([src.basename for src in ctx.files.srcs]) != ["go.mod", "go.sum"]:
        fail("go_module_command %s: srcs must be one module's go.mod and go.sum" % ctx.label)
    args = ctx.actions.args()
    args.add(sdk.go)
    args.add(proxy.path)
    args.add(ctx.outputs.out)
    args.add(ctx.outputs.version_out)
    args.add(ctx.attr.module)
    args.add(ctx.attr.package)
    args.add_all(ctx.files.srcs)
    ctx.actions.run_shell(
        command = _SCRIPT,
        arguments = [args],
        inputs = depset(ctx.files.srcs + [proxy, sdk.go, sdk.root_file, sdk.package_list], transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers]),
        outputs = [ctx.outputs.out, ctx.outputs.version_out],
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "GoModuleCommand",
        progress_message = "Building %s from %%{label}'s pinned module" % ctx.attr.package,
    )
    return [DefaultInfo(files = depset([ctx.outputs.out, ctx.outputs.version_out]))]

go_module_command = rule(
    implementation = _go_module_command_impl,
    attrs = {
        "module": attr.string(mandatory = True, doc = "The module whose version `go list -m` writes to version_out."),
        "out": attr.output(mandatory = True, doc = "The command's binary."),
        "package": attr.string(mandatory = True, doc = "The package `go build` builds."),
        "proxy": attr.label(mandatory = True, allow_single_file = True, doc = "The module's GOPROXY=file:// tree (go_module_proxy)."),
        "srcs": attr.label_list(mandatory = True, allow_files = True, doc = "The module's go.mod and go.sum."),
        "version_out": attr.output(mandatory = True, doc = "The version of `module` the module selects."),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "A command of a pinned Go module, built offline from the module's own proxy tree.",
)
