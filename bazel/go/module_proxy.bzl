"""Expose local Go proxies fetched from declared module manifests.

The checksum check also needs the packages' import declarations: Go reads them
to resolve dependencies during tidy and workspace sync. Build the import
skeleton separately from the proxy so changes after the imports do not change
the network fetch's input. The checksum test builds its own declared skeleton
and runs the same Go commands offline.
"""

load("@go_host_compatible_sdk_label//:defs.bzl", "HOST_COMPATIBLE_SDK")
load(":workspace_packages_repository.bzl", "walk_workspace_directories")

_PACK_ZIP = """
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

def _host_go(rctx):
    go = rctx.path(HOST_COMPATIBLE_SDK.same_package_label("ROOT")).dirname.get_child("bin").get_child("go")
    rctx.watch(go)
    return go

def _zip_repository_directory(rctx, directory, output):
    python = rctx.which("python3")
    if python == None:
        fail("%s: packaging Go inputs requires python3" % rctx.name)
    result = rctx.execute([python, "-I", "-c", _PACK_ZIP, directory, output])
    if result.return_code:
        fail("%s: packaging %s exited %d\n%s\n%s" % (rctx.name, directory, result.return_code, result.stdout, result.stderr))

def _record_go_import_file(rctx, relative, _module, entries, _names, files):
    for entry in entries:
        name = entry.basename
        if (name.endswith(".go") or name == "go.mod") and not entry.is_dir:
            path = relative + "/" + name
            rctx.watch(entry)
            files.append(path + "=" + path)

def _go_workspace_skeleton_impl(rctx):
    files = []
    walk_workspace_directories(rctx, rctx.attr.roots, _record_go_import_file, files)
    if not files:
        fail("%s: no Go source files found in %s" % (rctx.name, rctx.attr.roots))
    rctx.file("inputs", "\n".join(sorted(files)) + "\n", executable = False)
    main = rctx.path(rctx.attr._skeleton_main)
    rctx.watch(main)
    go = _host_go(rctx)
    cache = rctx.path("compiler-cache")
    result = rctx.execute(
        [go, "run", main, rctx.path("skeleton"), "@" + str(rctx.path("inputs"))],
        working_directory = str(rctx.workspace_root),
        environment = {
            "CGO_ENABLED": "0",
            "GO111MODULE": "off",
            "GOARCH": "",
            "GOCACHE": str(cache),
            "GOENV": "off",
            "GOFLAGS": "",
            "GOMODCACHE": str(rctx.path("module-cache")),
            "GOOS": "",
            "GOPATH": str(rctx.path("gopath")),
            "GOPROXY": "off",
            "GOROOT": str(go.dirname.dirname),
            "GOSUMDB": "off",
            "GOTOOLCHAIN": "local",
            "GOWORK": "off",
        },
    )
    if result.return_code:
        fail("%s: import skeleton generation exited %d\n%s\n%s" % (rctx.name, result.return_code, result.stdout, result.stderr))
    _zip_repository_directory(rctx, "skeleton", "skeleton.zip")
    for path in ["inputs", "skeleton", cache]:
        rctx.delete(path)
    rctx.file("BUILD.bazel", "exports_files([\"skeleton.zip\"])\n")
    return rctx.repo_metadata(reproducible = True)

go_workspace_skeleton = repository_rule(
    implementation = _go_workspace_skeleton_impl,
    attrs = {
        "roots": attr.string_list(mandatory = True),
        "_skeleton_main": attr.label(default = Label("//tools/go-import-skeleton:main.go"), allow_single_file = True),
    },
)

def _fetch_go_module_proxy(rctx):
    base_files = None
    if rctx.attr.base_state:
        state = rctx.read(rctx.attr.base_state).strip()
        if state in ("none", "unset"):
            return _write_proxy_archive(rctx)
        if state != "base":
            fail("%s: unexpected manifest base state %r" % (rctx.name, state))
        base_files = rctx.path(rctx.attr.base_state).dirname.get_child("files")
    for name in rctx.attr.srcs:
        source = Label(name)
        if source.repo_name or source.name.split("/")[-1] not in ("go.work", "go.work.sum", "go.mod", "go.sum"):
            fail("%s: expected a workspace or module file of the main repository, got %s" % (rctx.name, name))
        relative = source.package + "/" + source.name if source.package else source.name
        manifest = rctx.path(str(base_files) + "/" + relative) if base_files else source
        rctx.file("src/" + relative, rctx.read(manifest), executable = False)
    go = _host_go(rctx)
    downloader = rctx.path(rctx.attr._downloader)
    pinned = rctx.path(rctx.attr._pinned)
    rctx.watch(downloader)
    rctx.watch(pinned)
    bash = rctx.which("bash")
    if bash == None:
        fail("%s: fetching Go modules requires bash" % rctx.name)
    command = [bash, downloader, go, pinned, rctx.path("src"), rctx.path("modules"), rctx.name]
    if rctx.attr.skeleton:
        if not rctx.attr.worker_dockerfile:
            fail("%s: the graph proxy needs its worker Dockerfile" % rctx.name)
        archive = rctx.path(rctx.attr.skeleton)
        rctx.watch(archive)
        rctx.extract(archive, "imports")
        dockerfile = rctx.path(rctx.attr.worker_dockerfile)
        drops_tool = rctx.path(rctx.attr._worker_drops)
        rctx.watch(dockerfile)
        rctx.watch(drops_tool)
        result = rctx.execute([bash, drops_tool, dockerfile])
        if result.return_code:
            fail("%s: reading the worker workspace exited %d\n%s" % (rctx.name, result.return_code, result.stderr))
        rctx.file("worker-drops.txt", result.stdout, executable = False)
        command.extend(["graph", rctx.path("imports"), rctx.path("worker-drops.txt")])
    rctx.report_progress("Fetching Go modules")
    result = rctx.execute(
        command,
        environment = {"PATH": "/usr/bin:/bin"},
    )
    if result.return_code:
        fail("%s: module download exited %d\n%s\n%s" % (rctx.name, result.return_code, result.stdout, result.stderr))
    return _write_proxy_archive(rctx)

def _write_proxy_archive(rctx):
    _zip_repository_directory(rctx, "modules", "modules.zip")
    for path in ["imports", "modules", "src", "worker-drops.txt"]:
        rctx.delete(path)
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
        "base_state": attr.label(allow_single_file = True, doc = "Optional change_base state file. Read srcs from its files/ tree for a real base."),
        "srcs": attr.string_list(mandatory = True, doc = "Canonical labels of workspace and module files."),
        "skeleton": attr.label(allow_single_file = [".zip"], doc = "The imports the workspace graph test reads."),
        "worker_dockerfile": attr.label(allow_single_file = True, doc = "The Dockerfile defining the worker build list."),
        "_downloader": attr.label(default = Label("//bazel/go:module-proxy.sh"), allow_single_file = True),
        "_pinned": attr.label(default = Label("//bazel/tools:go-module-pinned.sh"), allow_single_file = True),
        "_worker_drops": attr.label(default = Label("//bazel/go:worker-workspace-drops.sh"), allow_single_file = True),
    },
    doc = "Fetch module requirements in a repository and expose a local proxy.",
)
