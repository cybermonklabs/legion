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
their paths in their own repository and runs, with the SDK rules_go selects for go.work,
`go mod download` in workspace mode at the root and, with GOWORK=off, in each directory holding a
go.mod: the modules a build of the workspace reads, and those a build of one module alone reads.
Where the srcs hold a go.work, it also loads, in a copy, the module graph go work sync loads for
each module of the workspace: the sync adds to each module's requirements, as go get would, every
module that provides a package to the module or to a test of any package it loads, at the version
the workspace selects, and so reads the go.mod of versions no build selects. The copy cannot learn
those modules without the sources, so it requires every module whose `h1:` line the module's go.sum
holds (go mod tidy keeps one for each of them) at the workspace's version, and runs
`go get go@<its go line>`, which loads that graph as the sync's edit does; what that go get writes
in the copy is dropped. It also downloads, outside any module, each module zip go.work.sum pins:
go.work.sum holds what a download in another workspace of these modules needs, such as the worker
image's (go.work less the modules its Dockerfile drops, .github/scripts/check-go-work-sum.sh),
which selects versions no download above reads. go verifies every module zip and go.mod it
downloads against the go.sum entries of those files, or against sum.golang.org where they hold
none; the action then fails where go added or changed any entry of them in the scratch tree, and
where a module zip it kept has no `h1:` line of its module and version in the checked-in go.sum and
go.work.sum files (go in module mode verifies such a zip against sum.golang.org and writes no sum),
so the tree holds no module source the checked-in sums do not pin. A .mod file is held to its sum
line, or to sum.golang.org where the sums hold none, by go alone. It keeps the .mod and .zip files
of the download cache, the form a GOPROXY serves, and writes each .info as {"Version":"<version>"}
alone: the proxy's .info also carries a time and the module's VCS origin, which no checksum covers
and no build reads.
The action reads proxy.golang.org (requires-network), with the host's shell, coreutils and
certificate roots, which its key does not hold; the bytes it keeps are those the sums pin, so its
key is a sound key for them.

go_module_proxy_repository: a repository whose one target, :proxy, is that tree. The target is a
build action's all the same; it sits in a repository of its own so that its runfiles are outside
the main repository's, which bazel/sh/harness.sh copies whole into each harness's own tree.
"""

_SCRIPT = """\
set -euo pipefail
go=$PWD/$1
out=$PWD/$2
pinned=$PWD/$3
shift 3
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
  echo "go_module_proxy: go mod download added or changed the sums above; the tree holds only modules the checked-in go.sum and go.work.sum files pin, so commit the sums a download needs: for a module's go.sum, run go mod tidy in that module; for go.work.sum, run go mod download all at the repository root with the checksum database on, as .github/scripts/check-go-work-sum.sh advises" >&2
  exit 1
fi
if [ -f go.work ]; then
  cp -R "$work/declared" "$work/sync"
  (
    cd "$work/sync"
    "$go" list -m -f '{{if .Version}}{{.Path}} {{.Version}}{{end}}' all > "$work/selected"
    "$go" list -m -f '{{.Dir}}' > "$work/uses"
    while IFS= read -r dir; do
      [ -f "$dir/go.sum" ] || continue
      awk 'NR == FNR { if (substr($3, 1, 3) == "h1:" && substr($2, length($2) - 6) != "/go.mod") h1[$1] = 1; next }
        $1 in h1 { print "-require=" $1 "@" $2 }' "$dir/go.sum" "$work/selected" > "$work/requires"
      cd "$dir"
      xargs -r -a "$work/requires" "$go" mod edit
      GOWORK=off "$go" get "go@$(sed -n 's/^go //p' go.mod)"
    done < "$work/uses"
  )
fi
# go.work.sum also pins what a download in another workspace of these modules reads: the worker
# image's, go.work less the modules its Dockerfile drops (.github/scripts/check-go-work-sum.sh),
# selects versions that no download above reads. So each module zip go.work.sum pins is fetched
# too, outside any module, where go verifies it against sum.golang.org.
if [ -f "$work/declared/go.work.sum" ]; then
  mkdir "$work/pinned"
  awk 'substr($3, 1, 3) == "h1:" && substr($2, length($2) - 6) != "/go.mod" { print $1 "@" $2 }' "$work/declared/go.work.sum" > "$work/work-sum-zips"
  (cd "$work/pinned" && GOWORK=off xargs -r -a "$work/work-sum-zips" "$go" mod download)
fi
download=$GOMODCACHE/cache/download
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
    for src in ctx.files.srcs:
        if src.basename not in ("go.work", "go.work.sum", "go.mod", "go.sum"):
            fail("go_module_proxy %s: %s is no go.work, go.work.sum, go.mod or go.sum" % (ctx.label, src.short_path))

        # A file of another repository (dispatch-readme-guard's revisions.bzl names one revision's
        # go.mod and go.sum) goes at its path in that repository, as a main repository file does.
        root = src.owner.workspace_root
        args.add("%s=%s" % (src.path, src.path[len(root) + 1:] if root else src.short_path))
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
    visibility = ["//visibility:public"],
)
""".format(srcs = json.encode(rctx.attr.srcs)))

go_module_proxy_repository = repository_rule(
    implementation = _go_module_proxy_repository_impl,
    attrs = {
        "srcs": attr.string_list(mandatory = True, doc = "The labels of the main repository whose modules the tree holds, written canonical: @@//:go_work."),
    },
    doc = "A repository whose target :proxy is the go_module_proxy of srcs.",
)
