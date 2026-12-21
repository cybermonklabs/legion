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
go verifies every module zip and go.mod it downloads against the go.sum entries of those files, or
against sum.golang.org where they hold none; the action then fails where go added or changed any
entry of them, and where a module zip it kept has no `h1:` line of its module and version in the
checked-in go.sum and go.work.sum files (go in module mode verifies such a zip against
sum.golang.org and writes no sum), so the tree holds no module source the checked-in sums do not
pin. A .mod file is held to its sum line, or to sum.golang.org where the sums hold none, by go
alone. It keeps the .mod and .zip files of the download cache, the form a GOPROXY serves, and
writes each .info as {"Version":"<version>"} alone: the proxy's .info also carries a time and the
module's VCS origin, which no checksum covers and no build reads.
The action reads proxy.golang.org (requires-network), with the host's shell, coreutils and
certificate roots, which its key does not hold; the bytes it keeps are those the sums pin, so its
key is a sound key for them.

graph: the tree of the check that reads every module of each build list
(.github/scripts/check-go-work-sum.sh: go mod download all, go work sync, and go mod tidy with no
workspace). The action runs `go mod download all` in place of `go mod download`, at the root and in
each directory holding a go.mod, so the tree also holds each module of a build list that provides
no package. go work sync and go mod tidy read more: the go.mod of versions that only the edit each
makes to one module's requirements reaches, which depends on which packages import which. So the
action also takes skeleton, the workspace's Go files cut after their imports (go_import_skeleton),
and runs those two commands there as the check runs them on the sources, keeping what they fetch.
The skeleton, not the sources, is its input, so an edit that changes no import leaves its key, and
the tree, as they were. That check's verdict is whether a download adds a sum or a command changes
a go.mod, so the action keeps what go downloads whether or not the checked-in sums pin it, and
fails only where a command fails: go still verifies each zip and .mod against those sums, or
against sum.golang.org where they hold none.

go_import_skeleton: that skeleton, written by tools/bazelci/cmd/go-import-skeleton from srcs' .go
files, at their paths, with each go.mod whole (a nested module's go.mod marks where its parent's
packages end). .github/scripts:check_go_work_sum reads it in place of the sources too.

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
# GO_MODULE_PROXY_SKELETON (the rule's skeleton, with graph): the workspace's Go files cut after
# their imports, and its go.mod files, at their paths.
skeleton=${GO_MODULE_PROXY_SKELETON:+$PWD/$GO_MODULE_PROXY_SKELETON}
cp -R "$work/src" "$work/declared"
cd "$work/src"
# GO_MODULE_PROXY_GRAPH (the rule's graph): every module of each build list, `go mod download all`.
graph=${GO_MODULE_PROXY_GRAPH:+all}
if [ -f go.work ]; then
  "$go" mod download $graph
fi
while IFS= read -r mod; do
  (cd "${mod%/go.mod}" && GOWORK=off "$go" mod download $graph)
done < <(find . -name go.mod | LC_ALL=C sort)
if [ -n "$skeleton" ]; then
  # The check's two commands that read packages, as it runs them (check-go-work-sum.sh), on the
  # checked-in module files (the downloads above add sums to them) with the skeleton beside them:
  # go mod tidy -diff with no workspace in each module of the srcs that commits a go.sum, then go
  # work sync, each with a writable build cache, where go writes the module index it loads
  # packages through. A tidy that would change a module prints its diff and exits 1, which is that
  # check's verdict, not this action's; one that prints no diff could not run.
  mkdir -p "$work/pristine"
  # -L: a sandbox stages the skeleton's files as links to read-only files.
  cp -RL "$skeleton/." "$work/pristine/"
  chmod -R u+w "$work/pristine"
  cp -R "$work/declared/." "$work/pristine/"
  chmod -R u+w "$work/pristine"
  (cd "$work/declared" && find . -name go.mod | LC_ALL=C sort) > "$work/mods"
  cd "$work/pristine"
  while IFS= read -r mod; do
    dir=${mod%/go.mod}
    [ -f "$dir/go.sum" ] || continue
    code=0
    (cd "$dir" && GOWORK=off GOCACHE="$work/gocache" "$go" mod tidy -diff) > "$work/tidy.diff" || code=$?
    if [ "$code" != 0 ] && [ ! -s "$work/tidy.diff" ]; then
      echo "go_module_proxy: go mod tidy -diff in $dir failed with no diff" >&2
      exit 1
    fi
  done < "$work/mods"
  if [ -f go.work ]; then
    GOCACHE="$work/gocache" "$go" work sync
  fi
  cd "$work/src"
fi
if [ -z "$graph" ] && ! diff -r "$work/declared" "$work/src" >&2; then
  echo "go_module_proxy: go mod download added or changed the sums above; the tree holds only modules the checked-in go.sum and go.work.sum files pin, so run go mod tidy and commit them" >&2
  exit 1
