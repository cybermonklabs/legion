"""Build the pinned Go standard library for tests that compile temporary modules.

go_stdlib_cache builds it without cgo. go_cgo_stdlib_cache builds it with cgo through zig cc, as
the cc tool (bazel/tools/defs.bzl) does, and keeps the Zig runtime libraries those links build.
with-tools.sh copies them into the test's own caches (the go_stdlib and go_stdlib_cgo tools).
"""

def _script(mnemonic, variables, body):
    return """set -euo pipefail
goroot=$1
out=$PWD/$2
""" + variables + """tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
mkdir -p "$tmp/sdk" "$out"
# Go embed requires regular files, not the sandbox's input symlinks.
while IFS= read -r file; do
    case "$file" in
        "$goroot"/*) printf '%s\\0' "${file#"$goroot"/}" ;;
        *) printf '""" + mnemonic + """: SDK input is outside %s: %s\\n' "$goroot" "$file" >&2; exit 1 ;;
    esac
done < "$files" | (cd "$goroot" && xargs -0 -r cp -L --reflink=auto --parents -t "$tmp/sdk")
cd "$tmp"
export HOME="$tmp" GOROOT="$tmp/sdk" GOCACHE="$out" GOPATH="$tmp/gopath" GOMODCACHE="$tmp/modules"
""" + body + """# The last field in an action index entry is its access time, not part of the cache key.
find "$out" -type f -name '*-a' -exec sed -i 's/.\\{20\\}$/                   0/' {} +
rm -f -- "$out/trim.txt"
"""

_BUILD = _script("GoStdlibCache", """source=$PWD/$3
files=$4
""", """"$GOROOT/bin/go" build std
# The source replay case runs Go with -trimpath from a materialized registry.
cp -L "$source" .
"$GOROOT/bin/go" run -trimpath -exec /bin/true "${source##*/}"
""")

# The models runner tests a linked Lean model's Go package with `go test -trimpath -count=1`
# (tools/models/internal/runner/go.go). That command on a small cgo package compiles each standard
# package a cgo test binary imports, and its cgo steps and its link run zig cc, which builds
# compiler_rt, the UBSan runtime and the glibc stubs into Zig's global cache. A test still compiles
# runtime/cgo itself: that package's cache key holds CC's path, and the test's runfiles path differs.
_CGO_BUILD = _script("GoCgoStdlibCache", """zig_out=$PWD/$3
files=$4
export CC="$PWD/$5" LEGION_ZIG="$PWD/$6"
""", """export TEST_TMPDIR="$tmp"
mkdir -p "$zig_out" cgo
cd cgo
"$GOROOT/bin/go" mod init cgo.test
printf '%s\\n' 'package cgo' '// int answer(void) { return 42; }' 'import "C"' \\
    'func Answer() int { return int(C.answer()) }' > cgo.go
printf '%s\\n' 'package cgo' 'import "testing"' \\
    'func TestAnswer(t *testing.T) { if got := Answer(); got != 42 { t.Fatal(got) } }' > cgo_test.go
"$GOROOT/bin/go" test -trimpath -count=1 .
# zig-cc.sh keeps Zig's global cache under TEST_TMPDIR.
cp -R "$TEST_TMPDIR/zig-cache/global/." "$zig_out/"
""")

def _resources(_os, _inputs_size):
    return {"cpu": 4, "memory": 1200}

# GoStdlibCache's estimate, plus 341 MB: the largest process's peak resident size (GNU time -v) in
# one run of this build outside Bazel.
def _cgo_resources(_os, _inputs_size):
    return {"cpu": 4, "memory": 1600}

def _sdk_inputs(ctx):
    """Returns the Go toolchain, its SDK files, and a param file listing them for the script."""
    toolchain = ctx.toolchains["@rules_go//go:toolchain"]
    sdk = toolchain.sdk
    inputs = depset([sdk.go, sdk.root_file], transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers])
    files = ctx.actions.args()
    files.add_all(inputs)
    files.use_param_file("%s", use_always = True)
    files.set_param_file_format("multiline")
    return toolchain, inputs, files

def _env(toolchain, cgo):
    return {
        "CGO_ENABLED": "1" if cgo else "0",
        "GOARCH": toolchain.default_goarch,
        "GOENV": "off",
        "GOFLAGS": "",
        "GOMAXPROCS": "4",
        "GOOS": toolchain.default_goos,
        "GOPROXY": "off",
        "GOSUMDB": "off",
        "GOTOOLCHAIN": "local",
        "GOWORK": "off",
        "PATH": "/usr/bin:/bin",
    }

def _go_stdlib_cache_impl(ctx):
    toolchain, inputs, files = _sdk_inputs(ctx)
    cache = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        outputs = [cache],
        inputs = depset([ctx.file.source_program], transitive = [inputs]),
        command = _BUILD,
        arguments = [toolchain.sdk.root_file.dirname, cache.path, ctx.file.source_program.path, files],
        env = _env(toolchain, cgo = False),
        execution_requirements = {"block-network": "1"},
        resource_set = _resources,
        mnemonic = "GoStdlibCache",
        progress_message = "Compiling the declared Go SDK's pure-Go standard library %{label}",
    )
    return [DefaultInfo(files = depset([cache]), runfiles = ctx.runfiles([cache]))]

go_stdlib_cache = rule(
    implementation = _go_stdlib_cache_impl,
    attrs = {
        "source_program": attr.label(
            allow_single_file = [".go"],
            mandatory = True,
        ),
    },
    toolchains = ["@rules_go//go:toolchain"],
)

def _go_cgo_stdlib_cache_impl(ctx):
    toolchain, inputs, files = _sdk_inputs(ctx)
    cache = ctx.actions.declare_directory(ctx.label.name)
    zig_cache = ctx.actions.declare_directory(ctx.label.name + "_zig")
    ctx.actions.run_shell(
        outputs = [cache, zig_cache],
        inputs = depset([ctx.file._cc, ctx.file._zig], transitive = [inputs, depset(ctx.files._zig_lib)]),
        command = _CGO_BUILD,
        arguments = [toolchain.sdk.root_file.dirname, cache.path, zig_cache.path, files, ctx.file._cc.path, ctx.file._zig.path],
        env = _env(toolchain, cgo = True),
        execution_requirements = {"block-network": "1"},
        resource_set = _cgo_resources,
        mnemonic = "GoCgoStdlibCache",
        progress_message = "Compiling the declared Go SDK's standard library with cgo, and Zig's runtime libraries, %{label}",
    )
    return [
        DefaultInfo(files = depset([cache]), runfiles = ctx.runfiles([cache])),
        OutputGroupInfo(zig_cache = depset([zig_cache])),
    ]

go_cgo_stdlib_cache = rule(
    implementation = _go_cgo_stdlib_cache_impl,
    doc = "The default output is the Go build cache; the zig_cache output group is Zig's global cache.",
    attrs = {
        "_cc": attr.label(default = "//bazel/tools:zig-cc.sh", allow_single_file = True, cfg = "exec"),
        "_zig": attr.label(default = "//bazel/tools:zig", allow_single_file = True, cfg = "exec"),
        "_zig_lib": attr.label(default = "//bazel/tools:zig_lib", allow_files = True, cfg = "exec"),
    },
    toolchains = ["@rules_go//go:toolchain"],
)
