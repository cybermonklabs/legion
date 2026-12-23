"""Fetch Go modules into local proxies without network access in build actions.

The repository rule uses the declared Go SDK and module manifests. Normal builds
consume checksum-pinned modules. The workspace check consumes the root,
worker-image and standalone build lists and runs tidy and sync offline over the
generated import skeleton. A missing download or an uncommitted checksum fails
that check. The same downloader also serves release builds.

Bazel extracts each proxy with its declared zipper. The proxy lives outside the
main repository so the shell harness does not copy it with its own runfiles.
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

def _fetch_go_module_proxy(rctx):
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
    command = [bash, downloader, go, pinned, rctx.path("src"), rctx.path("modules"), rctx.name]
    if rctx.attr.worker_dockerfile:
        dockerfile = rctx.path(rctx.attr.worker_dockerfile)
        drops_tool = rctx.path(rctx.attr._worker_drops)
        rctx.watch(dockerfile)
        rctx.watch(drops_tool)
        result = rctx.execute([bash, drops_tool, dockerfile])
        if result.return_code:
            fail("%s: reading the worker workspace exited %d\n%s" % (rctx.name, result.return_code, result.stderr))
        rctx.file("worker-drops.txt", result.stdout, executable = False)
        command.extend(["graph", rctx.path("worker-drops.txt")])
    rctx.report_progress("Fetching Go modules")
    result = rctx.execute(command, environment = {"PATH": "/usr/bin:/bin"})
    if result.return_code:
        fail("%s: module download exited %d\n%s\n%s" % (rctx.name, result.return_code, result.stdout, result.stderr))
    result = rctx.execute([python, "-I", "-c", _PACK_PROXY, "modules", "modules.zip"])
    if result.return_code:
        fail("%s: packaging modules exited %d\n%s" % (rctx.name, result.return_code, result.stderr))
    rctx.delete("modules")
    rctx.delete("src")
    rctx.delete("worker-drops.txt")
    rctx.file("BUILD.bazel", """load("@@//bazel/go:module_proxy.bzl", "unpack_go_module_proxy")

unpack_go_module_proxy(
    name = "proxy",
    archive = "modules.zip",
    visibility = ["//visibility:public"],
)
""")
    return rctx.repo_metadata(reproducible = True)

go_module_proxy_repository = repository_rule(
    implementation = _fetch_go_module_proxy,
    attrs = {
        "srcs": attr.string_list(mandatory = True, doc = "The canonical labels of the workspace and module files."),
        "worker_dockerfile": attr.label(allow_single_file = True, doc = "For the workspace graph check, the Dockerfile that defines the worker's build list."),
        "_downloader": attr.label(default = Label("//bazel/go:module-proxy.sh"), allow_single_file = True),
        "_pinned": attr.label(default = Label("//bazel/tools:go-module-pinned.sh"), allow_single_file = True),
        "_worker_drops": attr.label(default = Label("//bazel/go:worker-workspace-drops.sh"), allow_single_file = True),
    },
    doc = "Fetch the named Go module inputs and expose the resulting local proxy.",
)
