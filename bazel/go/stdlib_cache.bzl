"""Build the pinned Go standard library for tests that compile temporary modules."""

_BUILD = """set -euo pipefail
goroot=$1
out=$PWD/$2
files=$3
trimpath=$4
source=${5:+$PWD/$5}
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
mkdir -p "$tmp/sdk" "$out"
# Go embed requires regular files, not the sandbox's input symlinks.
while IFS= read -r file; do
    case "$file" in
        "$goroot"/*) printf '%s\\0' "${file#"$goroot"/}" ;;
        *) printf 'GoStdlibCache: SDK input is outside %s: %s\\n' "$goroot" "$file" >&2; exit 1 ;;
    esac
done < "$files" | (cd "$goroot" && xargs -0 -r cp -L --reflink=auto --parents -t "$tmp/sdk")
cd "$tmp"
export HOME="$tmp" GOROOT="$tmp/sdk" GOCACHE="$out" GOPATH="$tmp/gopath" GOMODCACHE="$tmp/modules"
"$GOROOT/bin/go" build "$trimpath" std
if [ -n "$source" ]; then
    # The source replay case runs Go with -trimpath from a materialized registry.
    cp -L "$source" .
    "$GOROOT/bin/go" run -trimpath -exec /bin/true "${source##*/}"
fi
# The last field in an action index entry is its access time, not part of the cache key.
find "$out" -type f -name '*-a' -exec sed -i 's/.\\{20\\}$/                   0/' {} +
rm -f -- "$out/trim.txt"
"""

def _resources(_os, _inputs_size):
    return {"cpu": 4, "memory": 1200}

def _go_stdlib_cache_impl(ctx):
    toolchain = ctx.toolchains["@rules_go//go:toolchain"]
    sdk = toolchain.sdk
    cache = ctx.actions.declare_directory(ctx.label.name)
    inputs = depset([sdk.go, sdk.root_file], transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers])
    files = ctx.actions.args()
    files.add_all(inputs)
    files.use_param_file("%s", use_always = True)
    files.set_param_file_format("multiline")
    source = [ctx.file.source_program] if ctx.file.source_program else []
    ctx.actions.run_shell(
        outputs = [cache],
        inputs = depset(source, transitive = [inputs]),
        command = _BUILD,
        arguments = [sdk.root_file.dirname, cache.path, files, "-trimpath=%s" % ("true" if ctx.attr.trimpath else "false")] + [f.path for f in source],
        env = {
            "CGO_ENABLED": "0",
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
        },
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
            doc = "A program run with -trimpath after std is built, so the cache also holds the -trimpath builds of what it imports.",
        ),
        "trimpath": attr.bool(
            doc = "Build std with -trimpath, for tests whose go commands all pass it.",
        ),
    },
    toolchains = ["@rules_go//go:toolchain"],
)
