"""go_build_cache: a Go build cache warm with what a test's go commands compile of others' code.

A test that runs go commands itself (go run, or golangci-lint, whose loader runs `go list -export
-compiled -deps`) starts with an empty GOCACHE of its own, so every run compiles the standard
library and every package of another module it reaches before it compiles a line of this
repository: most of a cold run of //.github/scripts:dispatch_boundary. This rule compiles those
once, in a build action: `go list -export -compiled -deps` over std and the packages of other
modules that `packages` lists (a go_srcs's external_importpaths output group, bazel/go/srcs.bzl:
the import paths rules_go resolves its deps' imports to). The action's key is the SDK, the cc
tool's Zig and wrapper, the module tree, the workspace and module files and that list, which
changes only when a BUILD file's deps do, so a change to the repository's own Go source leaves
the key, and the cached output, as they were. It reads no network: its modules come from the
GOPROXY=file:// tree, as the test's do.

Its outputs are two directories, its output groups gocache and modcache: the GOCACHE, and the
module cache its go extracted the modules into, less the module zips (go reads a module's
extracted tree and its .ziphash, not its zip). The test links the entries of each into its own
(cp -as, so go reads each from the declared tree and writes new ones beside them) and runs its go
commands as the action ran them, since an entry's key holds what the compile depends on:
GOFLAGS=-trimpath, so an entry of another module's package holds no module-cache path of the run;
cgo on, with CC=zig-cc.sh found on PATH, so an entry of a cgo package holds no runfiles path of
the compiler; and the same GOOS, GOARCH and SDK. An entry the test needs and the caches lack is
compiled or extracted as without them: the caches only save work.
"""

_SCRIPT = """\
set -euo pipefail
go=$PWD/$1 proxy=$PWD/$2 out=$PWD/$3 modout=$PWD/$4 zig=$PWD/$5 zigcc=$PWD/$6 listing=$PWD/$7 module=$8
shift 8
work=$(mktemp -d "${TMPDIR:-/tmp}/go-build-cache.XXXXXX")
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT
for pair in "$@"; do
  src=${pair%%=*}
  dest=$work/src/${pair#*=}
  mkdir -p "${dest%/*}"
  cp "$src" "$dest"
done
mkdir -p "$work/bin" "$work/home" "$out" "$modout"
ln -s "$zigcc" "$work/bin/zig-cc.sh"
export PATH="$work/bin:/usr/bin:/bin" GOROOT="${go%/bin/go}" GOPROXY="file://$proxy" GOSUMDB=off \\
  GONOSUMDB= GONOPROXY= GOPRIVATE= GOINSECURE= GOENV=off GOWORK= GOTOOLCHAIN=local \\
  GOFLAGS="-modcacherw -trimpath" GOMODCACHE="$modout" GOCACHE="$out" GOPATH="$work/path" \\
  HOME="$work/home" CGO_ENABLED=1 CC=zig-cc.sh CXX=zig-cc.sh LEGION_ZIG="$zig" TEST_TMPDIR="$work"
cd "$work/src/$module"
mapfile -t packages < "$listing"
# -e: a package this machine's build leaves out (a constraint for another system) is listed with
# its error rather than failing the rest, and the test compiles nothing of it either.
"$go" list -e -export -compiled -deps -f '{{if .Error}}{{.ImportPath}}: {{.Error}}{{end}}' std "${packages[@]}" >"$work/errors"
# The caches' own bookkeeping, which the test's go writes to its own copy, and the module zips and
# download locks, which go reads for no module it finds extracted.
rm -f "$out/README" "$out/trim.txt" "$out/testexpire.txt"
find "$modout/cache/download" \\( -name '*.zip' -o -name '*.lock' \\) -delete
rm -rf "$modout/cache/vcs" "$modout/cache/download/sumdb"
"""

def _go_build_cache_impl(ctx):
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    listing = ctx.attr.packages[OutputGroupInfo].external_importpaths.to_list()
    if len(listing) != 1:
        fail("go_build_cache %s: %s gives %d external_importpaths files, not one" % (ctx.label, ctx.attr.packages.label, len(listing)))
    out = ctx.actions.declare_directory(ctx.label.name + "/gocache")
    modout = ctx.actions.declare_directory(ctx.label.name + "/modcache")
    args = ctx.actions.args()
    args.add(sdk.go)
    args.add(ctx.file.proxy.path)
    args.add(out.path)
    args.add(modout.path)
    args.add(ctx.file._zig)
    args.add(ctx.file._zig_cc)
    args.add(listing[0])
    args.add(ctx.attr.module)
    for src in ctx.files.srcs:
        args.add("%s=%s" % (src.path, src.short_path))
    ctx.actions.run_shell(
        command = _SCRIPT,
        arguments = [args],
        inputs = depset(
            ctx.files.srcs + listing + [ctx.file.proxy, ctx.file._zig, ctx.file._zig_cc, sdk.go, sdk.root_file, sdk.package_list],
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers, depset(ctx.files._zig_lib)],
        ),
        outputs = [out, modout],
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "GoBuildCache",
        progress_message = "Compiling the standard library and other modules' packages for %{label}",
    )
    return [
        DefaultInfo(files = depset([out, modout]), runfiles = ctx.runfiles([out, modout])),
        OutputGroupInfo(gocache = depset([out]), modcache = depset([modout])),
    ]

go_build_cache = rule(
    implementation = _go_build_cache_impl,
    attrs = {
        "module": attr.string(mandatory = True, doc = "The directory of the module whose build list resolves the packages, such as packages/envoy."),
        "packages": attr.label(mandatory = True, providers = [OutputGroupInfo], doc = "A go_srcs whose external_importpaths output group lists the packages of other modules to compile."),
        "proxy": attr.label(mandatory = True, allow_single_file = True, doc = "The GOPROXY=file:// tree the modules come from (bazel/go/module_proxy.bzl)."),
        "srcs": attr.label_list(mandatory = True, allow_files = True, doc = "go.work, go.work.sum and each go.mod and go.sum: //:go_work."),
        "_zig": attr.label(default = "//bazel/tools:zig", allow_single_file = True),
        "_zig_cc": attr.label(default = "//bazel/tools:zig-cc.sh", allow_single_file = True),
        "_zig_lib": attr.label(default = "//bazel/tools:zig_lib"),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "A GOCACHE and module cache holding std and the packages of other modules `packages` lists, compiled with -trimpath and the cc tool's zig cc.",
)
