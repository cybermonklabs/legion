"""postgres_snapshot, the archive of a stopped PostgreSQL cluster that holds a migrated template."""

_TAR = "@tar.bzl//tar/toolchain:type"

def _archive(
        ctx,
        clock_reader,
        archive,
        tools,
        mnemonic,
        progress_message,
        client = False,
        fixture_args = [],
        fixture_inputs = [],
        fixture_outputs = []):
    tar = ctx.toolchains[_TAR]
    files = [
        ctx.file._launcher,
        ctx.file._postgres,
        ctx.file._locale_ctype,
        ctx.file._clock,
    ]
    ctx.actions.run_shell(
        command = 'bash "$@"',
        arguments = [ctx.file._script.path] + [file.path for file in files] + [
            clock_reader.path,
            tar.tarinfo.binary.path,
            archive.path,
        ] + fixture_args,
        # Nothing reads _host_libc. It keeps machines with different GNU libc versions apart in a
        # shared cache. It names the machine that runs Bazel, so for a remote executor the image in
        # the platform's properties does that (bazel/remote/README.md).
        inputs = depset(
            [ctx.file._script, ctx.file._locales, ctx.file._host_libc] + files + fixture_inputs,
            transitive = [ctx.attr._distribution.files, ctx.attr._locale.files, tar.default.files],
        ),
        tools = [tool[DefaultInfo].files_to_run for tool in tools],
        outputs = [archive] + fixture_outputs,
        env = tar.tarinfo.default_env | {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"block-network": "1"} | (
            {"no-remote-exec": "1"} if client else {}
        ),
        mnemonic = mnemonic,
        progress_message = progress_message,
    )
    return [DefaultInfo(files = depset([archive] + fixture_outputs))]

def _postgres_snapshot_impl(ctx):
    return _archive(
        ctx,
        clock_reader = ctx.executable.builder,
        archive = ctx.actions.declare_file(ctx.label.name + ".tar.zst"),
        tools = [ctx.attr.builder],
        mnemonic = "PostgresSnapshot",
        progress_message = "Building the migrated PostgreSQL snapshot %{label}",
        client = ctx.attr.client,
    )

_SNAPSHOT_ATTRS = {
    "builder": attr.label(cfg = "target", executable = True, mandatory = True),
    "_clock": attr.label(default = Label("//bazel/postgres:libfixed_clock.so"), allow_single_file = True),
    "_distribution": attr.label(default = Label("//bazel/postgres:postgres")),
    "_host_libc": attr.label(default = Label("@postgres_snapshot_host//:libc-version.txt"), allow_single_file = True),
    "_launcher": attr.label(default = Label("//bazel/postgres:pg_server.sh"), allow_single_file = True),
    "_locale": attr.label(default = Label("//bazel/postgres:locale")),
    "_locale_ctype": attr.label(default = Label("//bazel/postgres:locale_ctype"), allow_single_file = True),
    "_locales": attr.label(default = Label("//bazel/postgres:bin/locale"), allow_single_file = True),
    "_postgres": attr.label(default = Label("//bazel/postgres:bin_postgres"), allow_single_file = True),
    "_script": attr.label(default = Label("//bazel/postgres:pg_snapshot.sh"), allow_single_file = True),
}

postgres_snapshot = rule(
    implementation = _postgres_snapshot_impl,
    attrs = _SNAPSHOT_ATTRS | {
        "client": attr.bool(doc = "Build on the same client that restores the snapshot."),
    },
    toolchains = [_TAR],
)

def _postgres_fixture_impl(ctx):
    return _archive(
        ctx,
        clock_reader = ctx.executable._clock_reader,
        archive = ctx.outputs.archive,
        tools = [ctx.attr.builder, ctx.attr._clock_reader],
        mnemonic = "PostgresFixture",
        progress_message = "Preparing the PostgreSQL fixture %{label}",
        fixture_args = [
            ctx.file._snapshot.path,
            ctx.file.runner.path,
            ctx.file._postgres.path,
            ctx.executable.builder.path,
            ctx.workspace_name,
            ctx.outputs.fingerprint.path,
        ],
        fixture_inputs = [ctx.file.runner, ctx.file._snapshot],
        fixture_outputs = [ctx.outputs.fingerprint],
    )

postgres_fixture = rule(
    implementation = _postgres_fixture_impl,
    attrs = _SNAPSHOT_ATTRS | {
        "archive": attr.output(mandatory = True),
        "fingerprint": attr.output(mandatory = True),
        "runner": attr.label(allow_single_file = True, mandatory = True),
        "_clock_reader": attr.label(
            cfg = "target",
            default = Label("//packages/envoy/internal/dispatch/store/storetest/cmd/buildtemplate"),
            executable = True,
        ),
        "_snapshot": attr.label(default = Label("//bazel/postgres:dispatch_snapshot"), allow_single_file = True),
    },
    toolchains = [_TAR],
)
