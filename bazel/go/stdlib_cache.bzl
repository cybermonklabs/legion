"""Build the pinned Go standard library for tests that compile temporary modules.

go_stdlib_cache builds it without cgo. go_cgo_stdlib_cache builds, with cgo through zig cc as the
cc tool (bazel/tools/defs.bzl) does, the standard packages a small cgo test binary imports, and
keeps the Zig runtime libraries its links build. A test that names the go_stdlib or go_stdlib_cgo
tool reads the Go cache in place through seedcache (bazel/go/internal/seedcache), and with-tools.sh
copies the Zig cache into the test's own. Each action runs once per target configuration and
again when its key changes: the Go SDK or the script, for go_stdlib_cache also its source_program,
and for the cgo cache also Zig, its lib directory and zig-cc.sh. go_cgo_stdlib_cache's outputs are reproducible: the same key gives the
same bytes in any exec root or output base, so a rebuild elsewhere does not change the keys of the
tests that read them.
"""

def _script(mnemonic, variables, scratch, body):
    return """set -euo pipefail
goroot=$1
out=$PWD/$2
""" + variables + scratch + """mkdir -p "$tmp/sdk" "$out"
# Go embed requires regular files, not the sandbox's input symlinks.
while IFS= read -r file; do
    case "$file" in
        "$goroot"/*) printf '%s\\0' "${file#"$goroot"/}" ;;
        *) printf '""" + mnemonic + """: SDK input is outside %s: %s\\n' "$goroot" "$file" >&2; exit 1 ;;
    esac
done < "$files" | (cd "$goroot" && xargs -0 -r cp -L --reflink=auto --parents -t "$tmp/sdk")
cd "$tmp"
export HOME="$tmp" GOROOT="$tmp/sdk" GOCACHE="$out" GOPATH="$tmp/gopath" GOMODCACHE="$tmp/modules"
""" + body + """# The last field of an action index entry is when go added it (putIndexEntry), which only go's
# test-result expiry reads. It is not part of the cache key: zeroing it makes the output
# reproducible.
find "$out" -type f -name '*-a' -exec sed -i 's/.\\{20\\}$/                   0/' {} +
rm -f -- "$out/trim.txt"
"""

_BUILD = _script("GoStdlibCache", """source=$PWD/$3
files=$4
""", """tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
""", """"$GOROOT/bin/go" build std
# The source replay case runs Go with -trimpath from a materialized registry.
cp -L "$source" .
"$GOROOT/bin/go" run -trimpath -exec /bin/true "${source##*/}"
""")

# The models runner tests a linked Lean model's Go package with `go test -trimpath -count=1`
# (tools/models/internal/runner/go.go). That command on a small cgo package compiles each standard
# package a cgo test binary imports, and its cgo steps and its link run zig cc, which builds
# compiler_rt, the UBSan runtime and the glibc stubs into Zig's global cache.
#
# Zig's outputs record the absolute paths of its lib directory and of its global cache, and the Go
# cache keys of cgo packages hold CC's path, so the build runs under one fixed path with its own
# copies of Zig and zig-cc.sh; flock keeps two builds on one machine from sharing it. That path is
# in /tmp: under linux-sandbox, CI's strategy, each action has its own /tmp; under processwrapper or
# local, /tmp is the host's, and builds from two output bases take turns on the lock. Another user
# that took the same path would make the action fail (permission denied). flock is advisory: a
# program of the same user that does not take the lock could write into the directory while the
# action runs. Remote execution needs a writable /tmp. The script also runs python3 and flock from
# PATH (/usr/bin:/bin), which are not declared inputs: changing them does not change the action's
# key, and a machine without them fails the action. A test still
# compiles runtime/cgo: that package's key holds CC's path, which is in the test's runfiles, and
# CGO_CFLAGS, to which the runner adds a define per model build (tools/models/internal/runner/
# tree.go), and go's package index entries key on GOROOT's path and its files' mtimes. So a second
# build, from GOROOT moved to another path, with another CC path and such a define, keeps of the Go
# cache only the entries it used (go sets the mtime of an entry it uses once that mtime is an hour
# old).
# Zig's global cache is kept without its per-source ZIR (z/) and scratch (tmp/) directories. With
# Go 1.27.3 and Zig 0.17.1 on linux/amd64, a test seeded without them added no new Zig output
# directory, where an empty cache added 32; that check does not see a rebuild into a directory the
# seed already has, and an earlier check, from a seed built at another cache path, recorded a new
# libc_nonshared.a entry that is not explained. The cache is kept with the inode and mtime of each
# manifest entry that is not
# metadata_only zeroed (the size stays): Zig 0.17.1
# (lib/std/Build/Cache.zig, Manifest.File) hashes a file again when its stat differs from the
# entry's, keeps the entry when the digest still matches, and zeroes those fields itself for a
# timestamp it cannot trust (setStat). An entry is size u64, inode u64, mtime i64, digest [16]u8,
# flags u8 (bit 1: metadata_only, whose digest is its stat), the path and a zero byte; one more
# zero byte ends the manifest. Zig names anonymous constants in the order its threads reach them,
# so the first build runs it on one CPU: Zig sizes its thread pool from the CPUs it may run on
# (src/main.zig, thread_limit), and compiler_rt and the UBSan runtime then come out the same bytes.
_CGO_BUILD = _script("GoCgoStdlibCache", """zig_out=$PWD/$3
files=$4
cc=$PWD/$5
zig=$PWD/$6
""", """tmp=/tmp/legion-go-cgo-stdlib-cache
exec 9>"$tmp.lock"
flock 9
rm -rf -- "$tmp"
trap 'rm -rf -- "$tmp"' EXIT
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
# zig-cc.sh keeps Zig's global cache under TEST_TMPDIR.
(cd "$TEST_TMPDIR/zig-cache/global" && cp -R b h o "$zig_out/")
python3 - "$zig_out/h" <<'EOF'
import os, sys
for name in os.listdir(sys.argv[1]):
    path = os.path.join(sys.argv[1], name)
    data = bytearray(open(path, "rb").read())
    off = 0
    while off + 1 < len(data):
        if not data[off + 40] & 2:
            data[off + 8:off + 24] = bytes(16)
        off = data.index(0, off + 41) + 1
    if data and (off + 1 != len(data) or data[off] != 0):
        sys.exit("GoCgoStdlibCache: %s is not a Zig 0.17.1 manifest: no end byte at %d of %d" % (path, off, len(data)))
    open(path, "wb").write(data)
EOF
find "$out" -type f -name '*-[ad]' -exec touch -d '2 hours ago' {} +
find "$out" -type f -name '*-[ad]' | sort > "$tmp/seeded"
mv "$GOROOT" "$tmp/sdk-moved"
GOROOT="$tmp/sdk-moved" CC="$tmp/bin2/zig-cc.sh" LEGION_ZIG="$tmp/zig/zig" CGO_CFLAGS="-O2 -g -DGO_CGO_STDLIB_CACHE_SECOND_BUILD" \\
    "$tmp/sdk-moved/bin/go" test -trimpath -count=1 .
find "$out" -type f -name '*-[ad]' -newermt '1 hour ago' | sort > "$tmp/used"
comm -23 "$tmp/seeded" "$tmp/used" | xargs -r rm -f --
comm -13 "$tmp/seeded" "$tmp/used" | xargs -r rm -f --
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
