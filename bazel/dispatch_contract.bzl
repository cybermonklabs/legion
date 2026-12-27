"""Revision-bound operational SQL summaries built offline before the contraction comparison."""

load("//packages/envoy/scripts:defs.bzl", "DispatchReleaseSourceInfo")

def _repository_path(file):
    root = file.owner.workspace_root
    return file.path[len(root) + 1:] if root else file.short_path

def _resources(_os, _inputs_size):
    return {"cpu": 2, "memory": 7168}

def _generate(ctx, mode, archive, proxy, state, revision, migrations, inputs):
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    output = ctx.actions.declare_directory(ctx.label.name)
    args = [mode, sdk.go.path, ctx.executable.generator.path, archive, proxy, output.path, state, revision, migrations]
    for tag in ctx.attr.gotags:
        args += ["--tag", tag]
    ctx.actions.run_shell(
        command = 'exec bash "$@"',
        arguments = [ctx.file._script.path] + args,
        inputs = depset(
            inputs + [ctx.file._script, sdk.go, sdk.root_file, sdk.package_list],
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        tools = [ctx.attr.generator[DefaultInfo].files_to_run],
        outputs = [output],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"block-network": "1"},
        mnemonic = "DispatchContractSummary",
        progress_message = "Summarizing historical operational SQL for %{label}",
        resource_set = _resources,
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

def _base_impl(ctx):
    state = ctx.attr.base[DefaultInfo].files.to_list()
    if len(state) != 1:
        fail("%s: base must hold one change_base state file" % ctx.label)
    files = {_repository_path(file): file for file in ctx.attr.base[DefaultInfo].default_runfiles.files.to_list()}
    revision = files.get("revision")
    if revision == None:
        fail("%s: base requires change_base(include_revision = True)" % ctx.label)
    archive = files.get("files.tar")
    migrations = ctx.actions.declare_file(ctx.label.name + ".migrations")
    ctx.actions.write(migrations, "".join([_repository_path(file) + "\n" for file in ctx.files.migrations if file.basename.endswith(".up.sql")]))
    inputs = [state[0], revision, migrations]
    proxy = "-"
    if archive != None:
        proxy = ctx.file.proxy.path
        inputs += [archive, ctx.file.proxy]
    return _generate(ctx, "base", archive.path if archive else "-", proxy, state[0].path, revision.path, migrations.path, inputs)

def _release_impl(ctx):
    source = ctx.attr.source[DispatchReleaseSourceInfo]
    if source.commit != ctx.attr.commit:
        fail("%s: release source pins %s, expected %s" % (ctx.label, source.commit, ctx.attr.commit))
    return _generate(
        ctx,
        "release",
        source.archive.path,
        source.archive.dirname + "/goproxy",
        "-",
        source.commit,
        "-",
        [file for file in source.files.to_list() if file != source.install],
    )

_COMMON = {
    "generator": attr.label(mandatory = True, executable = True, cfg = "exec"),
    "gotags": attr.string_list(doc = "The historical production build's Go tags."),
    "_script": attr.label(default = Label("//bazel:dispatch-contract.sh"), allow_single_file = True),
}

dispatch_contract_base_summary = rule(
    implementation = _base_impl,
    attrs = dict(_COMMON, **{
        "base": attr.label(mandatory = True, doc = "Revision-bound change_base archive of all protected source inputs."),
        "migrations": attr.label_list(mandatory = True, allow_files = True, doc = "The head's migrations. Where the base holds each of them, there is no contraction and the summary is not built."),
        "proxy": attr.label(mandatory = True, allow_single_file = True, doc = "Verified Go module proxy for the base's module files."),
    }),
    toolchains = ["@rules_go//go:toolchain"],
    doc = "Operational execution summaries of the exact change base, built offline with its module dependencies.",
)

dispatch_contract_release_summary = rule(
    implementation = _release_impl,
    attrs = dict(_COMMON, **{
        "commit": attr.string(mandatory = True),
        "source": attr.label(mandatory = True, providers = [DispatchReleaseSourceInfo]),
    }),
    toolchains = ["@rules_go//go:toolchain"],
    doc = "Operational execution summaries of the pinned release, built offline with its source and dependency inputs.",
)
