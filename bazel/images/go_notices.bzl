"""Run the pinned release notice collector with the declared SDK and workspace module proxy."""

load("//bazel/go:inner_archive.bzl", "go_archive")
load("//bazel/go:record.bzl", "AS_WRITTEN", "AS_WRITTEN_ATTRS")

def _go_notices_impl(ctx):
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    module = ctx.attr.module
    packages = []
    sources = []
    for binary in ctx.attr.binaries:
        package = binary.label.package
        if not package.startswith(module + "/"):
            fail("%s is outside the notice action's Go module %s" % (binary.label, module))
        packages.append("./" + package.removeprefix(module + "/"))
        for dependency in go_archive("go_notices", binary).transitive.to_list():
            if not dependency.label.workspace_name:
                sources.extend([src for src in dependency.srcs + dependency._embedsrcs if src.is_source])
    files = depset(sources + ctx.files.srcs + [ctx.file.collector]).to_list()
    manifest = ctx.actions.declare_file(ctx.label.name + ".files")
    ctx.actions.write(manifest, "".join(["%s\t%s\n" % (f.path, f.short_path) for f in files]))
    out = ctx.actions.declare_file(ctx.label.name)
    arch = "arm64" if ctx.target_platform_has_constraint(ctx.attr._arm64[platform_common.ConstraintValueInfo]) else "amd64"
    ctx.actions.run_shell(
        command = 'bash "$@"',
        arguments = [
            ctx.file._runner.path,
            sdk.go.path,
            ctx.file._workspace_proxy.path,
            ctx.executable._go_licenses.path,
            ctx.file.collector.short_path,
            manifest.path,
            module,
            arch,
            ctx.file._license.path,
            out.path,
        ] + packages,
        inputs = depset(
            files + [manifest, ctx.file._license, sdk.root_file, sdk.package_list, ctx.file._runner, ctx.file._workspace_proxy],
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        tools = [sdk.go, ctx.attr._go_licenses[DefaultInfo].files_to_run],
        outputs = [out],
        mnemonic = "GoImageNotices",
        progress_message = "Writing Go notices for %{label}",
    )
    return [DefaultInfo(files = depset([out]))]

go_notices = rule(
    implementation = _go_notices_impl,
    attrs = {
        "binaries": attr.label_list(cfg = AS_WRITTEN, mandatory = True, allow_empty = False),
        "collector": attr.label(mandatory = True, allow_single_file = True),
        "module": attr.string(mandatory = True),
        "srcs": attr.label_list(allow_files = True),
        "_arm64": attr.label(default = "@platforms//cpu:aarch64"),
        "_go_licenses": attr.label(default = "//bazel/tools:go-licenses", cfg = "exec", executable = True),
        "_license": attr.label(default = "@image_go_sdk_license//:LICENSE", allow_single_file = True),
        "_runner": attr.label(default = "//bazel/images:go-notices.sh", allow_single_file = True),
        "_workspace_proxy": attr.label(default = "@go_module_proxy//:proxy", allow_single_file = True),
    } | AS_WRITTEN_ATTRS,
    toolchains = ["@rules_go//go:toolchain"],
)
