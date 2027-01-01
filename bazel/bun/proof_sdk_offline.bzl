def _proof_sdk_offline_archives_impl(ctx):
    archives = ctx.actions.declare_directory(ctx.label.name)
    args = ctx.actions.args()
    args.add(ctx.file._script)
    args.add("fetch")
    args.add(ctx.file._lock)
    args.add(archives.path)
    ctx.actions.run(
        executable = ctx.executable._bun,
        arguments = [args],
        inputs = [ctx.file._lock, ctx.file._script],
        outputs = [archives],
        env = {
            "BUN_RUNTIME_TRANSPILER_CACHE_PATH": "0",
            "DO_NOT_TRACK": "1",
        },
        execution_requirements = {"no-remote-exec": "1", "requires-network": "1"},
        mnemonic = "ProofSdkOfflineFetch",
        progress_message = "Downloading the npm archives bun.lock names for %{label}",
    )
    return [DefaultInfo(files = depset([archives]), runfiles = ctx.runfiles(files = [archives]))]

proof_sdk_offline_archives = rule(
    implementation = _proof_sdk_offline_archives_impl,
    attrs = {
        "_bun": attr.label(default = Label("@bun//:bun"), allow_single_file = True, cfg = "exec", executable = True),
        "_lock": attr.label(default = Label("//:bun.lock"), allow_single_file = True),
        "_script": attr.label(default = Label("//bazel/bun:npm-archives.ts"), allow_single_file = True),
    },
)

def _proof_sdk_offline_repository_impl(rctx):
    rctx.file("BUILD.bazel", """\
load("@@//bazel/bun:proof_sdk_offline.bzl", "proof_sdk_offline_archives")

proof_sdk_offline_archives(
    name = "fetch",
    visibility = ["//visibility:public"],
)
""", executable = False)
    return rctx.repo_metadata(reproducible = True)

proof_sdk_offline_repository = repository_rule(
    implementation = _proof_sdk_offline_repository_impl,
    doc = "A repository whose :fetch build action supplies the archives outside the main runfiles tree.",
)
