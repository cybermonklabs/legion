"""go_module_cache: the Go module cache that `go list -deps` of some packages reads, built once.

The action checks the downloaded modules against go.sum and extracts them once for the release
dependency listings. The go_legion_release tool supplies the action's output to those tests.

The action copies the module files (//:go_work) and a go_import_skeleton of the packages'
sources, the Go files cut after their imports, to a scratch tree at their workspace paths. In
`module`, for each of `platforms`, it runs `go list -deps -json` of `packages` with
CGO_ENABLED=0, GOOS and GOARCH, over the module proxy into a scratch GOMODCACHE, with the go tool's
environment (with-tools.sh). The skeleton holds each file's build constraints and imports, so go
reads the same packages of other modules as it reads for the full sources, and an edit below a
file's imports leaves the action's key, and its output, as they were.

The output keeps of that GOMODCACHE only what such a listing reads:
- cache/download without the module zips: the .mod file of each module of the build list, and the
  .info and .ziphash of each module go extracted. go takes an extracted directory with a .ziphash
  as complete, checks the .ziphash against go.sum, and reads no zip.
- each package directory the listing read, its files but not its subdirectories, and each file a
  package embeds.
- each extracted module's own top-level files. go looks in every module of the build list whose
  path prefixes an import path, so it needs the root directory of a module that provides none of
  the packages (cloud.google.com/go/compute for cloud.google.com/go/compute/metadata). The files
  keep that directory in the tree: Bazel keeps no empty directory of a tree artifact.
The action checks its own platforms and packages by listing them again over the kept tree,
made read-only, with GOPROXY=off. It fails unless each listing's output is the same, byte for byte.

A test names the tree through the go_legion_release tool: with-tools.sh sets GOMODCACHE to it,
GOPROXY=off and CGO_ENABLED=0, so a module the tree lacks fails the listing and is never fetched
within the test's deadline. go cannot take the module's lock in the read-only tree (`open
.../cache/download/<module>/@v/<version>.lock: permission denied`); a user who can write it, such
as root, gets `module lookup disabled by GOPROXY=off`. A sandbox links each file of the tree into
the test, and go refuses to embed a link ("cannot embed irregular file"), so with-tools.sh names
the directory the link of the tree's legion-module-cache file points into, whose files are
Bazel's own.

go_module_cache_repository supplies :modcache and the platforms read from the release manifest.
The tree sits in a repository of its own so source_tree copies the main runfiles without it.
"""

_SCRIPT = """\
set -euo pipefail
go=$PWD/$1
proxy=$PWD/$2
skeleton=$PWD/$3
module_files=$4
module=$5
packages=$6
out=$PWD/$7
shift 7
work=$(mktemp -d "$PWD/go-module-cache.XXXXXX")
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT
mkdir -p "$work/ws" "$work/home" "$work/tmp"
cp -R "$skeleton/." "$work/ws/"
chmod -R u+w "$work/ws"
while IFS= read -r file; do
  mkdir -p "$work/ws/$(dirname "$file")"
  cp "$file" "$work/ws/$file"
done <"$module_files"
export HOME="$work/home" TMPDIR="$work/tmp" GOROOT="${go%/bin/go}"
export GOSUMDB=off GONOSUMDB= GONOPROXY= GOPRIVATE= GOINSECURE= GOENV=off GOWORK= GOTOOLCHAIN=local
export GOFLAGS=-modcacherw GOCACHE="$work/cache" GOPATH="$work/path" CGO_ENABLED=0
cache=$work/modcache
read -ra listed <"$packages"
list() { # <GOPROXY> <platform> <go list flags>...
  GOPROXY=$1 GOOS=${2%/*} GOARCH=${2#*/} GOMODCACHE=$cache "$go" -C "$work/ws/$module" list -deps "${@:3}" "${listed[@]}"
}
for platform in "$@"; do
  list "file://$proxy" "$platform" -json >/dev/null
done

# Each listing over the full module cache, and what the listings read there: each package
# directory of a module and each file a package embeds.
for platform in "$@"; do
  list off "$platform" -json >"$work/full-${platform/\\//-}.json"
  list off "$platform" -f '{{if .Module}}{{if .Module.Version}}{{.Dir}}{{"\\n"}}{{range .EmbedFiles}}{{$.Dir}}/{{.}}{{"\\n"}}{{end}}{{end}}{{end}}'
done | LC_ALL=C sort -u >"$work/read.txt"

mv "$cache" "$work/full"
mkdir -p "$cache"
# The paths, under the full cache, of each file kept: the download cache without the zips, each
# file of a directory read (not of its subdirectories), each embedded file, and each top-level file
# of an extracted module's root. One find and one cp: a copy per directory took most of the time.
cd "$work/full"
{
  awk -v prefix="$cache/" 'index($0, prefix) == 1 { print substr($0, length(prefix) + 1) }' "$work/read.txt"
  find cache/download -name '*.ziphash' -printf '%P\\n' | while IFS= read -r hash; do
    version=${hash##*/}
    printf '%s@%s\\n' "${hash%/@v/*}" "${version%.ziphash}"
  done
} | xargs -r -d '\\n' sh -c 'exec find "$@" -maxdepth 1 -type f' find >"$work/kept.txt"
find cache/download -type f ! -name '*.zip' ! -name '*.lock' ! -name '*.partial' >>"$work/kept.txt"
LC_ALL=C sort -u -o "$work/kept.txt" "$work/kept.txt"
xargs -r -d '\\n' cp --parents -p -t "$cache" <"$work/kept.txt"
cd "$OLDPWD"

# The kept tree, read-only and with no proxy, answers each listing as the full cache did. A new
# build cache: go keeps an index of each module directory there, and would answer from the full
# cache's index instead of reading the kept files.
rm -rf "$work/full"
chmod -R a-w "$cache"
export GOCACHE="$work/kept-cache"
for platform in "$@"; do
  list off "$platform" -json >"$work/kept.json"
  cmp -s "$work/full-${platform/\\//-}.json" "$work/kept.json" || {
    echo "go_module_cache: $platform: go list -deps -json ${listed[*]} over the kept tree differs from its listing over the full module cache:" >&2
    diff "$work/full-${platform/\\//-}.json" "$work/kept.json" | head -40 >&2
    exit 1
  }
done
chmod -R u+w "$cache"
mv "$cache"/* "$out"/
echo 'The Go module cache of bazel/go/module_cache.bzl. with-tools.sh finds the tree through this file.' >"$out/legion-module-cache"
echo "go_module_cache: $(find "$out" -type f | wc -l) files, $(du -sm -- "$out" | cut -f1) MB, of $(wc -l <"$work/read.txt") package directories and embedded files" >&2
"""

