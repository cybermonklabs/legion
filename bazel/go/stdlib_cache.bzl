"""Compile packages of the pinned Go standard library for tests that compile temporary modules.

go_stdlib_cache builds the packages it names without cgo. go_cgo_stdlib_cache builds, with cgo
through zig cc as the cc tool (bazel/tools/defs.bzl) does, the standard packages a small cgo test
binary imports, and keeps the Zig runtime libraries its links build. The outputs are reproducible:
the same key gives the same bytes in any exec root or output base, so a rebuild elsewhere does not
change the keys of the tests that read them.
"""

def _script(mnemonic, setup, body):
    return """set -euo pipefail
goroot=$1
out=$PWD/$2
""" + setup + """mkdir -p "$tmp/sdk" "$out"
# Go embed requires regular files, not the sandbox's input symlinks.
while IFS= read -r file; do
    case "$file" in
        "$goroot"/*) printf '%s\\0' "${file#"$goroot"/}" ;;
        *) printf '""" + mnemonic + """: SDK input is outside %s: %s\\n' "$goroot" "$file" >&2; exit 1 ;;
    esac
done < "$files" | (cd "$goroot" && xargs -0 -r cp -L --reflink=auto --parents -t "$tmp/sdk")
cd "$tmp"
export HOME="$tmp" GOROOT="$tmp/sdk" GOCACHE="$out" GOPATH="$tmp/gopath" GOMODCACHE="$tmp/modules"
""" + body + """find "$out" -type f -name '*-a' -exec sed -i 's/.\\{20\\}$/                   0/' {} +
rm -f -- "$out/trim.txt"
"""

_BUILD = _script("GoStdlibCache", """files=$3
trimpath=$4
source=${5:+$PWD/$5}
shift 5
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
""", """# Go keys its package index by GOROOT's path and the sources' modification times.
find "$tmp/sdk/src" -type f -exec touch -m -d @0 {} +
# Each process that go starts inherits the descriptor, so the path is right in all of them.
exec 9<"$tmp/sdk"
export GOROOT=/proc/self/fd/9
"$GOROOT/bin/go" build "$trimpath" "$@"
# go test builds a main package and vets every dependency, which no list of packages can name. A
# standard package has the same path in every build; a module made here would not.
"$GOROOT/bin/go" test "$trimpath" -c -o /dev/null errors
if [ -n "$source" ]; then
    "$GOROOT/bin/go" build -trimpath crypto/sha256 encoding/json go/parser
    # The source replay case runs Go with -trimpath from a materialized registry.
    cp -L "$source" .
    "$GOROOT/bin/go" run -trimpath -exec /bin/true "${source##*/}"
fi
""")

