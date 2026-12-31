"""postgres_snapshot, the archive of a stopped PostgreSQL cluster that holds a migrated template."""

_TAR = "@tar.bzl//tar/toolchain:type"

def _postgres_snapshot_impl(ctx):
    tar = ctx.toolchains[_TAR]
    output = ctx.actions.declare_file(ctx.label.name + ".tar.zst")
    files = [
        ctx.file._launcher,
        ctx.file._postgres,
        ctx.file._locale_ctype,
        ctx.file._clock,
    ]
    ctx.actions.run_shell(
        command = 'bash "$@"',
        arguments = [ctx.file._script.path] + [file.path for file in files] + [
            ctx.executable.builder.path,
            tar.tarinfo.binary.path,
            output.path,
        ] + [ctx.expand_location(arg, targets = ctx.attr.builder_inputs) for arg in ctx.attr.builder_args],
        # Nothing reads _host_libc. It keeps machines with different GNU libc versions apart in a
        # shared cache. It names the machine that runs Bazel, so for a remote executor the image in
        # the platform's properties does that (bazel/remote/README.md).
        inputs = depset(
            [ctx.file._script, ctx.file._locales, ctx.file._host_libc] + files + ctx.files.builder_inputs,
            transitive = [ctx.attr._distribution.files, ctx.attr._locale.files, tar.default.files],
        ),
        tools = [ctx.attr.builder[DefaultInfo].files_to_run],
        outputs = [output],
        env = tar.tarinfo.default_env | {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"block-network": "1"} | (
            {"no-remote-exec": "1"} if ctx.attr.client else {}
        ),
        mnemonic = "PostgresSnapshot",
        progress_message = "Building the migrated PostgreSQL snapshot %{label}",
    )
    return [DefaultInfo(files = depset([output]))]

postgres_snapshot = rule(
    implementation = _postgres_snapshot_impl,
    attrs = {
        "builder": attr.label(cfg = "target", executable = True, mandatory = True),
        "builder_args": attr.string_list(),
        "builder_inputs": attr.label_list(allow_files = True),
        "client": attr.bool(doc = "Build on the same client that restores the snapshot."),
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

def _postgres_fixture_impl(ctx):
    tar = ctx.toolchains[_TAR]
    server = [
        ctx.file._launcher,
        ctx.file._postgres,
        ctx.file._locale_ctype,
        ctx.file._clock,
    ]
    files = [ctx.file._script, ctx.file.runner, ctx.file._snapshot] + server
    outputs = [ctx.outputs.archive, ctx.outputs.fingerprint]
    ctx.actions.run_shell(
        command = 'bash "$@"',
        arguments = [ctx.file._script.path] + [file.path for file in server] + [
            ctx.file.runner.path,
            tar.tarinfo.binary.path,
            ctx.outputs.archive.path,
            ctx.executable._clock_reader.path,
            ctx.file._postgres.path,
            ctx.executable.builder.path,
            ctx.workspace_name,
            ctx.outputs.fingerprint.path,
        ],
        inputs = depset(
            files + [ctx.file._locales, ctx.file._host_libc],
            transitive = [ctx.attr._distribution.files, ctx.attr._locale.files, tar.default.files],
        ),
        tools = [
            ctx.attr.builder[DefaultInfo].files_to_run,
            ctx.attr._clock_reader[DefaultInfo].files_to_run,
        ],
        outputs = outputs,
        env = tar.tarinfo.default_env | {
            "PATH": "/usr/bin:/bin",
            "PG_SNAPSHOT_ARCHIVE": ctx.file._snapshot.path,
            "PG_SNAPSHOT_TAR": tar.tarinfo.binary.path,
        },
        execution_requirements = {"block-network": "1"},
        mnemonic = "PostgresFixture",
        progress_message = "Preparing the PostgreSQL fixture %{label}",
    )
    return [DefaultInfo(files = depset(outputs))]

postgres_fixture = rule(
    implementation = _postgres_fixture_impl,
    attrs = {
        "archive": attr.output(mandatory = True),
        "builder": attr.label(cfg = "target", executable = True, mandatory = True),
        "fingerprint": attr.output(mandatory = True),
        "runner": attr.label(allow_single_file = True, mandatory = True),
        "_clock": attr.label(default = Label("//bazel/postgres:libfixed_clock.so"), allow_single_file = True),
        "_clock_reader": attr.label(
            cfg = "target",
            default = Label("//packages/envoy/internal/dispatch/store/storetest/cmd/buildtemplate"),
            executable = True,
        ),
        "_distribution": attr.label(default = Label("//bazel/postgres:postgres")),
        "_host_libc": attr.label(default = Label("@postgres_snapshot_host//:libc-version.txt"), allow_single_file = True),
        "_launcher": attr.label(default = Label("//bazel/postgres:pg_server.sh"), allow_single_file = True),
        "_locale": attr.label(default = Label("//bazel/postgres:locale")),
        "_locale_ctype": attr.label(default = Label("//bazel/postgres:locale_ctype"), allow_single_file = True),
        "_locales": attr.label(default = Label("//bazel/postgres:bin/locale"), allow_single_file = True),
        "_postgres": attr.label(default = Label("//bazel/postgres:bin_postgres"), allow_single_file = True),
        "_script": attr.label(default = Label("//bazel/postgres:pg_snapshot.sh"), allow_single_file = True),
        "_snapshot": attr.label(default = Label("//bazel/postgres:dispatch_snapshot"), allow_single_file = True),
    },
    toolchains = [_TAR],
)