def _go_module_cache_impl(ctx):
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    out = ctx.actions.declare_directory(ctx.label.name)
    module_files = ctx.actions.declare_file(ctx.label.name + ".modules")
    ctx.actions.write(module_files, "".join([f.path + "\n" for f in ctx.files.module_files]))
    packages = ctx.actions.declare_file(ctx.label.name + ".packages")
    ctx.actions.write(packages, " ".join(ctx.attr.packages) + "\n")
    for platform in ctx.attr.platforms:
        goos, _, goarch = platform.partition("/")
        if not goos or not goarch or "/" in goarch:
            fail("go_module_cache %s: %r is no GOOS/GOARCH" % (ctx.label, platform))
    for src in ctx.files.module_files:
        if src.owner.workspace_root or src.path != src.short_path:
            fail("go_module_cache %s: %s is no source file of the main repository" % (ctx.label, src.short_path))
    ctx.actions.run_shell(
        command = _SCRIPT,
        arguments = [sdk.go.path, ctx.file.proxy.path, ctx.file.skeleton.path, module_files.path, ctx.attr.module, packages.path, out.path] + ctx.attr.platforms,
        inputs = depset(
            [module_files, packages, ctx.file.proxy, ctx.file.skeleton, sdk.go, sdk.root_file] + ctx.files.module_files,
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        outputs = [out],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"block-network": "1"},
        mnemonic = "GoModuleCache",
        progress_message = "Keeping the Go modules the listings of %{label} read",
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles([out]))]

go_module_cache = rule(
    implementation = _go_module_cache_impl,
    attrs = {
        "module": attr.string(mandatory = True, doc = "The directory, from the repository's root, of the Go module the listings run in."),
        "module_files": attr.label_list(allow_files = True, mandatory = True, doc = "go.work, go.work.sum and each go.mod and go.sum, at their workspace paths: //:go_work."),
        "packages": attr.string_list(mandatory = True, doc = "The package patterns listed, relative to module."),
        "platforms": attr.string_list(mandatory = True, doc = "The GOOS/GOARCH pairs listed."),
        "proxy": attr.label(default = Label("@go_module_proxy//:proxy"), allow_single_file = True, doc = "The GOPROXY=file:// tree the modules come from (bazel/go/module_proxy.bzl)."),
        "skeleton": attr.label(mandatory = True, allow_single_file = True, doc = "A go_import_skeleton of the listed packages' sources."),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "A read-only GOMODCACHE holding what `go list -deps` of packages reads on each platform (the module docstring).",
)

def _go_module_cache_repository_impl(rctx):
    manifest = rctx.attr.platform_manifest
    platforms = json.decode(rctx.read(manifest)).get(rctx.attr.platform_key)
    if type(platforms) != "list" or not platforms:
        fail("%s lists no platforms for %s" % (manifest, rctx.attr.platform_key))
    rctx.file("platforms.bzl", "PLATFORMS = %s\n" % json.encode(platforms))
    rctx.file("BUILD.bazel", """load("@@//bazel/go:module_cache.bzl", "go_module_cache")
load(":platforms.bzl", "PLATFORMS")

go_module_cache(
    name = "modcache",
    module = {module},
    module_files = {module_files},
    packages = {packages},
    platforms = PLATFORMS,
    skeleton = {skeleton},
    visibility = ["//visibility:public"],
)
""".format(
        module = json.encode(rctx.attr.module),
        module_files = json.encode(rctx.attr.module_files),
        packages = json.encode(rctx.attr.packages),
        skeleton = json.encode(rctx.attr.skeleton),
    ))

go_module_cache_repository = repository_rule(
    implementation = _go_module_cache_repository_impl,
    attrs = {
        "module": attr.string(mandatory = True, doc = "The module path within the workspace, as in go_module_cache."),
        "module_files": attr.string_list(mandatory = True, doc = "Canonical labels of workspace and module files, for example @@//:go_work."),
        "packages": attr.string_list(mandatory = True, doc = "The package patterns listed, relative to module."),
        "platform_key": attr.string(mandatory = True, doc = "The key of the GOOS/GOARCH list in the release manifest."),
        "platform_manifest": attr.label(allow_single_file = True, mandatory = True, doc = "The release target JSON file."),
        "skeleton": attr.string(mandatory = True, doc = "The canonical label of the import skeleton."),
    },
    doc = "A repository with :modcache and the manifest's release platforms for the tests that read it.",
)
