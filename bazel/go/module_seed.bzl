"""go_module_seed: a Go build cache of the standard library and of the other modules' packages.

A build action that runs go on this repository's sources (forced_order_binaries,
hooked_test_binaries and repository_parsers) starts with an empty build cache, so it compiled the
standard library and some 800 packages of other modules at each edit of a file of ours. A seed holds
those compiled, for one set of build flags. The action reads it in place through seedcache
(bazel/go/internal/seedcache, `seedcache exec`) and compiles this repository's packages alone.

The seed's action reads the workspace's module files, the declared module tree, the Go SDK, with cgo
also Zig, and the import paths of the packages its deps link, so an edit to a source file leaves it
as it is and it comes from the remote cache. It reads each `go.mod` projected (go_build_tar_inputs,
bazel/go/build_inputs.bzl), so an edit that only moves an `// indirect` marker leaves the seed as it
is too, and go.work and the checksum files, which pin every module's version, as the checkout holds
them. It imports every one of those packages, and every package of the standard library, in a test
of its own and compiles that test with `go test -c` and the flags of the action it serves.

go keys a compiled package by its flags, its files, the archives it imports and the version its
tools and C compiler print. A seed of other flags or module versions therefore gives fewer entries,
not wrong ones: each action's log says how many it took and how many it missed. The key does not
hold those tools' content, zig-cc.sh or Zig's headers, so a seed and the actions it serves take them
from the same labels. `seedcache exec` fails an action that took nothing.

The action builds that test twice, the second time in another directory and from the seed, and keeps
what the second build took and does not name the first one's directory (`seedcache keep`): go keys
some of its entries by the paths of the build that wrote them, which no later action can take, and
writes such a path into the source it generates for a package with cgo. Both builds reach the SDK
through their own directory, so that this holds for the standard library's packages too. So two
builds of a seed give the same bytes, also in two output bases; the action fails where an entry it
keeps names the execution root, the SDK or Zig by its path.

go does not check an entry's content when it reads it: whoever can write the remote cache can change
what these actions build, as with every other action of Bazel.

GO_ENVIRONMENT and ZIG_ENVIRONMENT are the shell lines a seed's action and the actions it serves
share. They name an action's paths by its variables: work its directory, go the SDK's go, proxy the
module tree, cc and zig the C compiler, and zig_cache the runtime libraries Zig's links need, built.
The action's directory is new on each run, and the C compiler lies in it. So for the same bytes each
time CC is a name, since go hashes it as given, and no C debug information, which holds the paths of
Zig's headers and cache, is compiled (-g0).
"""

load("//bazel/go:build_inputs.bzl", "go_build_manifests_attr", "go_build_tar_inputs")
load("//bazel/go:inner_archive.bzl", "go_archive", "inner_archive")

GO_ENVIRONMENT = """
export HOME="$work/home" TMPDIR="$work/tmp" GOROOT="${go%/bin/go}"
export GOMODCACHE="$work/modcache" GOCACHE="$work/cache" GOPATH="$work/path"
export GOPROXY="file://$proxy" GOSUMDB=off GONOSUMDB= GONOPROXY= GOPRIVATE= GOINSECURE=
export GOENV=off GOTOOLCHAIN=local GOFLAGS=-modcacherw CGO_ENABLED=0
export XDG_CONFIG_HOME="$HOME/.config"
mkdir -p "$XDG_CONFIG_HOME/go/telemetry"
echo off > "$XDG_CONFIG_HOME/go/telemetry/mode"
"""

ZIG_ENVIRONMENT = """
mkdir -p "$work/bin"
ln -sf "$cc" "$work/bin/zig-cc.sh"
if [ ! -d "$work/zig-cache" ]; then
  mkdir "$work/zig-cache"
  cp -RL -- "$zig_cache" "$work/zig-cache/global"
  chmod -R u+w -- "$work/zig-cache/global"
fi
export PATH="$work/bin:$PATH" CC=zig-cc.sh CGO_CFLAGS="-O2 -g0" CGO_ENABLED=1 LEGION_ZIG="$zig" TEST_TMPDIR="$work"
"""

