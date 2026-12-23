"""Build the declared go tool's standard-library and dependency cache."""

_LIST = """set -eu
lister=$1 out=$2 work=$3 skeleton=$4
shift 4
"$lister" "$work" "$skeleton" "$@" > "$out"
"""

_BUILD = """set -euo pipefail
go=$PWD/$1 goroot=$PWD/$2 proxy=$PWD/$3 out=$PWD/$4 list=$PWD/$5 cc_id=$PWD/$6 cc_id_script=$PWD/$7
shift 7
keyed=$(cat "$cc_id")
here=$(bash "$cc_id_script")
if [ "$here" != "$keyed" ]; then
    printf 'go_build_cache: C compiler identity differs from %s:\\n%s\\nkeyed on:\\n%s\\n' "$cc_id" "$here" "$keyed" >&2
    echo 'Run bazel fetch --force --repo=@go_build_cache with an action PATH that finds the same gcc.' >&2
    exit 1
fi

tmp=$(mktemp -d)
modcache=$tmp/mod
trap 'chmod -R u+w "$modcache"; rm -rf "$modcache" "$tmp"' EXIT
mkdir "$modcache"
# Go keys module packages by absolute source directory. Use the same path as tests only in
# Bazel's private /tmp, and reserve it without ever reading an existing module cache.
if awk '$5 == "/tmp" && $4 ~ /\\/_hermetic_tmp$/ {found = 1} END {exit !found}' /proc/self/mountinfo 2>/dev/null &&
    mkdir /tmp/legion-go-modcache; then
    modcache=/tmp/legion-go-modcache
fi
for pair in "$@"; do
    src=${pair%%=*}
    dest=$tmp/workspace/${pair#*=}
    mkdir -p "${dest%/*}"
    cp "$src" "$dest"
done
work=$tmp/workspace/go.work
export HOME="$tmp" GOROOT="$goroot" GOCACHE="$out" GOMODCACHE="$modcache" \\
    GOPATH="$tmp/path" GOENV=off GOFLAGS=-modcacherw GOWORK="$work" GOTOOLCHAIN=local \\
    GOPROXY="file://$proxy" GOSUMDB=off GONOSUMDB='' GONOPROXY='' GOPRIVATE='' GOINSECURE=''
cd "${work%/*}"
packages=()
while IFS= read -r package; do packages+=("$package"); done < "$list"
[ "${#packages[@]}" -gt 0 ] || { echo 'go_build_cache: import list is empty' >&2; exit 1; }
"$go" build "${packages[@]}"
rm -f "$out/trim.txt"
# The last 20 columns of a Go cache index record store a timestamp, not part of the key.
find "$out" -type f -name '*-a' -exec sed -i.bak 's/.\\{20\\}$/                   0/' {} +
find "$out" -type f -name '*-a.bak' -delete
"""

def _build_resources(_os, _inputs_size):
    return {"cpu": 8, "memory": 6000}

