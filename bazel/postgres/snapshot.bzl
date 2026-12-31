"""postgres_snapshot, the archive of a stopped PostgreSQL cluster that holds a migrated template."""

_TAR = "@tar.bzl//tar/toolchain:type"

def _postgres_snapshot_impl(ctx):
    tar = ctx.toolchains[_TAR]
    output = ctx.actions.declare_file(ctx.label.name + ".tar.zst")
    outputs = [output]
    files = [
        ctx.file._launcher,
        ctx.file._postgres,
        ctx.file._locale_ctype,
        ctx.file._clock,
    ]
    fixture_args = []
    fixture_inputs = []
    if bool(ctx.file.runner) != bool(ctx.file.base) or bool(ctx.file.runner) != bool(ctx.outputs.manifest):
        fail("%s: runner, base and manifest must be given together" % ctx.label)
    if ctx.file.runner:
        fixture_args = [ctx.file.base.path, ctx.file.runner.path, ctx.workspace_name, ctx.outputs.manifest.path]
        outputs.append(ctx.outputs.manifest)
        fixture_inputs = [ctx.file.base, ctx.file.runner]
    ctx.actions.run_shell(
        command = 'bash "$@"',
        arguments = [ctx.file._script.path] + [file.path for file in files] + [
            ctx.executable.builder.path,
            tar.tarinfo.binary.path,
            output.path,
        ] + fixture_args,
        # Nothing reads _host_libc. It keeps machines with different GNU libc versions apart in a
        # shared cache. It names the machine that runs Bazel, so for a remote executor the image in
        # the platform's properties does that (bazel/remote/README.md).
        inputs = depset(
            [ctx.file._script, ctx.file._locales, ctx.file._host_libc] + files + fixture_inputs,
            transitive = [ctx.attr._distribution.files, ctx.attr._locale.files, tar.default.files],
        ),
        tools = [ctx.attr.builder[DefaultInfo].files_to_run],
        outputs = outputs,
        env = tar.tarinfo.default_env | {"PATH": "/usr/bin:/bin"} | ctx.attr.runner_env,
        execution_requirements = {"block-network": "1"} | (
            {"no-remote-exec": "1"} if ctx.attr.client else {}
        ),
        mnemonic = "PostgresFixture" if ctx.file.runner else "PostgresSnapshot",
        progress_message = "Preparing the PostgreSQL fixture %{label}" if ctx.file.runner else "Building the migrated PostgreSQL snapshot %{label}",
    )
    return [DefaultInfo(files = depset([output]))]

postgres_snapshot = rule(
    implementation = _postgres_snapshot_impl,
    attrs = {
        "builder": attr.label(cfg = "target", executable = True, mandatory = True),
        "client": attr.bool(doc = "Build on the same client that restores the snapshot."),
        "runner": attr.label(allow_single_file = True, doc = "Run the builder against the migrated cluster on the wall clock."),
        "runner_env": attr.string_dict(doc = "Environment settings for the fixture runner."),
        "base": attr.label(allow_single_file = True, doc = "Archive to restore before running the fixture builder."),
        "manifest": attr.output(doc = "A manifest written by the fixture runner."),
        "_clock": attr.label(default = ":libfixed_clock.so", allow_single_file = True),
        "_distribution": attr.label(default = ":postgres"),
        "_host_libc": attr.label(default = "@postgres_snapshot_host//:libc-version.txt", allow_single_file = True),
        "_launcher": attr.label(default = ":pg_server.sh", allow_single_file = True),
        "_locale": attr.label(default = ":locale"),
        "_locale_ctype": attr.label(default = ":locale_ctype", allow_single_file = True),
        "_locales": attr.label(default = ":bin/locale", allow_single_file = True),
        "_postgres": attr.label(default = ":bin_postgres", allow_single_file = True),
        "_script": attr.label(default = ":pg_snapshot.sh", allow_single_file = True),
    },
    toolchains = [_TAR],
)
