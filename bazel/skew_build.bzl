"""skew_pack: one pinned commit of //scripts/skew-live:daemon_dispatch_skew_live_test, fetched by a build action.

The action runs scripts/e2e/fetch-daemon-dispatch-skew-pack.sh. It fetches the commit by its ID with
git fetch --depth=1, checks that its root tree is the pinned tree, and writes the commit's objects as a
pack with make-daemon-dispatch-skew-pack.sh. daemon-dispatch-skew-pack-module-files.sh then checks the
pack as the launcher's import does and reads the commit's go.work, go.work.sum, go.mod and go.sum files.
bazel/go/module-proxy.sh downloads the modules those files pin, and go checks each download against
them. bazel/change-base-archive.sh packs that tree as files.tar, with sorted names, time 0, owner 0
and mode 0644.

The outputs are the output groups pack, archive (files.tar) and commit ("<commit> <tree>").
The action reads GitHub and the Go module proxy (requires-network), so it runs on the machine that
runs Bazel (no-remote-exec), as GoModuleProxy and DispatchReleaseSource do. A fetch or a download that
fails makes every target that takes the outputs fail to build, with the script's message in the log.
"""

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
