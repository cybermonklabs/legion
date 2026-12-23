"""go_module_proxy: the Go modules a workspace's module files or go.sum files name, as a GOPROXY=file:// tree.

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
their workspace paths and runs module-proxy.sh over it, this repository's one Go
module downloader, which dispatch_release_source (packages/envoy/scripts/defs.bzl) runs over a
release commit's tree as well. It runs, with the SDK rules_go selects for go.work, `go mod download`
in workspace mode at the root and, with GOWORK=off, in each directory holding a go.mod (in a release
commit's tree, each module go.work uses): the modules a build of the workspace reads, and those a
build of one module alone reads. go verifies every module zip and go.mod it downloads against the
go.sum entries of those files, or against sum.golang.org
where they hold none; the downloader takes the sums as the tree held them before the download,
fails where the download changed a go.mod, go.work or sums file, and fails where a module zip it
kept has no `h1:` line of its module and version in them (go in module mode verifies such a zip
against sum.golang.org and writes no sum), so the tree holds no module source the checked-in sums
do not pin. A .mod file is held to its sum line, or to sum.golang.org where the sums hold none, by
go alone. It keeps the .mod and .zip files of the download cache, the form a GOPROXY serves, and
writes each .info as {"Version":"<version>"} alone: the proxy's .info also carries a time and the
module's VCS origin, which no checksum covers and no build reads.
The action reads proxy.golang.org (requires-network), with the host's shell, coreutils and
certificate roots, which its key does not hold; the bytes it keeps are those the sums pin, so its
key is a sound key for them.
With mode = "sums", the downloader fetches each module version the srcs' go.sum and go.work.sum
files name, rather than what `go mod download` of their go.mod files fetches: the zip and go.mod of
each version a line pins with h1:, and the go.mod alone of each other. Its srcs are the files that
name the versions a move map's module_merge can read in its go mod tidy
(tools/moves/registry/inputs.bzl), and may be files of another repository, which go at their paths
in that repository.

go_module_proxy_repository: a repository whose one target, :proxy, is that tree. The target is a
build action's all the same; it sits in a repository of its own so that its runfiles are outside
the main repository's, which bazel/sh/harness.sh copies whole into each harness's own tree.
"""

_SCRIPT = """\
set -euo pipefail
go=$PWD/$1
out=$PWD/$2
pinned=$PWD/$3
downloader=$PWD/$4
mode=$5
shift 5
work=$(mktemp -d "${TMPDIR:-/tmp}/go-module-proxy-srcs.XXXXXX")
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT
for pair in "$@"; do
  src=${pair%%=*}
  dest=$work/src/${pair#*=}
  mkdir -p "${dest%/*}"
  cp "$src" "$dest"
done
bash "$downloader" "$go" "$pinned" "$work/src" "$out" go_module_proxy "$mode"
"""

def _go_module_proxy_impl(ctx):
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    out = ctx.actions.declare_directory(ctx.label.name)
    args = ctx.actions.args()
    args.add(sdk.go)
    args.add(out.path)
    args.add(ctx.file._pinned)
    args.add(ctx.file._downloader)
    args.add(ctx.attr.mode)
    for src in ctx.files.srcs:
        if src.basename not in ("go.work", "go.work.sum", "go.mod", "go.sum"):
            fail("go_module_proxy %s: %s is no go.work, go.work.sum, go.mod or go.sum" % (ctx.label, src.short_path))

        # Sums mode reads only the sums, so a src's path does not matter: @registry_inputs writes
        # the go.sum files a move map's fold can read in its own repository.
        root = src.owner.workspace_root
        if root and ctx.attr.mode != "sums":
            fail("go_module_proxy %s: %s is not a file in the main repository" % (ctx.label, src.owner))
        args.add("%s=%s" % (src.path, src.path[len(root) + 1:] if root else src.short_path))
    ctx.actions.run_shell(
        command = _SCRIPT,
        arguments = [args],
        inputs = depset(ctx.files.srcs + [ctx.file._pinned, ctx.file._downloader, sdk.go, sdk.root_file], transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers]),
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
        "mode": attr.string(default = "workspace", values = ["workspace", "sums"], doc = "module-proxy.sh's mode: workspace for this repository's own module files, sums for go.sum and go.work.sum files that name more than any go.mod among the srcs requires."),
        "srcs": attr.label_list(allow_files = True, mandatory = True, doc = "go.work, go.work.sum and each go.mod and go.sum whose modules the tree holds, at their workspace paths: //:go_work, and a test module's go.mod and go.sum beside it. In sums mode, go.sum and go.work.sum files alone, at any path."),
        "_downloader": attr.label(default = Label("//bazel/go:module-proxy.sh"), allow_single_file = True, doc = "This repository's Go module downloader, shared with dispatch_release_source."),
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
