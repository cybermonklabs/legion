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
        ctx.file._host_runtime,
    ]
    ctx.actions.run_shell(
        command = 'bash "$@"',
        arguments = [ctx.file._script.path] + [file.path for file in files] + [
            ctx.executable.builder.path,
            tar.tarinfo.binary.path,
            output.path,
        ],
        inputs = depset(
            [ctx.file._script, ctx.file._locales] + files,
            transitive = [ctx.attr._distribution.files, ctx.attr._locale.files, tar.default.files],
        ),
        tools = [ctx.attr.builder[DefaultInfo].files_to_run],
        outputs = [output],
        env = tar.tarinfo.default_env | {"PATH": "/usr/bin:/bin"},
        # The repository rule observes the client host. Keep execution there,
        # but let another host with the same declared runtime reuse the archive.
        execution_requirements = {
            "block-network": "1",
            "no-remote-exec": "1",
        },
        mnemonic = "PostgresSnapshot",
        progress_message = "Building the migrated PostgreSQL snapshot %{label}",
    )
    return [DefaultInfo(files = depset([output]))]

postgres_snapshot = rule(
    implementation = _postgres_snapshot_impl,
    attrs = {
        "builder": attr.label(cfg = "target", executable = True, mandatory = True),
        "_clock": attr.label(default = ":libfixed_clock.so", allow_single_file = True),
        "_distribution": attr.label(default = ":postgres"),
        "_host_runtime": attr.label(default = "@postgres_snapshot_host//:snapshot-runtime.txt", allow_single_file = True),
        "_launcher": attr.label(default = ":pg_server.sh", allow_single_file = True),
        "_locale": attr.label(default = ":locale"),
        "_locale_ctype": attr.label(default = ":locale_ctype", allow_single_file = True),
        "_locales": attr.label(default = ":bin/locale", allow_single_file = True),
        "_postgres": attr.label(default = ":bin_postgres", allow_single_file = True),
        "_script": attr.label(default = ":pg_snapshot.sh", allow_single_file = True),
    },
    toolchains = [_TAR],
)
