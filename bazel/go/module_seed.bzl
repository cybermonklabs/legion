"""go_module_seed: a Go build cache of the standard library and of the other modules' packages.

A build action that runs go on this repository's sources (forced_order_binaries,
hooked_test_binaries and go_coverage_test_binary) starts with an empty build cache, so it compiled
the standard library and some 800 packages of other modules at each edit of a file of ours. A seed
holds those compiled, for one set of build flags. The action reads it in place through seedcache
(bazel/go/internal/seedcache, `seedcache exec`) and compiles this repository's packages alone.

The seed's action reads the workspace's module files, the declared module tree, the Go SDK and the
import paths of the packages its deps link, so an edit to a source file leaves it as it is and it
comes from the remote cache. It imports every one of those packages, and every package of the
standard library, in a test of its own and compiles that test with `go test -c` and the flags of
the action it serves: go keys a compiled package and its vet facts by the compiler, the flags, the
package's files and the archives it imports, and asks for each by that key. So a seed whose flags,
toolchain or module versions differ from a build's gives that build nothing and never a wrong
package, and `seedcache exec` fails a build that took nothing.

go does not check an entry's content again when it reads it. Like every output of a build action, a
seed is what the action that wrote it says it is.
"""

load("//bazel/go:inner_archive.bzl", "go_archive", "inner_archive")

GO_ENVIRONMENT = """
export HOME="$work/home" TMPDIR="$work/tmp" GOROOT="${go%/bin/go}"
export GOMODCACHE="$work/modcache" GOCACHE="$work/cache" GOPATH="$work/path"
export GOPROXY="file://$proxy" GOSUMDB=off GONOSUMDB= GONOPROXY= GOPRIVATE= GOINSECURE=
export GOENV=off GOTOOLCHAIN=local GOFLAGS=-modcacherw CGO_ENABLED=0
"""

# The action's directory is new on each run, and the C compiler lies in it. For the same bytes each
# time, CC is a name, since Go hashes it as given, and no C debug information, which holds the paths
# of Zig's headers and cache, is compiled (-g0).
ZIG_ENVIRONMENT = """
ln -s "$cc" "$work/bin/zig-cc.sh"
export PATH="$work/bin:$PATH" CC=zig-cc.sh CGO_CFLAGS="-O2 -g0" CGO_ENABLED=1 LEGION_ZIG="$zig" TEST_TMPDIR="$work"
"""

_BUILD = """
set -euo pipefail
go=$(readlink -f "$1")
proxy=$PWD/$2
module_files=$3
packages=$PWD/$4
module=$5
out=$PWD/$6
cc=${7:+$PWD/$7}
zig=${8:+$PWD/$8}
shift 8
work=$(mktemp -d "$PWD/module-seed.XXXXXX")
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
mkdir -p "$work/home" "$work/tmp" "$work/bin" "$work/ws" "$out"
tar -c -h -T "$module_files" -f - | tar -x -C "$work/ws" -f -
""" + GO_ENVIRONMENT + """
if [ -n "$cc" ]; then
""" + ZIG_ENVIRONMENT + """
fi
export GOCACHE=$out
cd "$work/ws/$module"
mkdir module_seed
{
  printf 'package seed\\n\\n'
  { "$go" list std; cat -- "$packages"; } | { grep -vE '(^|/)(internal|vendor)(/|$)' || :; } |
    xargs "$go" list -e -f '{{if .GoFiles}}{{if ne .Name "main"}}import _ "{{.ImportPath}}"{{end}}{{end}}' | LC_ALL=C sort -u
} >module_seed/seed_test.go
"$go" test "$@" -c -o /dev/null ./module_seed
# go reads an index entry's time for the expiry of test results alone, so none is kept.
find "$out" -type f -name '*-a' -exec sed -i 's/.\\{20\\}$/                   0/' {} +
rm -rf -- "$out/trim.txt" "$out/README" "$out/testexpire.txt" "$out/fuzz"
echo "go_module_seed: $(find "$out" -type f -name '*-a' | wc -l) entries, $(du -sm -- "$out" | cut -f1) MB, of $(($(wc -l <module_seed/seed_test.go) - 2)) packages and what they import" >&2
"""

def _resources(_os, _inputs_size):
    return {"cpu": 4, "memory": 4000}

def _go_module_seed_impl(ctx):
    packages = {}
    for dep in ctx.attr.deps:
        for package in go_archive("go_module_seed", dep).transitive.to_list():
            if package.label.workspace_name:
                packages[package.importpath] = True
    listing = ctx.actions.declare_file(ctx.label.name + ".packages")
    ctx.actions.write(listing, "".join([path + "\n" for path in sorted(packages)]))
    module_files = ctx.actions.declare_file(ctx.label.name + ".modules")
    ctx.actions.write(module_files, "".join([file.path + "\n" for file in ctx.files._go_work]))
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    out = ctx.actions.declare_directory(ctx.label.name)
    zig = [ctx.file._cc, ctx.file._zig] if ctx.attr.cgo else []
    ctx.actions.run_shell(
        command = _BUILD,
        arguments = [sdk.go.path, ctx.file._proxy.path, module_files.path, listing.path, ctx.attr.module, out.path] +
                    ([file.path for file in zig] or ["", ""]) + ctx.attr.flags,
        inputs = depset(
            [listing, module_files, ctx.file._proxy, sdk.go, sdk.root_file, sdk.package_list] + ctx.files._go_work + zig + (ctx.files._zig_lib if ctx.attr.cgo else []),
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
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
        "flags": attr.string_list(mandatory = True, doc = "The flags the served actions give go test -c."),
        "module": attr.string(mandatory = True, doc = "The directory of the Go module the seed is built from, from the root."),
        "_cc": attr.label(default = "//bazel/tools:zig-cc.sh", allow_single_file = True, cfg = "exec"),
        "_go_work": attr.label(default = "//:go_work", doc = "The workspace and module files, which name every module's version."),
        "_proxy": attr.label(default = "@go_module_proxy//:proxy", allow_single_file = True),
        "_zig": attr.label(default = "//bazel/tools:zig", allow_single_file = True, cfg = "exec"),
        "_zig_lib": attr.label(default = "//bazel/tools:zig_lib", cfg = "exec"),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "A read-only GOCACHE of the standard library and of deps' packages of other modules, compiled with flags.",
)
