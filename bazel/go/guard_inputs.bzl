_BUILD = """set -euo pipefail
go=$PWD/$1 goroot=$PWD/$2 proxy=$PWD/$3 out=$PWD/$4 helper=$PWD/$5 sources=$6 generated=$7
tmp=$(mktemp -d)
trap 'chmod -R u+w "$tmp" 2>/dev/null; rm -rf "$tmp"' EXIT
mkdir -p "$tmp/src" "$tmp/home"
xargs -r -d '\\n' cp -RL --parents -t "$tmp/src" < "$sources"
while IFS= read -r pair; do
  dest=$tmp/src/${pair#*=}
  mkdir -p "${dest%/*}"
  cp -RL "${pair%%=*}" "$dest"
done < "$generated"
cd "$tmp/src/packages/envoy"
export HOME="$tmp/home" GOROOT="$goroot" GOCACHE="$tmp/cache" GOMODCACHE="$tmp/modcache" \\
  GOPATH="$tmp/path" GOENV=off GOFLAGS=-modcacherw GOWORK='' GOTOOLCHAIN=local \\
  GOPROXY="file://$proxy" GOSUMDB=off GONOSUMDB='' GONOPROXY='' GOPRIVATE='' GOINSECURE='' GOMAXPROCS=4
"$go" list -p 4 -trimpath -deps -export -json=ImportPath,Dir,GoFiles,Export,Module,DepOnly,Deps \\
  ./internal/dispatch/... ./cmd/dispatch ./internal/dispatch/api/testdata/writeguards > "$tmp/packages.json"
"$helper" "$out" "$tmp/src" < "$tmp/packages.json"
"""

def _resources(_os, _inputs_size):
    return {"cpu": 4, "memory": 8500}

def _generated_pair(src):
    return "%s=%s" % (src.path, src.short_path)

def _go_guard_inputs_impl(ctx):
    toolchain = ctx.toolchains["@rules_go//go:toolchain"]
    sdk = toolchain.sdk
    files = depset(ctx.files.srcs).to_list()
    for src in files:
        if src.owner.workspace_name or src.short_path.startswith("../"):
            fail("%s: %s is not a main-repository source" % (ctx.label, src.short_path))
    bundle = ctx.actions.declare_directory(ctx.label.name)
    args = ctx.actions.args()
    args.add(sdk.go)
    args.add(sdk.root_file.dirname)
    args.add(ctx.file._proxy.path)
    args.add(bundle.path)
    args.add(ctx.executable._producer)
    sources = ctx.actions.args()
    sources.set_param_file_format("multiline")
    sources.use_param_file("%s", use_always = True)
    sources.add_all([src for src in files if src.is_source])
    generated = ctx.actions.args()
    generated.set_param_file_format("multiline")
    generated.use_param_file("%s", use_always = True)
    generated.add_all([src for src in files if not src.is_source], map_each = _generated_pair)
    ctx.actions.run_shell(
        inputs = depset(files + [ctx.file._proxy, sdk.root_file, sdk.package_list], transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers]),
        tools = [sdk.go, ctx.attr._producer[DefaultInfo].files_to_run],
        outputs = [bundle],
        command = _BUILD,
        arguments = [args, sources, generated],
        env = {
            "CGO_ENABLED": "0",
            "GOARCH": toolchain.default_goarch,
            "GOOS": toolchain.default_goos,
            "PATH": "/usr/bin:/bin",
        },
        resource_set = _resources,
        mnemonic = "GoGuardInputs",
        progress_message = "Preparing the Dispatch guard inputs %{label}",
    )
    return [DefaultInfo(files = depset([bundle]), runfiles = ctx.runfiles(files = [bundle]))]

go_guard_inputs = rule(
    implementation = _go_guard_inputs_impl,
    attrs = {
        "srcs": attr.label_list(allow_files = True, mandatory = True),
        "_producer": attr.label(default = Label("//tools/go-guard-inputs"), executable = True, cfg = "exec"),
        "_proxy": attr.label(default = Label("@go_module_proxy//:proxy"), allow_single_file = True),
    },
    toolchains = ["@rules_go//go:toolchain"],
)
