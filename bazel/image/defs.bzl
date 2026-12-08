"""Cacheable native image archives, with a test of their transferable output contract."""

load("//bazel/fetch:defs.bzl", "fetch_marker")

ImageOutputInfo = provider(fields = ["archive", "identity"])

def _image_configuration_impl(settings, attr):
    # The recipes compile their own Go. One non-default tag also gives direct and consumer
    # builds the same transition output directory; resetting to the default alone does not.
    return {
        "@rules_go//go/config:tags": ["native_image_archive"],
        "@rules_go//go/config:race": False,
    }

_image_configuration = transition(
    implementation = _image_configuration_impl,
    inputs = [],
    outputs = ["@rules_go//go/config:tags", "@rules_go//go/config:race"],
)

def _image_archive_test_impl(ctx):
    archive = ctx.outputs.archive
    identity = ctx.outputs.identity
    args = ctx.actions.args()
    args.add("build")
    args.add("--root", [f for f in ctx.files._pins if f.basename == ".bazelrc"][0])
    args.add("--file", ctx.file.dockerfile)
    args.add("--archive", archive)
    args.add("--identity", identity)
    args.add("--buildkit-workflow", ctx.file._buildkit_workflow)
    inputs = ctx.files.data + ctx.files.fetch_markers + ctx.files._pins + [ctx.file.dockerfile, ctx.file._buildkit_workflow]
    if ctx.attr.base:
        base = ctx.attr.base[ImageOutputInfo]
        args.add("--base-archive", base.archive)
        args.add("--base-identity", base.identity)
        inputs += [base.archive, base.identity]
    ctx.actions.run(
        executable = ctx.executable._tool,
        arguments = [args],
        inputs = depset(inputs),
        outputs = [archive, identity],
        mnemonic = "NativeImageArchive",
        progress_message = "Exporting image archive %{label}",
        execution_requirements = {
            "no-sandbox": "1",
            "requires-network": "1",
            "timeout": str(ctx.attr.build_timeout),
        },
        use_default_shell_env = True,
    )
    runner = ctx.actions.declare_file(ctx.label.name + ".sh")
    ctx.actions.write(
        runner,
        "#!/usr/bin/env bash\nset -euo pipefail\nexec \"$TEST_SRCDIR/%s\" verify --archive \"$TEST_SRCDIR/%s/%s\" --identity \"$TEST_SRCDIR/%s/%s\"\n" % (
            ctx.workspace_name + "/" + ctx.executable._tool.short_path,
            ctx.workspace_name,
            archive.short_path,
            ctx.workspace_name,
            identity.short_path,
        ),
        is_executable = True,
    )
    return [
        DefaultInfo(
            executable = runner,
            files = depset([archive, identity]),
            runfiles = ctx.runfiles(files = [archive, identity, ctx.executable._tool] + ctx.files.fetch_markers + ctx.files._pins).merge(ctx.attr._tool[DefaultInfo].default_runfiles),
        ),
        ImageOutputInfo(archive = archive, identity = identity),
    ]

_image_archive_test = rule(
    implementation = _image_archive_test_impl,
    test = True,
    cfg = _image_configuration,
    attrs = {
        "dockerfile": attr.label(allow_single_file = True, mandatory = True),
        "base": attr.label(providers = [ImageOutputInfo]),
        "build_timeout": attr.int(mandatory = True, doc = "The original image build's bound in seconds."),
        "data": attr.label_list(allow_files = True),
        "fetch_markers": attr.label_list(allow_files = True),
        "_pins": attr.label(default = "//:bazel_pins"),
        "_buildkit_workflow": attr.label(default = "//:native_image_buildkit_workflow", allow_single_file = True),
        "_tool": attr.label(default = "//packages/envoy/cmd/image-output", executable = True, cfg = "exec"),
        "_allowlist_function_transition": attr.label(default = "@bazel_tools//tools/allowlists/function_transition_allowlist"),
    },
    outputs = {"archive": "%{name}.tar", "identity": "%{name}.identity.json"},
)

def image_archive_test(name, **kwargs):
    """Build an untagged Docker/OCI-layout archive and test its archive and digest contract."""
    _image_archive_test(name = name, fetch_markers = fetch_marker(name), **kwargs)