fi
download=$GOMODCACHE/cache/download
# Every zip kept is pinned by an h1: line of the checked-in sums (bazel/tools/go-module-pinned.sh,
# whose test is go-module-pinned.test.sh).
find "$work/declared" \\( -name go.sum -o -name go.work.sum \\) -exec cat {} + > "$work/sums"
(cd "$download" && find . -path ./sumdb -prune -o -type f -name '*.zip' -print) > "$work/zips"
if [ -z "$graph" ] && ! bash "$pinned" "$work/sums" "$work/zips"; then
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
    env = {"PATH": "/usr/bin:/bin"}
    skeleton = []
    if ctx.attr.graph:
        env["GO_MODULE_PROXY_GRAPH"] = "1"
        if ctx.file.skeleton:
            env["GO_MODULE_PROXY_SKELETON"] = ctx.file.skeleton.path
            skeleton = [ctx.file.skeleton]
    elif ctx.file.skeleton:
        fail("go_module_proxy %s: skeleton is graph's, so it takes graph = True" % ctx.label)
    ctx.actions.run_shell(
        command = _SCRIPT,
        arguments = [args],
        inputs = depset(ctx.files.srcs + skeleton + [ctx.file._pinned, sdk.go, sdk.root_file], transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers]),
        outputs = [out],
        env = env,
        execution_requirements = {"requires-network": "1"},
        mnemonic = "GoModuleProxy",
        progress_message = "Downloading the Go modules %{label} names",
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles([out]))]

go_module_proxy = rule(
    implementation = _go_module_proxy_impl,
    attrs = {
        "srcs": attr.label_list(allow_files = True, mandatory = True, doc = "go.work, go.work.sum and each go.mod and go.sum whose modules the tree holds, at their workspace paths: //:go_work, and a test module's go.mod and go.sum beside it."),
        "graph": attr.bool(doc = "The tree of a check that reads every module of each build list: `go mod download all`, and what go downloads is kept whether or not the srcs' sums pin it (the module docstring)."),
        "skeleton": attr.label(allow_single_file = True, doc = "With graph, a go_import_skeleton of the modules' sources, where the action also runs go mod tidy -diff and go work sync (the module docstring)."),
        "_pinned": attr.label(default = Label("//bazel/tools:go-module-pinned.sh"), allow_single_file = True, doc = "The check that every kept zip has an h1: line in the srcs' sums."),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "The modules the srcs name, downloaded and verified against their go.sum entries, as a GOPROXY=file:// tree.",
)

def _go_import_skeleton_impl(ctx):
    out = ctx.actions.declare_directory(ctx.label.name)
    args = ctx.actions.args()
    args.add(out.path)
    files = ctx.actions.args()
    files.use_param_file("@%s", use_always = True)
    files.set_param_file_format("multiline")
    files.add_all(ctx.files.srcs, map_each = _skeleton_arg)
    ctx.actions.run(
        executable = ctx.executable._tool,
        arguments = [args, files],
        inputs = ctx.files.srcs,
        outputs = [out],
        mnemonic = "GoImportSkeleton",
        progress_message = "Cutting the Go files of %{label} after their imports",
    )
    return [DefaultInfo(files = depset([out]))]

def _skeleton_arg(src):
    return "%s=%s" % (src.path, src.short_path) if src.extension == "go" or src.basename == "go.mod" else None

go_import_skeleton = rule(
    implementation = _go_import_skeleton_impl,
    attrs = {
        "srcs": attr.label_list(allow_files = True, mandatory = True, doc = "The modules' trees: their .go files are cut and their go.mod files kept, at their paths, and other files left out."),
        "_tool": attr.label(default = Label("//tools/bazelci/cmd/go-import-skeleton"), executable = True, cfg = "exec"),
    },
    doc = "The srcs' Go files, each cut after its imports, as one directory.",
)

def _go_module_proxy_repository_impl(rctx):
    rctx.file("BUILD.bazel", """load("@@//bazel/go:module_proxy.bzl", "go_module_proxy")

go_module_proxy(
    name = "proxy",
    srcs = {srcs},
    graph = {graph},
    skeleton = {skeleton},
    visibility = ["//visibility:public"],
)
""".format(srcs = json.encode(rctx.attr.srcs), graph = rctx.attr.graph, skeleton = json.encode(rctx.attr.skeleton) if rctx.attr.skeleton else "None"))

go_module_proxy_repository = repository_rule(
    implementation = _go_module_proxy_repository_impl,
    attrs = {
        "srcs": attr.string_list(mandatory = True, doc = "The labels of the main repository whose modules the tree holds, written canonical: @@//:go_work."),
        "graph": attr.bool(doc = "go_module_proxy's graph."),
        "skeleton": attr.string(doc = "go_module_proxy's skeleton, written canonical: @@//bazel/go:workspace_import_skeleton."),
    },
    doc = "A repository whose target :proxy is the go_module_proxy of srcs.",
)