_CGO_BUILD = _script("GoCgoStdlibCache", """zig_out=$PWD/$3
files=$4
cc=$PWD/$5
zig=$PWD/$6
check=$PWD/$7
tmp=/tmp/legion-go-cgo-stdlib-cache
exec 9>>"$tmp.lock"
flock 9
rm -rf -- "$tmp"
trap 'rm -rf -- "$tmp"' EXIT
mkdir -m 700 -- "$tmp"
""", """mkdir -p "$tmp/zig" "$tmp/bin" "$tmp/bin2" "$zig_out" cgo
cp -L "$zig" "$tmp/zig/zig"
cp -RL --reflink=auto "${zig%/*}/lib" "$tmp/zig/"
cat > "$tmp/zig/one-cpu" <<EOF
#!/bin/sh
exec python3 -c 'import os, sys; os.sched_setaffinity(0, {min(os.sched_getaffinity(0))}); os.execv(sys.argv[1], sys.argv[1:])' "$tmp/zig/zig" "\\$@"
EOF
chmod +x "$tmp/zig/one-cpu"
cp -L "$cc" "$tmp/bin/zig-cc.sh"
cp -L "$cc" "$tmp/bin2/zig-cc.sh"
export CC="$tmp/bin/zig-cc.sh" LEGION_ZIG="$tmp/zig/one-cpu" TEST_TMPDIR="$tmp"
cd cgo
"$GOROOT/bin/go" mod init cgo.test
printf '%s\\n' 'package cgo' '// int answer(void) { return 42; }' 'import "C"' \\
    'func Answer() int { return int(C.answer()) }' > cgo.go
printf '%s\\n' 'package cgo' 'import "testing"' \\
    'func TestAnswer(t *testing.T) { if got := Answer(); got != 42 { t.Fatal(got) } }' > cgo_test.go
"$GOROOT/bin/go" test -trimpath -count=1 .
(cd "$TEST_TMPDIR/zig-cache/global" && cp -R b h o "$zig_out/")
python3 - "$zig_out/h" <<'EOF'
import os, sys
INODE, MTIME_END, FLAGS, PATH = 8, 24, 40, 41
METADATA_ONLY = 2
for name in os.listdir(sys.argv[1]):
    path = os.path.join(sys.argv[1], name)
    data = bytearray(open(path, "rb").read())
    off = 0
    while off + 1 < len(data):
        if not data[off + FLAGS] & METADATA_ONLY:
            data[off + INODE:off + MTIME_END] = bytes(MTIME_END - INODE)
        off = data.index(0, off + PATH) + 1
    if data and (off + 1 != len(data) or data[off] != 0):
        sys.exit("GoCgoStdlibCache: %s is not a Zig 0.17.1 manifest: no end byte at %d of %d" % (path, off, len(data)))
    open(path, "wb").write(data)
EOF
cat > "$tmp/toolexec.sh" <<EOF
#!/bin/sh
tool=\\$1
shift
case "\\${tool##*/}" in
compile)
    prev=
    for arg in "\\$@"; do
        if [ "\\$prev" = -p ]; then echo "\\$arg" >> "$tmp/compiled"; break; fi
        prev=\\$arg
    done
    ;;
esac
exec "\\$tool" "\\$@"
EOF
chmod +x "$tmp/toolexec.sh"
mkdir -p "$tmp/second/zig-cache/global"
cp -R "$zig_out/b" "$zig_out/h" "$zig_out/o" "$tmp/second/zig-cache/global/"
chmod -R u+w "$tmp/second/zig-cache/global"
touch "$tmp/zig-mark"
find "$out" -type f -name '*-[ad]' -exec touch -d '2 hours ago' {} +
find "$out" -type f -name '*-[ad]' | sort > "$tmp/seeded"
mv "$GOROOT" "$tmp/sdk-moved"
: > "$tmp/compiled"
GOROOT="$tmp/sdk-moved" CC="$tmp/bin2/zig-cc.sh" LEGION_ZIG="$tmp/zig/zig" TEST_TMPDIR="$tmp/second" \\
    CGO_CFLAGS="-O2 -g -DGO_CGO_STDLIB_CACHE_SECOND_BUILD" \\
    "$tmp/sdk-moved/bin/go" test -toolexec "$tmp/toolexec.sh" -trimpath -count=1 .
sort -u "$tmp/compiled" > "$tmp/compiled-set"
printf '%s\\n' cgo.test runtime/cgo > "$tmp/compiled-want"
if ! cmp -s "$tmp/compiled-set" "$tmp/compiled-want"; then
    echo "GoCgoStdlibCache: the second build did not reuse the seed; it compiled" >&2
    comm -3 "$tmp/compiled-want" "$tmp/compiled-set" | sed 's/^/    /' >&2
    exit 1
fi
echo "GoCgoStdlibCache: check passed: the second build compiled $(tr '\\n' ' ' < "$tmp/compiled-set")and nothing else, as expected" | tee "$tmp/check" >&2
find "$tmp/second/zig-cache/global/o" -type f -printf '%P\\n' | sort > "$tmp/zig-files"
find "$tmp/second/zig-cache/global/o" -newer "$tmp/zig-mark" -type f -printf '%P\\n' | sort > "$tmp/zig-written"
zig_files=$(wc -l < "$tmp/zig-files")
if [ "$zig_files" -eq 0 ]; then
    echo "GoCgoStdlibCache: the second build left no Zig outputs to check, so the Zig check saw nothing" >&2
    exit 1
fi
if grep -q -E 'compiler_rt|ubsan' "$tmp/zig-written"; then
    echo "GoCgoStdlibCache: the second build rebuilt Zig runtime libraries the seed is meant to carry:" >&2
    grep -E 'compiler_rt|ubsan' "$tmp/zig-written" | sed 's/^/    /' >&2
    exit 1
fi
echo "GoCgoStdlibCache: check passed: of $zig_files files under Zig's o/, the second build wrote $(wc -l < "$tmp/zig-written"), none of them compiler_rt or UBSan" | tee -a "$tmp/check" >&2
find "$out" -type f -name '*-[ad]' -newermt '1 hour ago' | sort > "$tmp/used"
comm -23 "$tmp/seeded" "$tmp/used" | xargs -r rm -f --
comm -13 "$tmp/seeded" "$tmp/used" | xargs -r rm -f --
cp "$tmp/check" "$check"
""")

