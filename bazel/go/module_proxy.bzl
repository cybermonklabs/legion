"""go_module_proxy: the Go modules of this repository's workspace, as a GOPROXY=file:// tree.

The one Go module mechanism of the tests that run a go command (bazel/tools/defs.bzl's go tool):
every module a go command of such a test downloads comes from this tree, which Bazel keys on the
workspace and module files that name the modules and on the SDK (the host programs it also runs
are named below).

Pinned proxies fetch modules in a repository rule. A build action then unpacks
the fetched archive with Bazel's declared zipper tool. The workspace graph check
has a separate build input because its import skeleton is a generated target.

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

The proxy lives in an external repository so a shell harness does not copy it
with the main repository's runfiles.
"""

load("@go_host_compatible_sdk_label//:defs.bzl", "HOST_COMPATIBLE_SDK")

_PACK_PROXY = """
import pathlib
import shutil
import sys
import zipfile

root = pathlib.Path(sys.argv[1])
with zipfile.ZipFile(sys.argv[2], "w") as archive:
    for path in sorted(root.rglob("*")):
        if path.is_file():
            entry = zipfile.ZipInfo(path.relative_to(root).as_posix())
            entry.external_attr = 0o100644 << 16
            entry.file_size = path.stat().st_size
            with path.open("rb") as source, archive.open(entry, "w") as dest:
                shutil.copyfileobj(source, dest)
"""

def _unpack_go_module_proxy_impl(ctx):
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run(
        executable = ctx.executable._zipper,
        arguments = ["x", ctx.file.archive.path, "-d", output.path],
        inputs = [ctx.file.archive],
        outputs = [output],
        mnemonic = "UnpackGoModuleProxy",
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles([output]))]

unpack_go_module_proxy = rule(
    implementation = _unpack_go_module_proxy_impl,
    attrs = {
        "archive": attr.label(allow_single_file = [".zip"], mandatory = True),
        "_zipper": attr.label(
            default = Label("@bazel_tools//tools/zip:zipper"),
            executable = True,
            cfg = "exec",
        ),
    },
)

_SCRIPT = """\
set -euo pipefail
go=$PWD/$1
out=$PWD/$2
pinned=$PWD/$3
downloader=$PWD/$4
shift 4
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
  bash "$downloader" "$go" "$pinned" "$work/src" "$out" go_module_proxy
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
    for src in ctx.files.srcs:
        if src.basename not in ("go.work", "go.work.sum", "go.mod", "go.sum"):
            fail("go_module_proxy %s: %s is no go.work, go.work.sum, go.mod or go.sum" % (ctx.label, src.short_path))

        if src.owner.workspace_name:
            fail("go_module_proxy %s: %s is not a file in the main repository" % (ctx.label, src.owner))
        args.add("%s=%s" % (src.path, src.short_path))
    env = {"PATH": "/usr/bin:/bin"}
    graph_inputs = []
    if ctx.attr.graph:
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
        "srcs": attr.label_list(allow_files = True, mandatory = True, doc = "go.work, go.work.sum and each go.mod and go.sum whose modules the tree holds, at their workspace paths: //:go_work, and a test module's go.mod and go.sum beside it."),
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
        "_tool": attr.label(default = Label("//tools/go-import-skeleton"), executable = True, cfg = "exec"),
    },
    doc = "The srcs' Go files, each cut after its imports, as one directory.",
)

def _go_module_proxy_repository_impl(rctx):
    if not rctx.attr.graph:
        return _fetch_go_module_proxy(rctx)
    rctx.file("BUILD.bazel", """load("@@//bazel/go:module_proxy.bzl", "go_module_proxy")

go_module_proxy(
    name = "proxy",
    srcs = {srcs},
    graph = {graph},
    skeleton = {skeleton},
    worker_drops = {worker_drops},
    visibility = ["//visibility:public"],
)
""".format(
        srcs = json.encode(rctx.attr.srcs),
        graph = rctx.attr.graph,
        skeleton = json.encode(rctx.attr.skeleton) if rctx.attr.skeleton else "None",
        worker_drops = json.encode(rctx.attr.worker_drops) if rctx.attr.worker_drops else "None",
    ))

def _fetch_go_module_proxy(rctx):
    if rctx.attr.skeleton or rctx.attr.worker_drops:
        fail("skeleton and worker_drops take graph = True")
    for name in rctx.attr.srcs:
        source = Label(name)
        if source.repo_name or source.name.split("/")[-1] not in ("go.work", "go.work.sum", "go.mod", "go.sum"):
            fail("%s: expected a workspace or module file of the main repository, got %s" % (rctx.name, name))
        relative = source.package + "/" + source.name if source.package else source.name
        rctx.file("src/" + relative, rctx.read(source), executable = False)
    go = rctx.path(HOST_COMPATIBLE_SDK.same_package_label("ROOT")).dirname.get_child("bin").get_child("go")
    downloader = rctx.path(rctx.attr._downloader)
    pinned = rctx.path(rctx.attr._pinned)
    for tool in [go, downloader, pinned]:
        rctx.watch(tool)
    bash = rctx.which("bash")
    python = rctx.which("python3")
    if bash == None or python == None:
        fail("%s: fetching Go modules requires bash and python3" % rctx.name)
    rctx.report_progress("Fetching pinned Go modules")
    result = rctx.execute(
        [bash, downloader, go, pinned, rctx.path("src"), rctx.path("modules"), rctx.name],
        environment = {"PATH": "/usr/bin:/bin"},
    )
    if result.return_code:
        fail("%s: module download exited %d\n%s\n%s" % (rctx.name, result.return_code, result.stdout, result.stderr))
    result = rctx.execute([python, "-I", "-c", _PACK_PROXY, "modules", "modules.zip"])
    if result.return_code:
        fail("%s: packaging modules exited %d\n%s" % (rctx.name, result.return_code, result.stderr))
    rctx.delete("modules")
    rctx.delete("src")
    rctx.file("BUILD.bazel", """load("@@//bazel/go:module_proxy.bzl", "unpack_go_module_proxy")

unpack_go_module_proxy(
    name = "proxy",
    archive = "modules.zip",
    visibility = ["//visibility:public"],
)
""")
    return rctx.repo_metadata(reproducible = True)

go_module_proxy_repository = repository_rule(
    implementation = _go_module_proxy_repository_impl,
    attrs = {
        "srcs": attr.string_list(mandatory = True, doc = "The labels of the main repository whose modules the tree holds, written canonical: @@//:go_work."),
        "graph": attr.bool(doc = "go_module_proxy's graph."),
        "skeleton": attr.string(doc = "go_module_proxy's skeleton, written canonical: @@//bazel/go:workspace_import_skeleton."),
        "worker_drops": attr.string(doc = "go_module_proxy's worker_drops, written canonical: @@//bazel/go:worker_workspace_drops."),
        "_downloader": attr.label(default = Label("//bazel/go:module-proxy.sh"), allow_single_file = True),
        "_pinned": attr.label(default = Label("//bazel/tools:go-module-pinned.sh"), allow_single_file = True),
    },
    doc = "A repository whose target :proxy is the go_module_proxy of srcs.",
)
