"""go_module_proxy: the Go modules a workspace's module files or go.sum files name, as a GOPROXY=file:// tree.

The workspace Go tool (bazel/tools/defs.bzl) reads this tree. Bazel keys it on the
workspace and module files that name the modules, and on the Go SDK.

The workspace and graph proxies are build actions. A worker can reuse their output from
the remote action cache instead of downloading the workspace during target analysis.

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
The action reads proxy.golang.org (requires-network), so a remote run keeps it on the machine that
runs Bazel (no-remote-exec). It uses that machine's shell, coreutils and certificate roots, which its
key does not hold; the bytes it keeps are those the sums pin, so its key is a sound key for them.
With mode = "sums", the downloader fetches each module version the srcs' go.sum and go.work.sum
files name, rather than what `go mod download` of their go.mod files fetches: the zip and go.mod of
each version a line pins with h1:, and the go.mod alone of each other. Its srcs are the files that
name the versions a move map's module_merge can read in its go mod tidy
(tools/moves/registry/inputs.bzl), and may be files of another repository, which go at their paths
in that repository.
When these sums name no version, the output is an empty proxy tree and no module is downloaded.

The action keeps its scratch in a directory it makes below its own working directory (a sandbox's
execution root, or the execution root itself when the action runs unsandboxed) and points TMPDIR
there, so the copy of the srcs and what module-proxy.sh and go write are not in the TMPDIR Bazel
passes on from the client, or /tmp where the client sets none. Every mode keeps its Go module cache
there, and graph mode also its GOCACHE and the pristine and worker trees. When Bazel cancels a build,
on SIGINT or SIGTERM to the client or on another action's failure without --keep_going, it ends
the running action with SIGKILL, which no trap catches; processwrapper-sandbox gives an action the
host's TMPDIR, so a scratch tree there would stay after each cancelled build. Bazel removes
what stays below the working directory itself: in a sandbox, when an action of the same mnemonic
reuses the stashed sandbox, or in the first build that sets up sandboxing after its server starts
again, which can delete it in the background; unsandboxed, when the next build plants the execution
root's symlink forest again. --sandbox_debug keeps it, as it keeps each sandbox. The EXIT trap
removes the tree when the action ends of itself.
module-proxy.sh leaves GOPATH empty, so go takes $HOME/go, in the scratch, as GOPATH and keeps its
checksum-database state below it (pkg/sumdb); GOMODCACHE is set to the scratch as well. Where the
user's output base holds a colon, GOPATH's list separator, so does the scratch path: go then drops
the GOPATH it took from HOME, but keeps that state below the part of the path before the colon,
outside the scratch. module_cache.bzl sets GOPATH below its own scratch, and go fails at once on
a set GOPATH that a colon splits, so that action fails with such an output base.

The go commands read proxy.golang.org and sum.golang.org, and go does not try a read again when the
network breaks it off. module-proxy.sh runs each such command through fetch, which runs it again
when its error output shows a network break and no failed verification: at most three tries in
all, GO_MODULE_PROXY_RETRY_WAIT seconds apart (5 by default). Each try is a new go process over the
same GOMODCACHE, so it reads what the try before did not finish, and go verifies each zip and go.mod
against the same sums. Each try's error output is passed on, and only the last try's standard
output. A break is matched at the end of go's line where its words also end a parse error:
"unexpected EOF" ends a broken read, but a go.mod with an open quote reads "unexpected EOF in
string". fetch never tries a checksum mismatch again. For each module version go refused with one,
fetch names the sums line, as <file>:<line> below the tree, that pins it with the hash go refused:
go prints that hash on the line after "verifying <module>@<version>: checksum mismatch" and
"downloaded:", as "<sums file>: h1:...". Another sums line may pin the same version with the hash
go downloaded, and is not named.

graph: no proxy, but what Go's module commands make of the workspace files, for
//bazel/go:check_go_work_sum to compare with the committed ones. The action runs `go mod download
all` in the root workspace, in the worker image's (worker_drops), which holds the files of the
modules that stay and no others, and with GOWORK=off in each module. The modules are the go.mod
files among the srcs, which hold those of TIDY_MODULES_OUTSIDE_WORK (tidy_modules.bzl): modules
outside go.work that the check also holds to tidy. Then it runs `GOWORK=off go mod
tidy -diff` in each module that has a go.sum, and `go work sync`. It keeps the go.work.sum of each
workspace, the modules each uses, and each module's tidy diff and go.mod after the sync.
Sync and tidy read go.mod files selected by package imports, so the action takes skeleton, the
workspace's Go files cut after their imports (go_import_skeleton). The skeleton, not the sources,
is its input, so an edit below a file's imports leaves its key as it was.
The commands run here and not in the test because they need the modules: a test that ran them
would take every module as an input. The action fails where a command cannot finish, since a cached
result must never hold a failure of the network, and where a use path of go.work leaves the
workspace.

go_import_skeleton: that skeleton, written by tools/go-import-skeleton from srcs' .go
files, at their paths, with each go.mod whole (a nested module's go.mod marks where its parent's
packages end).

go_module_proxy_repository: a repository whose one target, :proxy, is that tree. The target is a
build action's all the same; it sits in a repository of its own so that its runfiles are outside
the main repository's, which bazel/sh/harness.sh copies whole into each harness's own tree.

pinned_go_module_proxy is for a single module. Its repository rule acquires and verifies
the module files; a sandboxed build action unpacks the archive. Bazel's repository
contents cache lets a new worker restore that archive without contacting the Go origin.
The downloader's TMPDIR there is the repository's own directory, and the downloader removes its
scratch below it when it ends. Bazel deletes the directory, with the rest of the repository's,
before it fetches the repository again, so scratch that a cancelled fetch leaves there goes then.
fetch_go_module_proxy is that acquisition as a function, for a repository rule that takes
GO_MODULE_PROXY_FETCH_ATTRS: pinned_go_module_proxy calls it.
"""

