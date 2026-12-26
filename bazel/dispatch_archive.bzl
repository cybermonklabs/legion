"""Revision-native lifecycle drivers for the rendered Dispatch archive reconstruction test."""

load("//packages/envoy/scripts:defs.bzl", "DispatchReleaseSourceInfo")

def _repository_path(file):
    root = file.owner.workspace_root
    return file.path[len(root) + 1:] if root else file.short_path

def _dispatch_archive_inputs_impl(ctx):
    release = ctx.attr.release[DispatchReleaseSourceInfo]
    if release.commit != ctx.attr.release_commit:
        fail("%s: release source pins %s, expected %s" % (ctx.label, release.commit, ctx.attr.release_commit))
    base = ctx.attr.base[DefaultInfo]
    states = base.files.to_list()
    if len(states) != 1:
        fail("%s: base must provide one change_base state file" % ctx.label)
    base_files = {_repository_path(file): file for file in base.default_runfiles.files.to_list()}
    revision = base_files.get("revision")
    if revision == None:
        fail("%s: base requires change_base(include_revision = True)" % ctx.label)
    drivers = {
        "candidate": ctx.attr.candidate_driver,
        "comparison_base": ctx.attr.base_driver,
        "previous_release": ctx.attr.release_driver,
    }
    manifest = ctx.actions.declare_file(ctx.label.name + ".json")
    ctx.actions.write(manifest, json.encode({
        "comparison_base": {"revision": revision.short_path, "state": states[0].short_path},
        "previous_release": {"revision": release.commit},
        "drivers": {role: target[DefaultInfo].files.to_list()[0].short_path for role, target in drivers.items()},
    }) + "\n")
    files = [manifest, states[0], revision]
    for target in drivers.values():
        files += target[DefaultInfo].files.to_list()
    return [DefaultInfo(files = depset([manifest]), runfiles = ctx.runfiles(files = files))]

dispatch_archive_inputs = rule(
    implementation = _dispatch_archive_inputs_impl,
    attrs = {
        "base": attr.label(mandatory = True),
        "release": attr.label(mandatory = True, providers = [DispatchReleaseSourceInfo]),
        "release_commit": attr.string(mandatory = True),
        "candidate_driver": attr.label(mandatory = True, allow_single_file = True),
        "base_driver": attr.label(mandatory = True, allow_single_file = True),
        "release_driver": attr.label(mandatory = True, allow_single_file = True),
    },
    doc = "Binds both actual comparison revisions and their lifecycle drivers as test runfiles.",
)

def _driver_resources(_os, _inputs_size):
    return {"cpu": 2, "memory": 2048}

def _dispatch_archive_driver_impl(ctx):
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    inputs = [ctx.file.main, ctx.file.adapter, ctx.file._script, sdk.go, sdk.root_file, sdk.package_list]
    if ctx.attr.mode == "release":
        source = ctx.attr.release[DispatchReleaseSourceInfo]
        if source.commit != ctx.attr.commit:
            fail("%s: release source pins %s, expected %s" % (ctx.label, source.commit, ctx.attr.commit))
        archive_path = source.archive.path
        proxy = source.archive.dirname + "/goproxy"
        revision = source.commit
        state = "-"
        inputs += [file for file in source.files.to_list() if file != source.install]
    elif ctx.attr.mode == "base":
        parts = {_repository_path(file): file for file in ctx.attr.base[DefaultInfo].default_runfiles.files.to_list()}
        archive = parts.get("files.tar")
        revision_file = parts.get("revision")
        states = ctx.attr.base[DefaultInfo].files.to_list()
        if revision_file == None or len(states) != 1:
            fail("%s: base needs change_base(include_revision = True)" % ctx.label)
        archive_path = archive.path if archive else "-"
        proxy = ctx.file.proxy.path if archive else "-"
        revision = revision_file.path
        state = states[0].path
        inputs += [revision_file, states[0]] + ([archive, ctx.file.proxy] if archive else [])
    else:
        archive_path = ctx.file.current.path
        proxy = ctx.file.proxy.path
        revision = "candidate"
        state = "-"
        inputs += [ctx.file.current, ctx.file.proxy]
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        command = 'exec bash "$@"',
        arguments = [ctx.file._script.path, ctx.attr.mode, sdk.go.path, archive_path, proxy, output.path, revision, state, ctx.file.main.path, ctx.file.adapter.path],
        inputs = depset(inputs, transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers]),
        outputs = [output],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"block-network": "1"},
        mnemonic = "DispatchArchiveDriver",
        progress_message = "Building revision-native archive lifecycle driver for %{label}",
        resource_set = _driver_resources,
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

dispatch_archive_driver = rule(
    implementation = _dispatch_archive_driver_impl,
    attrs = {
        "mode": attr.string(mandatory = True, values = ["release", "base", "candidate"]),
        "commit": attr.string(),
        "release": attr.label(providers = [DispatchReleaseSourceInfo]),
        "base": attr.label(),
        "current": attr.label(allow_single_file = True),
        "proxy": attr.label(allow_single_file = True),
        "main": attr.label(mandatory = True, allow_single_file = True),
        "adapter": attr.label(mandatory = True, allow_single_file = True),
        "_script": attr.label(default = Label("//packages/envoy/infra/aws:dispatch_archive_driver.sh"), allow_single_file = True),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "Builds a narrow fixture driver against each revision's actual store and display-tree APIs, offline.",
)
