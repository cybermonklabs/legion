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
their workspace paths and runs module-proxy.sh over it, this repository's one Go
module downloader, which dispatch_release_source (packages/envoy/scripts/defs.bzl) runs over a
release commit's tree as well. It runs, with the SDK rules_go selects for go.work, `go mod download`
in workspace mode at the root and, with GOWORK=off, in each directory holding a go.mod (in a release
commit's tree, each module go.work uses): the modules a build of the workspace reads, and those a
build of one module alone reads. go verifies every module zip and go.mod it downloads against the
go.sum entries of those files, or against sum.golang.org where they hold none. The downloader
takes the sums as the tree held them before the download,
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

graph: the tree of //bazel/go:check_go_work_sum, which reads every module of the root
workspace's build list, the worker image's (worker_drops), and each module's own.
The action runs `go mod download all` in each, so the tree also holds modules that
provide no package. Sync and tidy also read go.mod files selected by package imports. The
action takes skeleton, the workspace's Go files cut after their imports (go_import_skeleton),
and runs those two commands there as the check runs them on the sources, keeping what they fetch.
The skeleton, not the sources, is its input, so an edit below a file's imports leaves its key, and
the tree, as they were. That check's verdict is whether a download adds a sum or a command changes
a go.mod, so the action keeps what go downloads whether or not the checked-in sums pin it, and
fails only where a command fails: go still verifies each zip and .mod against those sums, or
against sum.golang.org where they hold none.

go_import_skeleton: that skeleton, written by tools/go-import-skeleton from srcs' .go
files, at their paths, with each go.mod whole (a nested module's go.mod marks where its parent's
packages end). //bazel/go:check_go_work_sum reads it in place of the sources too.
Source/destination mappings are JSON string pairs, so filename whitespace and equals signs remain
part of their paths through the action's parameter file.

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
if [ -n "${GO_MODULE_PROXY_GRAPH:-}" ]; then
  skeleton=${GO_MODULE_PROXY_SKELETON:+$PWD/$GO_MODULE_PROXY_SKELETON}
  worker_drops=${GO_MODULE_PROXY_WORKER_DROPS:+$PWD/$GO_MODULE_PROXY_WORKER_DROPS}
  bash "$downloader" "$go" "$pinned" "$work/src" "$out" go_module_proxy graph "$skeleton" "$worker_drops"
else
  bash "$downloader" "$go" "$pinned" "$work/src" "$out" go_module_proxy "$mode"
fi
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

        root = src.owner.workspace_root
        if root and ctx.attr.mode != "sums":
            fail("go_module_proxy %s: %s is not a file in the main repository" % (ctx.label, src.owner))
        args.add("%s=%s" % (src.path, src.path[len(root) + 1:] if root else src.short_path))
    env = {"PATH": "/usr/bin:/bin"}
    graph_inputs = []
    if ctx.attr.graph:
        if ctx.attr.mode != "workspace":
            fail("go_module_proxy %s: graph takes mode workspace" % ctx.label)
        env["GO_MODULE_PROXY_GRAPH"] = "1"
        for src, key in [
            (ctx.file.skeleton, "GO_MODULE_PROXY_SKELETON"),
            (ctx.file.worker_drops, "GO_MODULE_PROXY_WORKER_DROPS"),
        ]:
            if src:
                env[key] = src.path
                graph_inputs.append(src)
    elif ctx.file.skeleton or ctx.file.worker_drops:
        fail("go_module_proxy %s: skeleton and worker_drops take graph = True" % ctx.label)
    ctx.actions.run_shell(
        command = _SCRIPT,
        arguments = [args],
        inputs = depset(ctx.files.srcs + graph_inputs + [ctx.file._pinned, ctx.file._downloader, sdk.go, sdk.root_file], transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers]),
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
        "mode": attr.string(default = "workspace", values = ["workspace", "sums"], doc = "module-proxy.sh's mode: workspace for this repository's own module files, sums for go.sum and go.work.sum files that name more than any go.mod among the srcs requires."),
        "srcs": attr.label_list(allow_files = True, mandatory = True, doc = "go.work, go.work.sum and each go.mod and go.sum whose modules the tree holds, at their workspace paths: //:go_work, and a test module's go.mod and go.sum beside it. In sums mode, go.sum and go.work.sum files alone, at any path."),
        "graph": attr.bool(doc = "The tree of a check that reads every module of each build list: `go mod download all`, and what go downloads is kept whether or not the srcs' sums pin it (the module docstring)."),
        "skeleton": attr.label(allow_single_file = True, doc = "With graph, a go_import_skeleton of the modules' sources, where the action also runs go mod tidy -diff and go work sync (the module docstring)."),
        "worker_drops": attr.label(allow_single_file = True, doc = "With graph, the worker image's workspace -dropuse flags, one per line."),
        "_downloader": attr.label(default = Label("//bazel/go:module-proxy.sh"), allow_single_file = True, doc = "This repository's Go module downloader, shared with dispatch_release_source."),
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
    destinations = {}
    directories = {}
    external = {}
    for src in ctx.files.srcs:
        dest = _skeleton_path(src)
        if dest == None:
            continue
        if dest in destinations:
            fail("duplicate skeleton destination %s: %s and %s" % (dest, destinations[dest], src.path))
        if dest in directories:
            fail("skeleton destination collides with an output directory: %s" % dest)
        parts = dest.split("/")
        for depth in range(1, len(parts)):
            parent = "/".join(parts[:depth])
            if parent in destinations:
                fail("skeleton destination %s is below output file %s" % (dest, parent))
            directories[parent] = True
        destinations[dest] = src.path
        if src.owner.workspace_root:
            external[dest] = True
    originals = {}
    for src in ctx.files.original_srcs:
        if not src.is_source or src.owner.workspace_root or _skeleton_path(src) != src.path or not src.path.startswith("packages/envoy/"):
            fail("skeleton original is not an Envoy source in the main repository: %s" % src.path)
        if src.path in originals:
            fail("duplicate skeleton original: %s" % src.path)
        originals[src.path] = True
    missing = sorted([dest for dest in external if dest not in originals])
    extra = sorted([path for path in originals if path not in external])
    if missing or extra:
        fail("skeleton external copies and originals differ: missing originals %s; extra originals %s" % (missing, extra))
    ctx.actions.run(
        executable = ctx.executable._tool,
        arguments = [args, files],
        inputs = ctx.files.srcs,
        outputs = [out],
        mnemonic = "GoImportSkeleton",
        progress_message = "Cutting the Go files of %{label} after their imports",
    )
    return [DefaultInfo(files = depset([out]))]

def _skeleton_path(src):
    if not src.basename.endswith(".go") and src.basename != "go.mod":
        return None
    root = src.owner.workspace_root
    if root:
        if not src.path.startswith(root + "/") or any([part in ["", ".", ".."] for part in root.split("/")]) or "\\" in root:
            fail("skeleton source path %s is not under its external workspace root %s" % (src.path, root))
        path = src.path[len(root) + 1:]
        if not path.startswith("packages/envoy/"):
            fail("external skeleton source is not under packages/envoy: %s" % src.path)
    else:
        path = src.short_path
    if "\\" in path or any([part in ["", ".", ".."] for part in path.split("/")]):
        fail("unsafe skeleton destination: %s" % path)
    return path

def _skeleton_arg(src):
    path = _skeleton_path(src)
    return json.encode([src.path, path]) if path != None else None

go_import_skeleton = rule(
    implementation = _go_import_skeleton_impl,
    attrs = {
        "srcs": attr.label_list(allow_files = True, mandatory = True, doc = "The modules' trees: their .go files are cut and their go.mod files kept, at their paths, and other files left out."),
        "original_srcs": attr.label_list(allow_files = True, doc = "Main-repository source labels matching the external Envoy copies, used only for graph provenance and never as action inputs."),
        "_tool": attr.label(default = Label("//tools/go-import-skeleton"), executable = True, cfg = "exec"),
    },
    doc = "The srcs' Go files cut after their imports and go.mod files kept whole, using JSON source/destination pairs to preserve filenames and restore external Envoy copies to their original repository-relative paths.",
)

def _go_module_proxy_repository_impl(rctx):
    # These inputs belong to the generated action, not repository setup. Bazel Diff treats a
    # repository attribute naming a main-workspace target as an input of repositories that can
    # resolve it, even when their actions never use that target.
    rctx.file("BUILD.bazel", """load("@@//bazel/go:module_proxy.bzl", "go_module_proxy")

go_module_proxy(
    name = "proxy",
    srcs = {srcs},
    graph = {graph},
    skeleton = "@@//bazel/go:workspace_import_skeleton" if {graph} else None,
    worker_drops = "@@//bazel/go:worker_workspace_drops" if {graph} else None,
    visibility = ["//visibility:public"],
)
""".format(
        srcs = json.encode(rctx.attr.srcs),
        graph = rctx.attr.graph,
    ))

go_module_proxy_repository = repository_rule(
    implementation = _go_module_proxy_repository_impl,
    attrs = {
        "srcs": attr.string_list(mandatory = True, doc = "The labels of the main repository whose modules the tree holds, written canonical: @@//:go_work."),
        "graph": attr.bool(doc = "go_module_proxy's graph."),
    },
    doc = "A repository whose target :proxy is the go_module_proxy of srcs.",
)