def _resources(_os, _inputs_size):
    return {"cpu": 1, "memory": 1200}

def _cgo_resources(_os, _inputs_size):
    return {"cpu": 1, "memory": 1600}

def _sdk_inputs(ctx):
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
    source = [ctx.file.source_program] if ctx.file.source_program else []
    ctx.actions.run_shell(
        outputs = [cache],
        inputs = depset(source, transitive = [inputs]),
        command = _BUILD,
        arguments = [
            toolchain.sdk.root_file.dirname,
            cache.path,
            files,
            "-trimpath=%s" % ("true" if ctx.attr.trimpath else "false"),
            source[0].path if source else "",
        ] + ctx.attr.packages,
        env = _env(toolchain, cgo = False),
        execution_requirements = {"block-network": "1"},
        resource_set = _resources,
        mnemonic = "GoStdlibCache",
        progress_message = "Compiling pure-Go packages of the declared Go SDK's standard library %{label}",
    )
    return [DefaultInfo(files = depset([cache]), runfiles = ctx.runfiles([cache]))]

go_stdlib_cache = rule(
    implementation = _go_stdlib_cache_impl,
    attrs = {
        "packages": attr.string_list(
            allow_empty = False,
            mandatory = True,
            doc = "Import paths of the standard packages that the tests' temporary modules import.",
        ),
        "source_program": attr.label(
            allow_single_file = [".go"],
            doc = "A program run with -trimpath after the packages are built, so the cache also holds the -trimpath builds of what it imports.",
        ),
        "trimpath": attr.bool(
            doc = "Build the packages with -trimpath, for tests whose go commands all pass it.",
        ),
    },
    toolchains = ["@rules_go//go:toolchain"],
)

def _go_cgo_stdlib_cache_impl(ctx):
    toolchain, inputs, files = _sdk_inputs(ctx)
    cache = ctx.actions.declare_directory(ctx.label.name)
    zig_cache = ctx.actions.declare_directory(ctx.label.name + "_zig")
    check = ctx.actions.declare_file(ctx.label.name + "_check.txt")
    ctx.actions.run_shell(
        outputs = [cache, zig_cache, check],
        inputs = depset([ctx.file._cc, ctx.file._zig], transitive = [inputs, depset(ctx.files._zig_lib)]),
        command = _CGO_BUILD,
        arguments = [toolchain.sdk.root_file.dirname, cache.path, zig_cache.path, files, ctx.file._cc.path, ctx.file._zig.path, check.path],
        env = _env(toolchain, cgo = True),
        execution_requirements = {"block-network": "1"},
        resource_set = _cgo_resources,
        mnemonic = "GoCgoStdlibCache",
        progress_message = "Compiling the declared Go SDK's standard library with cgo, and Zig's runtime libraries, %{label}",
    )
    return [
        DefaultInfo(files = depset([cache]), runfiles = ctx.runfiles([cache])),
        OutputGroupInfo(zig_cache = depset([zig_cache]), check = depset([check])),
    ]

go_cgo_stdlib_cache = rule(
    implementation = _go_cgo_stdlib_cache_impl,
    doc = "The default output is the Go build cache; the zig_cache output group is Zig's global cache, and the check output group is the action's verdict on both.",
    attrs = {
        "_cc": attr.label(default = "//bazel/tools:zig-cc.sh", allow_single_file = True, cfg = "exec"),
        "_zig": attr.label(default = "//bazel/tools:zig", allow_single_file = True, cfg = "exec"),
        "_zig_lib": attr.label(default = "//bazel/tools:zig_lib", allow_files = True, cfg = "exec"),
    },
    toolchains = ["@rules_go//go:toolchain"],
)
