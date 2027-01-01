"""skew_pack: one pinned commit of //scripts/skew-live:daemon_dispatch_skew_live_test, fetched by a build action.

The action runs scripts/e2e/fetch-daemon-dispatch-skew-pack.sh. It fetches the commit by its ID with
git fetch --depth=1, checks that its root tree is the pinned tree, and writes the commit's objects as a
pack with make-daemon-dispatch-skew-pack.sh. daemon-dispatch-skew-pack-module-files.sh then checks the
pack as skew_repo's import does and reads the commit's go.work, go.work.sum, go.mod and go.sum files.
bazel/go/module-proxy.sh downloads the modules those files pin, and go checks each download against
them. bazel/change-base-archive.sh packs that tree as files.tar, with sorted names, time 0, owner 0
and mode 0644.

The outputs are the output groups pack, archive (files.tar) and commit ("<commit> <tree>"), and SkewPackInfo.
The action reads GitHub and the Go module proxy (requires-network), so it runs on the machine that
runs Bazel (no-remote-exec), as GoModuleProxy and DispatchReleaseSource do. A fetch or a download that
fails makes every target that takes the outputs fail to build, with the script's message in the log.

skew_go_build: one binary of a skew_pack's commit, built offline by scripts/e2e/daemon-dispatch-skew-build.sh.
The daemon kind is go test -c -race ./internal/daemon in packages/daemon; the dispatch kind is
go build -tags testhooks ./cmd/dispatch in packages/envoy. GOPROXY is the pack's own files.tar alone,
unpacked, and cgo compiles with the Zig cc of //bazel/tools. The outputs are the output groups binary
and record; the record names the commit, the go version, the environment, the command and the
binary's sha256. The action may run remotely: its inputs are all declared and it reads no network.

skew_repo: the two commits of the live test, prepared by scripts/e2e/make-daemon-dispatch-skew-repo.sh.
It imports both packs with import-daemon-dispatch-skew-pack.sh, which checks each commit, its root
tree, every object of it and no other object, and checks each commit out with git worktree add. The
outputs are the output groups objects (the imported objects), shallow, daemon_tree and dispatch_tree
(each checkout as a tar with sorted names, time 0 and owner 0) and record. The launcher borrows the
objects and the skew script unpacks each tar into its worktree, so no test imports a pack or checks out
a commit. The action may run remotely, as skew_go_build may.
"""

SkewPackInfo = provider(
    doc = "A pinned commit's pack, its module archive and the file that names the commit and tree.",
    fields = {
        "archive": "files.tar: the Go modules that the commit pins.",
        "commit": "The pinned commit, 40 hex digits.",
        "made": "The file that holds \"<commit> <tree>\" of the module archive.",
        "pack": "The pack of the commit's objects.",
        "tree": "The commit's pinned root tree, 40 hex digits.",
    },
)

def _is_sha1(text):
    return len(text) == 40 and all([c in "0123456789abcdef" for c in text.elems()])

def _pack_resources(_os, _inputs_size):
    return {"cpu": 1, "memory": 2048}

def _skew_pack_impl(ctx):
    for field in ["commit", "tree"]:
        if not _is_sha1(getattr(ctx.attr, field)):
            fail("%s: %s must be 40 lower-case hex digits, not %r" % (ctx.label, field, getattr(ctx.attr, field)))
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    pack = ctx.actions.declare_file(ctx.label.name + "/pack")
    archive = ctx.actions.declare_file(ctx.label.name + "/files.tar")
    commit = ctx.actions.declare_file(ctx.label.name + "/commit")
    scripts = [ctx.file._make_pack, ctx.file._module_files, ctx.file._import, ctx.file._downloader, ctx.file._pinned, ctx.file._archiver]
    ctx.actions.run_shell(
        command = "exec /bin/bash \"$@\"",
        arguments = [
            ctx.file._script.path,
            "600",
            ctx.attr.remote,
            ctx.attr.commit,
            ctx.attr.tree,
            ctx.file._git.path,
            ctx.file._tar.path,
            sdk.go.path,
        ] + [file.path for file in scripts] + [pack.dirname],
        inputs = depset(
            [ctx.file._script, ctx.file._git, ctx.file._tar, sdk.go, sdk.root_file, sdk.package_list] + scripts,
            transitive = [
                ctx.attr._git[DefaultInfo].default_runfiles.files,
                ctx.attr._tar[DefaultInfo].default_runfiles.files,
                sdk.tools,
                sdk.srcs,
                sdk.libs,
                sdk.headers,
            ],
        ),
        outputs = [pack, archive, commit],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"no-remote-exec": "1", "requires-network": "1"},
        mnemonic = "SkewPack",
        resource_set = _pack_resources,
        progress_message = "Fetching commit %s and its Go modules for %%{label}" % ctx.attr.commit,
    )
    return [
        DefaultInfo(files = depset([pack, archive, commit])),
        OutputGroupInfo(archive = depset([archive]), commit = depset([commit]), pack = depset([pack])),
        SkewPackInfo(archive = archive, commit = ctx.attr.commit, made = commit, pack = pack, tree = ctx.attr.tree),
    ]

