"""go_module_proxy: the Go modules of this repository's workspace, as a GOPROXY=file:// tree.

The one Go module mechanism of the tests that run a go command (bazel/tools/defs.bzl's go tool):
every module a go command of such a test downloads comes from this tree, which Bazel keys on the
workspace and module files that name the modules and on the SDK (the host programs it also runs
are named below).

The tree is a build action's output, not a repository rule's. A repository is fetched while its
BUILD file is loaded, so every CI leg that analyzes a test holding it would run `go mod download`
again, some hundreds of MB, even for a test the remote cache serves. An action's output is keyed by
its inputs, so a leg whose go.sum files match an earlier run's reads the tree from the remote
cache, and only where a test that holds it runs.

The action copies the srcs (go.work, go.work.sum, each go.mod and go.sum) into a scratch tree at
their workspace paths and runs, with the SDK rules_go selects for go.work, `go mod download` in
workspace mode at the root and, with GOWORK=off, in each directory holding a go.mod: the modules a
build of the workspace reads, and those a build of one module alone reads. go verifies every
module zip and go.mod it downloads against the go.sum entries of those files, or against
sum.golang.org where they hold none; the action then fails where go added or changed any entry of
them, and where a module zip it kept has no `h1:` line of its module and version in the checked-in
go.sum and go.work.sum files (go in module mode verifies such a zip against sum.golang.org and
writes no sum), so the tree holds no module source the checked-in sums do not pin. A .mod file is
held to its sum line, or to sum.golang.org where the sums hold none, by go alone. It keeps the .mod
and .zip files of the download cache, the form a GOPROXY serves, and writes each .info as
{"Version":"<version>"} alone: the proxy's .info also carries a time and the module's VCS origin,
which no checksum covers and no build reads.
The action reads proxy.golang.org (requires-network), with the host's shell, coreutils and
certificate roots, which its key does not hold; the bytes it keeps are those the sums pin, so its
key is a sound key for them.

raised: releases, each `<module>@<version>`, of modules the workspace requires, with each of which
a test builds the workspace in place of the version the workspace requires
(packages/envoy/scripts/forced-order.sh builds it with a hooked copy of nats-server v2.15.3). Such a
build loads go.mod files no download of the workspace reads: the release requires modules above the
versions the workspace's go.mod files require, and go then reads the go.mod of those modules'
requirements, transitively. For each release the action writes the release's go.mod into a scratch
directory, replaces the module with that directory in a scratch copy of the srcs (go work edit
-replace), and lists the module graph there (`go list -m all`), so the tree holds every go.mod such
a build loads. What the step adds is a function of the release's go.mod and the srcs alone. go
verifies each .mod it fetches against the copy's go.work.sum, or against sum.golang.org where it
holds no line (the checksum database stays on; workspace mode refuses -mod=mod, and its default
writes the new go.mod sums to the copy alone), and the action fails where the listing downloads a
module zip, so the step adds .mod and .info files and no module source.

go_module_proxy_repository: a repository whose one target, :proxy, is that tree. The target is a
build action's all the same; it sits in a repository of its own so that its runfiles are outside
the main repository's, which bazel/sh/harness.sh copies whole into each harness's own tree.
"""

