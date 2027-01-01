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
    base = [ctx.file.base] if ctx.file.base else []
    env = tar.tarinfo.default_env | {"PATH": "/usr/bin:/bin"}
    if ctx.file.base:
        env["PG_SNAPSHOT_ARCHIVE"] = ctx.file.base.path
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
            [ctx.file._script, ctx.file._locales, ctx.file._host_libc] + files + base + ctx.files.builder_inputs,
            transitive = [ctx.attr._distribution.files, ctx.attr._locale.files, tar.default.files],
        ),
        tools = [ctx.attr.builder[DefaultInfo].files_to_run] + [
            tool[DefaultInfo].files_to_run
            for tool in ctx.attr.builder_tools
        ],
        outputs = [output],
        env = env,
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
        "base": attr.label(allow_single_file = True),
        "builder": attr.label(cfg = "target", executable = True, mandatory = True),
        "builder_args": attr.string_list(),
        "builder_inputs": attr.label_list(allow_files = True),
        "builder_tools": attr.label_list(cfg = "target"),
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