skew_pack = rule(
    implementation = _skew_pack_impl,
    attrs = {
        "commit": attr.string(mandatory = True, doc = "The pinned commit, 40 hex digits."),
        "remote": attr.string(mandatory = True, doc = "The Git URL that serves the commit by its ID."),
        "tree": attr.string(mandatory = True, doc = "The commit's pinned root tree, 40 hex digits."),
        "_archiver": attr.label(default = "//bazel:change-base-archive.sh", allow_single_file = True),
        "_downloader": attr.label(default = "//bazel/go:module-proxy.sh", allow_single_file = True),
        "_git": attr.label(default = "//bazel/tools:git", allow_single_file = True, cfg = "exec"),
        "_import": attr.label(default = "//scripts:e2e/import-daemon-dispatch-skew-pack.sh", allow_single_file = True),
        "_make_pack": attr.label(default = "//scripts:e2e/make-daemon-dispatch-skew-pack.sh", allow_single_file = True),
        "_module_files": attr.label(default = "//scripts:e2e/daemon-dispatch-skew-pack-module-files.sh", allow_single_file = True),
        "_pinned": attr.label(default = "//bazel/tools:go-module-pinned.sh", allow_single_file = True),
        "_script": attr.label(default = "//scripts:e2e/fetch-daemon-dispatch-skew-pack.sh", allow_single_file = True),
        "_tar": attr.label(default = "@tar//:tar", allow_single_file = True, cfg = "exec"),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "A pinned commit as a pack of its objects, with the Go modules its own module files pin as files.tar.",
)

def _daemon_build_resources(_os, _inputs_size):
    return {"cpu": 4, "memory": 10240}

def _dispatch_build_resources(_os, _inputs_size):
    return {"cpu": 4, "memory": 7200}

_BINARIES = {"daemon": "daemon.test", "dispatch": "dispatch"}

def _skew_go_build_impl(ctx):
    info = ctx.attr.pack[SkewPackInfo]
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    binary = ctx.actions.declare_file("%s/%s" % (ctx.label.name, _BINARIES[ctx.attr.kind]))
    record = ctx.actions.declare_file(ctx.label.name + "/record")
    tools = [ctx.file._git, ctx.file._tar, ctx.file._import, ctx.file._cc, ctx.file._zig, ctx.file._zig_cache]
    ctx.actions.run_shell(
        command = "exec /bin/bash \"$@\"",
        arguments = [
            ctx.file._script.path,
            ctx.attr.kind,
            info.commit,
            info.tree,
            info.pack.path,
            info.archive.path,
            info.made.path,
            sdk.go.path,
        ] + [file.path for file in tools] + [binary.path, record.path],
        inputs = depset(
            [ctx.file._script, info.pack, info.archive, info.made, sdk.go, sdk.root_file, sdk.package_list] + tools + ctx.files._zig_lib,
            transitive = [
                ctx.attr._git[DefaultInfo].default_runfiles.files,
                ctx.attr._tar[DefaultInfo].default_runfiles.files,
                sdk.tools,
                sdk.srcs,
                sdk.libs,
                sdk.headers,
            ],
        ),
        outputs = [binary, record],
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "SkewGoBuild",
        resource_set = _daemon_build_resources if ctx.attr.kind == "daemon" else _dispatch_build_resources,
        progress_message = "Building the %s binary of commit %s for %%{label}" % (ctx.attr.kind, info.commit),
    )
    return [
        DefaultInfo(files = depset([binary, record])),
        OutputGroupInfo(binary = depset([binary]), record = depset([record])),
    ]

skew_go_build = rule(
    implementation = _skew_go_build_impl,
    attrs = {
        "kind": attr.string(mandatory = True, values = ["daemon", "dispatch"], doc = "daemon: the daemon's test binary; dispatch: Dispatch built with testhooks."),
        "pack": attr.label(mandatory = True, providers = [SkewPackInfo], doc = "The skew_pack of the commit to build."),
        "_cc": attr.label(default = "//bazel/tools:zig-cc.sh", allow_single_file = True, cfg = "exec"),
        "_git": attr.label(default = "//bazel/tools:git", allow_single_file = True, cfg = "exec"),
        "_import": attr.label(default = "//scripts:e2e/import-daemon-dispatch-skew-pack.sh", allow_single_file = True),
        "_script": attr.label(default = "//scripts:e2e/daemon-dispatch-skew-build.sh", allow_single_file = True),
        "_tar": attr.label(default = "@tar//:tar", allow_single_file = True, cfg = "exec"),
        "_zig": attr.label(default = "//bazel/tools:zig", allow_single_file = True, cfg = "exec"),
        "_zig_cache": attr.label(default = "//bazel/tools:go_cgo_stdlib_zig_cache", allow_single_file = True),
        "_zig_lib": attr.label(default = "//bazel/tools:zig_lib", cfg = "exec"),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "One binary of a pinned commit, built offline from the pack's own modules, and its record.",
)

def _repo_resources(_os, _inputs_size):
    return {"cpu": 1, "memory": 2048}

def _skew_repo_impl(ctx):
    daemon = ctx.attr.daemon[SkewPackInfo]
    dispatch = ctx.attr.dispatch[SkewPackInfo]
    objects = ctx.actions.declare_directory(ctx.label.name + "/objects")
    shallow = ctx.actions.declare_file(ctx.label.name + "/shallow")
    daemon_tree = ctx.actions.declare_file(ctx.label.name + "/daemon.tar")
    dispatch_tree = ctx.actions.declare_file(ctx.label.name + "/dispatch.tar")
    record = ctx.actions.declare_file(ctx.label.name + "/record")
    ctx.actions.run_shell(
        command = "exec /bin/bash \"$@\"",
        arguments = [
            ctx.file._script.path,
            ctx.file._git.path,
            ctx.file._tar.path,
            ctx.file._import.path,
            daemon.pack.path,
            daemon.commit,
            daemon.tree,
            dispatch.pack.path,
            dispatch.commit,
            dispatch.tree,
            record.dirname,
        ],
        inputs = depset(
            [ctx.file._script, ctx.file._git, ctx.file._tar, ctx.file._import, daemon.pack, dispatch.pack],
            transitive = [
                ctx.attr._git[DefaultInfo].default_runfiles.files,
                ctx.attr._tar[DefaultInfo].default_runfiles.files,
            ],
        ),
        outputs = [objects, shallow, daemon_tree, dispatch_tree, record],
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "SkewRepo",
        resource_set = _repo_resources,
        progress_message = "Checking out commits %s and %s for %%{label}" % (daemon.commit, dispatch.commit),
    )
    return [
        DefaultInfo(files = depset([objects, shallow, daemon_tree, dispatch_tree, record])),
        OutputGroupInfo(
            daemon_tree = depset([daemon_tree]),
            dispatch_tree = depset([dispatch_tree]),
            objects = depset([objects]),
            record = depset([record]),
            shallow = depset([shallow]),
        ),
    ]

skew_repo = rule(
    implementation = _skew_repo_impl,
    attrs = {
        "daemon": attr.label(mandatory = True, providers = [SkewPackInfo], doc = "The skew_pack of the daemon commit."),
        "dispatch": attr.label(mandatory = True, providers = [SkewPackInfo], doc = "The skew_pack of the Dispatch commit."),
        "_git": attr.label(default = "//bazel/tools:git", allow_single_file = True, cfg = "exec"),
        "_import": attr.label(default = "//scripts:e2e/import-daemon-dispatch-skew-pack.sh", allow_single_file = True),
        "_script": attr.label(default = "//scripts:e2e/make-daemon-dispatch-skew-repo.sh", allow_single_file = True),
        "_tar": attr.label(default = "@tar//:tar", allow_single_file = True, cfg = "exec"),
    },
    doc = "The objects of two skew_pack commits and an archive of each commit's checkout, for the live test's worktrees.",
)