_SCRIPT = """\
set -euo pipefail
go=$PWD/$1
out=$PWD/$2
pinned=$PWD/$3
raised=$4
shift 4
work=$(mktemp -d "${TMPDIR:-/tmp}/go-module-proxy.XXXXXX")
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT
for pair in "$@"; do
  src=${pair%%=*}
  dest=$work/src/${pair#*=}
  mkdir -p "${dest%/*}"
  cp "$src" "$dest"
done
export GOROOT="${go%/bin/go}" GOMODCACHE="$work/cache" GOFLAGS=-modcacherw GOTOOLCHAIN=local \\
  GOPROXY=https://proxy.golang.org GOSUMDB=sum.golang.org GONOSUMDB= GONOPROXY= GOPRIVATE= \\
  GOINSECURE= GOENV=off GOWORK= HOME="$work/home" GOPATH="$work/path"
cp -R "$work/src" "$work/declared"
cd "$work/src"
if [ -f go.work ]; then
  "$go" mod download
fi
while IFS= read -r mod; do
  (cd "${mod%/go.mod}" && GOWORK=off "$go" mod download)
done < <(find . -name go.mod | LC_ALL=C sort)
if ! diff -r "$work/declared" "$work/src" >&2; then
  echo "go_module_proxy: go mod download added or changed the sums above; the tree holds only modules the checked-in go.sum and go.work.sum files pin, so run go mod tidy and commit them" >&2
  exit 1
fi
download=$GOMODCACHE/cache/download
zips() { (cd "$download" && find . -path ./sumdb -prune -o -type f -name '*.zip' -print | LC_ALL=C sort); }
n=0
for release in $raised; do
  n=$((n + 1))
  dir=$work/raised/$n
  mkdir -p "$dir/module"
  gomod=$(cd "$dir" && GOWORK=off "$go" list -m -f '{{.GoMod}}' "$release")
  cp "$gomod" "$dir/module/go.mod"
  cp -R "$work/declared" "$dir/tree"
  (cd "$dir/tree" && "$go" work edit -replace="${release%@*}=$dir/module")
  zips > "$dir/zips"
  (cd "$dir/tree" && "$go" list -m all > /dev/null)
  added=$(zips | LC_ALL=C comm -13 "$dir/zips" -)
  if [ -n "$added" ]; then
    echo "go_module_proxy: the module graph of the workspace with $release downloaded module source, which only .mod and .info files may be: $added" >&2
    exit 1
  fi
done
# Every zip kept is pinned by an h1: line of the checked-in sums (bazel/tools/go-module-pinned.sh,
# whose test is go-module-pinned.test.sh).
find "$work/declared" \\( -name go.sum -o -name go.work.sum \\) -exec cat {} + > "$work/sums"
(cd "$download" && find . -path ./sumdb -prune -o -type f -name '*.zip' -print) > "$work/zips"
if ! bash "$pinned" "$work/sums" "$work/zips"; then
  echo "go_module_proxy: the tree holds only modules the checked-in sums pin, so run go mod tidy where those modules are required and commit the sums" >&2
  exit 1
fi
mkdir -p "$out"
cd "$download"
find . -path ./sumdb -prune -o -type f \\( -name '*.mod' -o -name '*.zip' \\) -print0 \\
  | xargs -0 cp --parents -t "$out"
find . -path ./sumdb -prune -o -type f -name '*.info' -print | while IFS= read -r info; do
  version=$(sed -n 's/^{"Version":"\\([^"]*\\)".*/\\1/p' "$info")
  [ -n "$version" ] || { echo "go_module_proxy: $info names no Version" >&2; exit 1; }
  mkdir -p "$out/${info%/*}"
  printf '{"Version":"%s"}\\n' "$version" > "$out/$info"
done
"""

def _go_module_proxy_impl(ctx):
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    out = ctx.actions.declare_directory(ctx.label.name)
    args = ctx.actions.args()
    args.add(sdk.go)
    args.add(out.path)
    args.add(ctx.file._pinned)
    for release in ctx.attr.raised:
        if "@" not in release or " " in release:
            fail("go_module_proxy %s: raised entry %r is no <module>@<version>" % (ctx.label, release))
    args.add(" ".join(ctx.attr.raised))
    for src in ctx.files.srcs:
        if src.basename not in ("go.work", "go.work.sum", "go.mod", "go.sum"):
            fail("go_module_proxy %s: %s is no go.work, go.work.sum, go.mod or go.sum" % (ctx.label, src.short_path))
        args.add("%s=%s" % (src.path, src.short_path))
    ctx.actions.run_shell(
        command = _SCRIPT,
        arguments = [args],
        inputs = depset(ctx.files.srcs + [ctx.file._pinned, sdk.go, sdk.root_file], transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers]),
        outputs = [out],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"requires-network": "1"},
        mnemonic = "GoModuleProxy",
        progress_message = "Downloading the Go modules %{label} names",
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles([out]))]

go_module_proxy = rule(
    implementation = _go_module_proxy_impl,
    attrs = {
        "srcs": attr.label_list(allow_files = True, mandatory = True, doc = "go.work, go.work.sum and each go.mod and go.sum whose modules the tree holds, at their workspace paths: //:go_work, and a test module's go.mod and go.sum beside it."),
        "raised": attr.string_list(doc = "Releases, each <module>@<version>, with which a test builds the workspace in place of the version it requires: the tree also holds every go.mod that build loads (the module docstring)."),
        "_pinned": attr.label(default = Label("//bazel/tools:go-module-pinned.sh"), allow_single_file = True, doc = "The check that every kept zip has an h1: line in the srcs' sums."),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "The modules the srcs name, downloaded and verified against their go.sum entries, as a GOPROXY=file:// tree.",
)

def _go_module_proxy_repository_impl(rctx):
    rctx.file("BUILD.bazel", """load("@@//bazel/go:module_proxy.bzl", "go_module_proxy")

go_module_proxy(
    name = "proxy",
    srcs = {srcs},
    raised = {raised},
    visibility = ["//visibility:public"],
)
""".format(srcs = json.encode(rctx.attr.srcs), raised = json.encode(rctx.attr.raised)))

go_module_proxy_repository = repository_rule(
    implementation = _go_module_proxy_repository_impl,
    attrs = {
        "srcs": attr.string_list(mandatory = True, doc = "The labels of the main repository whose modules the tree holds, written canonical: @@//:go_work."),
        "raised": attr.string_list(doc = "go_module_proxy's raised: releases, each <module>@<version>, with which a test builds the workspace in place of the version it requires."),
    },
    doc = "A repository whose target :proxy is the go_module_proxy of srcs.",
)