load("@go_host_compatible_sdk_label//:defs.bzl", "HOST_COMPATIBLE_SDK")
load(":tidy_modules.bzl", "TIDY_MODULES_OUTSIDE_WORK")

_SCRIPT = """\
set -euo pipefail
go=$PWD/$1
out=$PWD/$2
pinned=$PWD/$3
downloader=$PWD/$4
mode=$5
shift 5
work=$(mktemp -d "$PWD/go-module-proxy.XXXXXX")
trap 'chmod -R u+w "$work" 2>/dev/null || true; rm -rf "$work"' EXIT
mkdir "$work/tmp"
export TMPDIR=$work/tmp
for pair in "$@"; do
  src=${pair%%=*}
  dest=$work/src/${pair#*=}
  mkdir -p "${dest%/*}"
  cp "$src" "$dest"
done
if [ -n "${GO_MODULE_PROXY_GRAPH:-}" ]; then
  bash "$downloader" "$go" "$pinned" "$work/src" "$out" go_module_proxy graph \
    "$PWD/$GO_MODULE_PROXY_SKELETON" "$PWD/$GO_MODULE_PROXY_WORKER_DROPS"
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
        if not ctx.file.skeleton or not ctx.file.worker_drops:
            fail("go_module_proxy %s: graph takes skeleton and worker_drops" % ctx.label)
        env["GO_MODULE_PROXY_GRAPH"] = "1"
        env["GO_MODULE_PROXY_SKELETON"] = ctx.file.skeleton.path
        env["GO_MODULE_PROXY_WORKER_DROPS"] = ctx.file.worker_drops.path
        graph_inputs = [ctx.file.skeleton, ctx.file.worker_drops]
    elif ctx.file.skeleton or ctx.file.worker_drops:
        fail("go_module_proxy %s: skeleton and worker_drops take graph = True" % ctx.label)
    ctx.actions.run_shell(
        command = _SCRIPT,
        arguments = [args],
        inputs = depset(ctx.files.srcs + graph_inputs + [ctx.file._pinned, ctx.file._downloader, sdk.go, sdk.root_file], transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers]),
        outputs = [out],
        env = env,
        execution_requirements = {"no-remote-exec": "1", "requires-network": "1"},
        mnemonic = "GoModuleProxy",
        progress_message = "Downloading the Go modules %{label} names",
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles([out]))]

go_module_proxy = rule(
    implementation = _go_module_proxy_impl,
    attrs = {
        "mode": attr.string(default = "workspace", values = ["workspace", "sums"], doc = "module-proxy.sh's mode: workspace for this repository's own module files, sums for go.sum and go.work.sum files that name more than any go.mod among the srcs requires."),
        "srcs": attr.label_list(allow_files = True, mandatory = True, doc = "go.work, go.work.sum and each go.mod and go.sum whose modules the tree holds, at their workspace paths: //:go_work, and a test module's go.mod and go.sum beside it. In sums mode, go.sum and go.work.sum files alone, at any path."),
        "graph": attr.bool(doc = "Output what Go's module commands make of the srcs instead of a file proxy (the module docstring)."),
        "skeleton": attr.label(allow_single_file = True, doc = "With graph, a go_import_skeleton of the modules' sources, where the action runs go mod tidy -diff and go work sync."),
        "worker_drops": attr.label(allow_single_file = True, doc = "With graph, the worker image's workspace -dropuse flags, one per line."),
        "_downloader": attr.label(default = Label("//bazel/go:module-proxy.sh"), allow_single_file = True, doc = "This repository's Go module downloader, shared with dispatch_release_source."),
        "_pinned": attr.label(default = Label("//bazel/tools:go-module-pinned.sh"), allow_single_file = True, doc = "The check that every kept zip has an h1: line in the srcs' sums."),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "The modules the srcs name, downloaded and verified by Go, as a file proxy; with graph, what Go's module commands make of the srcs.",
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

_PROXY_SRCS = {
    "workspace": [
        "@@//:go_work",
        "@@//bazel/tools:nats-server-modules/v2.10.29/go.mod",
        "@@//bazel/tools:nats-server-modules/v2.10.29/go.sum",
        "@@//bazel/tools:nats-server-modules/v2.15.4/go.mod",
        "@@//bazel/tools:nats-server-modules/v2.15.4/go.sum",
    ],
    "served": [
        "@@//bazel/tools:served-modules/36267ca7f326fe9dc622d65c27a76e24c028df27/go.mod",
        "@@//bazel/tools:served-modules/36267ca7f326fe9dc622d65c27a76e24c028df27/go.sum",
    ],
    "go_licenses": [
        "@@//tools:pinned_go_licenses",
    ],
    "graph": ["@@//:go_work"] + ["@@//%s:module_files" % module for module in TIDY_MODULES_OUTSIDE_WORK],
}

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
        srcs = json.encode(_PROXY_SRCS[rctx.attr.kind]),
        graph = rctx.attr.kind == "graph",
    ))

go_module_proxy_repository = repository_rule(
    implementation = _go_module_proxy_repository_impl,
    attrs = {
        "kind": attr.string(mandatory = True, values = _PROXY_SRCS.keys(), doc = "Which source set the generated :proxy action reads; graph also gives it go_module_proxy's graph, skeleton and worker_drops."),
    },
    doc = "A repository whose target :proxy is the go_module_proxy of the named source set.",
)

def _extract_go_module_proxy_impl(ctx):
    out = ctx.actions.declare_directory(ctx.label.name)
    tar_root = ctx.attr._tar_files.label.workspace_root
    tar_files = {f.path: f for f in ctx.files._tar_files}
    ctx.actions.run(
        arguments = ["-xf", ctx.file.archive.path, "-C", out.dirname, "--one-top-level=" + out.basename],
        executable = tar_files[tar_root + "/root/usr/bin/tar"],
        execution_requirements = {"block-network": "1"},
        inputs = [ctx.file.archive, tar_files[tar_root + "/host-runtime.json"]],
        mnemonic = "ExtractGoModuleProxy",
        outputs = [out],
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles([out]))]

extract_go_module_proxy = rule(
    implementation = _extract_go_module_proxy_impl,
    attrs = {
        "archive": attr.label(mandatory = True, allow_single_file = [".tar"]),
        "_tar_files": attr.label(default = Label("@tar//:files"), cfg = "exec"),
    },
)

GO_MODULE_PROXY_FETCH_ATTRS = {
    "_archiver": attr.label(default = "//bazel:change-base-archive.sh", allow_single_file = True),
    "_downloader": attr.label(default = "//bazel/go:module-proxy.sh", allow_single_file = True),
    "_pinned": attr.label(default = "//bazel/tools:go-module-pinned.sh", allow_single_file = True),
    "_sdk_root": attr.label(default = HOST_COMPATIBLE_SDK.same_package_label("ROOT"), allow_single_file = True),
}

def go_module_proxy_go(rctx):
    """The go command of the host-compatible SDK.

    Args:
      rctx: the context of a repository rule with GO_MODULE_PROXY_FETCH_ATTRS.

    Returns:
      The path of the SDK's bin/go.
    """
    return rctx.path(rctx.attr._sdk_root).dirname.get_child("bin", "go")

def fetch_go_module_proxy(rctx, directory, who):
    """Acquires and verifies the modules that the module files in <directory>/input name.

    module-proxy.sh downloads in its workspace mode: the tree holds only modules that the input's
    go.work, go.work.sum, go.mod and go.sum files name and pin, and the fetch fails, naming the pin,
    where a download does not match its sum. The result is <directory>/files.tar, which
    extract_go_module_proxy unpacks into a GOPROXY=file:// tree. With no <directory>/input, the
    archive holds an empty tree.

    Args:
      rctx: the context of a repository rule with GO_MODULE_PROXY_FETCH_ATTRS.
      directory: the directory, relative to the repository, that holds input/ and gets files.tar.
      who: names the caller in the downloader's messages and in the failure.
    """
    root = rctx.path(directory)
    environment = {"BASH_ENV": None, "LC_ALL": "C", "PATH": "/usr/bin:/bin"}
    input = root.get_child("input")
    if input.exists:
        result = rctx.execute([
            "bash",
            rctx.path(rctx.attr._downloader),
            go_module_proxy_go(rctx),
            rctx.path(rctx.attr._pinned),
            input,
            root.get_child("files"),
            who,
        ], environment = dict(environment, TMPDIR = str(root)))
        if result.return_code:
            fail("%s: %s%s" % (who, result.stdout, result.stderr))
        rctx.delete(input)
    result = rctx.execute(["bash", rctx.path(rctx.attr._archiver), root], environment = environment)
    if result.return_code:
        fail("%s: %s%s" % (who, result.stdout, result.stderr))

def _without_sibling_modules(text):
    """A go.mod without its requirements of modules that it replaces by a directory outside its own."""
    lines = text.split("\n")
    siblings = [line.split(" ")[1] for line in lines if line.startswith("replace ") and " => ../" in line]
    return "\n".join([line for line in lines if not [word for word in line.strip().split(" ") if word in siblings]])

def _pinned_go_module_proxy_impl(rctx):
    if rctx.attr.base_state:
        if rctx.attr.srcs or not rctx.attr.base_module:
            fail("pinned_go_module_proxy: base_state takes base_module, not srcs")
        state = rctx.path(rctx.attr.base_state)
        kind = rctx.read(state).strip()
        if kind not in ("base", "none", "unset"):
            fail("pinned_go_module_proxy: unexpected comparison state %r" % kind)
        srcs = [state.dirname.get_child("files").get_child(rctx.attr.base_module).get_child(name) for name in ("go.mod", "go.sum")] if kind == "base" else []
    else:
        if rctx.attr.base_module or sorted([src.name.split("/")[-1] for src in rctx.attr.srcs]) != ["go.mod", "go.sum"]:
            fail("pinned_go_module_proxy: srcs must be one go.mod and its go.sum")
        srcs = [rctx.path(src) for src in rctx.attr.srcs]

    for src in srcs:
        rctx.file("input/" + src.basename, _without_sibling_modules(rctx.read(src)), executable = False)
    fetch_go_module_proxy(rctx, ".", "pinned_go_module_proxy " + rctx.name)
    rctx.file("BUILD.bazel", """\
load("@@//bazel/go:module_proxy.bzl", "extract_go_module_proxy")

extract_go_module_proxy(
    name = "proxy",
    archive = "files.tar",
    visibility = ["//visibility:public"],
)
""", executable = False)
    return rctx.repo_metadata(reproducible = True)

pinned_go_module_proxy = repository_rule(
    implementation = _pinned_go_module_proxy_impl,
    attrs = {
        "srcs": attr.label_list(allow_files = True, doc = "The source labels of one go.mod and its go.sum."),
        "base_state": attr.label(allow_single_file = True, doc = "State file of a change_base repository, instead of srcs."),
        "base_module": attr.string(doc = "Module directory below the change_base repository's files/; omitted where using srcs."),
    } | GO_MODULE_PROXY_FETCH_ATTRS,
    doc = "Acquire one module's verified Go proxy during repository loading; :proxy extracts it offline.",
)