def _go_build_cache_impl(ctx):
    toolchain = ctx.toolchains["@rules_go//go:toolchain"]
    sdk = toolchain.sdk
    work = [f for f in ctx.files.go_work if f.short_path == "go.work"]
    if len(work) != 1:
        fail("go_build_cache %s: go_work must include the root go.work" % ctx.label)
    work = work[0]
    env = {
        "CC": "gcc",
        "CGO_ENABLED": "1" if ctx.attr.cgo else "0",
        "GOARCH": toolchain.default_goarch,
        "GOOS": toolchain.default_goos,
    }

    imports = ctx.actions.declare_file(ctx.label.name + "_imports.txt")
    ctx.actions.run_shell(
        outputs = [imports],
        inputs = [work, ctx.file.skeleton],
        tools = [ctx.executable._lister],
        command = _LIST,
        arguments = [ctx.executable._lister.path, imports.path, work.path, ctx.file.skeleton.path] + ctx.attr.modules,
        env = env,
        mnemonic = "GoCacheImports",
        progress_message = "Listing the packages %{label} compiles",
    )

    cache = ctx.actions.declare_directory(ctx.label.name)
    args = ctx.actions.args()
    args.add_all([
        sdk.go.path,
        sdk.root_file.dirname,
        ctx.file.proxy.path,
        cache.path,
        imports.path,
        ctx.file.cc_id.path,
        ctx.file._cc_id_script.path,
    ])
    for src in ctx.files.go_work:
        if src.owner.workspace_name or src.basename not in ("go.work", "go.work.sum", "go.mod", "go.sum"):
            fail("go_build_cache %s: %s is not a workspace module file" % (ctx.label, src.short_path))
        args.add("%s=%s" % (src.path, src.short_path))
    ctx.actions.run_shell(
        outputs = [cache],
        inputs = depset(
            ctx.files.go_work + [ctx.file.proxy, imports, ctx.file.cc_id, ctx.file._cc_id_script, sdk.root_file, sdk.package_list],
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        tools = [sdk.go],
        command = _BUILD,
        arguments = [args],
        env = env,
        execution_requirements = {
            "block-network": "1",
            "no-remote-cache": "1",
            "no-remote-exec": "1",
        },
        use_default_shell_env = True,
        resource_set = _build_resources,
        mnemonic = "GoBuildCache",
        progress_message = "Compiling the declared go's shared build cache %{label}",
    )
    return [DefaultInfo(files = depset([cache]), runfiles = ctx.runfiles([cache]))]

go_build_cache = rule(
    implementation = _go_build_cache_impl,
    attrs = {
        "cc_id": attr.label(allow_single_file = True, mandatory = True),
        "cgo": attr.bool(mandatory = True),
        "go_work": attr.label(mandatory = True),
        "modules": attr.string_list(mandatory = True),
        "proxy": attr.label(allow_single_file = True, mandatory = True),
        "skeleton": attr.label(allow_single_file = True, mandatory = True),
        "_cc_id_script": attr.label(default = Label("//bazel/go:cc-id.sh"), allow_single_file = True),
        "_lister": attr.label(
            default = Label("//tools/go-cache-imports"),
            executable = True,
            cfg = "exec",
        ),
    },
    toolchains = ["@rules_go//go:toolchain"],
)

def _go_build_cache_repository_impl(rctx):
    script = rctx.path(Label("//bazel/go:cc-id.sh"))
    result = rctx.execute(["bash", script])
    if result.return_code != 0:
        fail("go_build_cache_repository: cc-id.sh failed: " + result.stderr)
    rctx.file("cc_id.txt", result.stdout)

    for directory in rctx.getenv("PATH", "").split(":"):
        if directory.startswith("/"):
            rctx.watch(directory.rstrip("/") + "/gcc")
    gcc = rctx.which("gcc")
    if gcc:
        cc1 = rctx.execute([gcc, "-print-prog-name=cc1"], environment = {"LC_ALL": "C"}).stdout.strip()
        if cc1.startswith("/") and rctx.path(cc1).exists:
            rctx.watch(cc1)

    rctx.file("BUILD.bazel", """load("@@//bazel/go:build_cache.bzl", "go_build_cache")

exports_files(["cc_id.txt"])

go_build_cache(
    name = "build_cache",
    cc_id = "cc_id.txt",
    cgo = {cgo},
    go_work = {go_work},
    modules = {modules},
    proxy = {proxy},
    skeleton = {skeleton},
    visibility = ["//visibility:public"],
)
""".format(
        cgo = "True" if gcc else "False",
        go_work = json.encode(rctx.attr.go_work),
        modules = json.encode(rctx.attr.modules),
        proxy = json.encode(str(rctx.attr.proxy)),
        skeleton = json.encode(rctx.attr.skeleton),
    ))

go_build_cache_repository = repository_rule(
    implementation = _go_build_cache_repository_impl,
    attrs = {
        "go_work": attr.string(mandatory = True),
        "modules": attr.string_list(mandatory = True),
        "proxy": attr.label(mandatory = True),
        "skeleton": attr.string(mandatory = True),
    },
)