_BUILD = """
set -euo pipefail
root=$PWD
go=$(readlink -f "$1")
sdk=${go%/bin/go}
proxy=$PWD/$2
module_files=$3
packages=$PWD/$4
module=$5
out=$PWD/$6
seedcache=$PWD/$7
cc=${8:+$PWD/$8}
zig=${9:+$PWD/$9}
zig_cache=${10:+$PWD/${10}}
shift 10
first=$(mktemp -d "$PWD/module-seed.XXXXXX")
trap 'chmod -R u+w -- "$first" "$first.moved" 2>/dev/null || :; rm -rf -- "$first" "$first.moved"' EXIT
use() {
  work=$1
""" + GO_ENVIRONMENT + """
  if [ -n "$cc" ]; then
""" + ZIG_ENVIRONMENT + """
  fi
  cd "$work/ws/$module"
}
mkdir -p "$first/home" "$first/tmp" "$first/ws" "$out"
tar -c -h -T "$module_files" -f - | tar -x -C "$first/ws" -f -
ln -s "$sdk" "$first/sdk"
go=$first/sdk/bin/go
use "$first"
export GOCACHE=$out
mkdir module_seed
{
  printf 'package seed\\n\\n'
  { "$go" list std; cat -- "$packages"; } | { grep -vE '(^|/)(internal|vendor)(/|$)' || :; } |
    xargs "$go" list -e -f '{{if .GoFiles}}{{if ne .Name "main"}}import _ "{{.ImportPath}}"{{end}}{{end}}' | LC_ALL=C sort -u
} >module_seed/seed_test.go
"$go" test "$@" -c -o /dev/null ./module_seed

mv -- "$first" "$first.moved"
go=$first.moved/sdk/bin/go
use "$first.moved"
"$seedcache" keep "$out" "${first##*/}" "$go" test "$@" -c -o /dev/null ./module_seed
paths=("$root" "$sdk" ${zig:+"$(dirname "$(readlink -f "$zig")")"})
named=$(grep -rlaF "${paths[@]/#/--regexp=}" -- "$out") || [ $? = 1 ]
if [ -n "$named" ]; then
  echo "go_module_seed: $(wc -l <<<"$named") files of the seed name one of ${paths[*]}, which lie elsewhere in another output base, so another build gives other bytes: ${named%%$'\\n'*}" >&2
  exit 1
fi
echo "go_module_seed: $(find "$out" -type f | wc -l) files, $(du -sm -- "$out" | cut -f1) MB, of $(($(wc -l <module_seed/seed_test.go) - 2)) packages and what they import" >&2
"""

def _resources(_os, _inputs_size):
    return {"cpu": 1, "memory": 4000}

def _go_module_seed_impl(ctx):
    packages = {}
    for dep in ctx.attr.deps:
        for package in go_archive("go_module_seed", dep).transitive.to_list():
            if package.label.workspace_name:
                packages[package.importpath] = True
    listing = ctx.actions.declare_file(ctx.label.name + ".packages")
    ctx.actions.write(listing, "".join([path + "\n" for path in sorted(packages)]))
    modules = go_build_tar_inputs(ctx, ctx.files._go_work, ctx.attr._manifests, "modules")
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    out = ctx.actions.declare_directory(ctx.label.name)
    zig = [ctx.file._cc, ctx.file._zig, ctx.file._zig_cache] if ctx.attr.cgo else []
    ctx.actions.run_shell(
        command = _BUILD,
        arguments = [sdk.go.path, ctx.file._proxy.path, modules.listing.path, listing.path, ctx.attr.module, out.path, ctx.executable._seedcache.path] +
                    ([file.path for file in zig] or ["", "", ""]) + ctx.attr.flags,
        inputs = depset(
            [listing, modules.listing, ctx.file._proxy, sdk.go, sdk.root_file, sdk.package_list] + modules.files + zig + (ctx.files._zig_lib if ctx.attr.cgo else []),
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        tools = [ctx.executable._seedcache],
        outputs = [out],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"block-network": "1"},
        resource_set = _resources,
        mnemonic = "GoModuleSeed",
        progress_message = "Compiling the standard library and the other modules' packages for %{label}",
    )
    return [DefaultInfo(files = depset([out]))]

go_module_seed = rule(
    implementation = _go_module_seed_impl,
    attrs = {
        "cgo": attr.bool(doc = "Compile with cgo, through zig-cc.sh, in ZIG_ENVIRONMENT."),
        "deps": attr.label_list(
            aspects = [inner_archive],
            mandatory = True,
            doc = "The Go targets the served actions build: each package of another module they link is in the seed.",
        ),
        "flags": attr.string_list(mandatory = True, doc = "The flags the served actions give go build or go test -c; -vet=off too where they run no vet."),
        "module": attr.string(mandatory = True, doc = "The directory of the Go module the seed is built from, from the root."),
        "_cc": attr.label(default = "//bazel/tools:zig-cc.sh", allow_single_file = True, cfg = "exec"),
        "_go_work": attr.label(default = "//:go_work", doc = "The workspace and module files, which name every module's version."),
        "_manifests": go_build_manifests_attr(),
        "_proxy": attr.label(default = "@go_module_proxy//:proxy", allow_single_file = True),
        "_seedcache": attr.label(default = "//bazel/go/internal/seedcache", executable = True, cfg = "exec"),
        "_zig": attr.label(default = "//bazel/tools:zig", allow_single_file = True, cfg = "exec"),
        "_zig_cache": attr.label(default = "//bazel/tools:go_cgo_stdlib_zig_cache", allow_single_file = True),
        "_zig_lib": attr.label(default = "//bazel/tools:zig_lib", cfg = "exec"),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "A read-only GOCACHE of the standard library and of deps' packages of other modules, compiled with flags.",
)
