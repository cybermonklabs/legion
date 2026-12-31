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
        ],
        # Nothing reads _host_libc. It keeps machines with different GNU libc versions apart in a
        # shared cache. It names the machine that runs Bazel, so for a remote executor the image in
        # the platform's properties does that (bazel/remote/README.md).
        inputs = depset(
            [ctx.file._script, ctx.file._locales, ctx.file._host_libc] + files,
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

def _runfile_path(ctx, file):
    path = file.short_path
    return path[3:] if path.startswith("../") else ctx.workspace_name + "/" + path

def _postgres_test_fixture_impl(ctx):
    tar = ctx.toolchains[_TAR]
    output = ctx.actions.declare_directory(ctx.label.name)
    args = ctx.actions.args()
    args.add("--fixture")
    args.add(ctx.file.runner)
    args.add(ctx.executable.inner)
    args.add(ctx.file.previous.path)
    args.add(ctx.executable.plain)
    args.add(ctx.executable.stamped)
    args.add(ctx.attr.commit)
    args.add(output.path)
    args.add(tar.tarinfo.binary)
    ctx.actions.run(
        executable = ctx.attr._pg_schema[DefaultInfo].files_to_run,
        arguments = [args],
        tools = [ctx.attr.inner[DefaultInfo].files_to_run],
        inputs = depset(
            [ctx.file.runner, ctx.file.previous, ctx.executable.plain, ctx.executable.stamped, ctx.file._host_libc],
            transitive = [tar.default.files],
        ),
        outputs = [output],
        env = tar.tarinfo.default_env | {
            "PATH": "/usr/bin:/bin",
            "PG_SERVER": _runfile_path(ctx, ctx.file._launcher),
            "POSTGRES": _runfile_path(ctx, ctx.file._postgres),
            "LOCALE_CTYPE": _runfile_path(ctx, ctx.file._locale_ctype),
            "PG_SNAPSHOT_TAR_RUNFILE": _runfile_path(ctx, ctx.file._restore_tar),
        },
        execution_requirements = {"block-network": "1"},
        mnemonic = "PostgresTestFixture",
        progress_message = "Building the uploaded two-build document corpus %{label}",
    )
    runfiles = ctx.runfiles(files = [output, ctx.file._restore_tar]).merge_all([
        ctx.attr._pg_schema[DefaultInfo].default_runfiles,
        ctx.attr._restore_tar[DefaultInfo].default_runfiles,
    ])
    return [DefaultInfo(files = depset([output]), runfiles = runfiles)]

postgres_test_fixture = rule(
    implementation = _postgres_test_fixture_impl,
    attrs = {
        "runner": attr.label(allow_single_file = [".sh"], mandatory = True),
        "inner": attr.label(cfg = "target", executable = True, mandatory = True),
        "previous": attr.label(allow_single_file = True, mandatory = True),
        "plain": attr.label(cfg = "target", executable = True, mandatory = True),
        "stamped": attr.label(cfg = "target", executable = True, mandatory = True),
        "commit": attr.string(mandatory = True),
        "_launcher": attr.label(default = Label(":pg_server.sh"), allow_single_file = True),
        "_postgres": attr.label(default = Label(":bin_postgres"), allow_single_file = True),
        "_locale_ctype": attr.label(default = Label(":locale_ctype"), allow_single_file = True),
        "_pg_schema": attr.label(cfg = "target", default = Label(":pg_schema"), executable = True),
        "_restore_tar": attr.label(default = Label("@bsd_tar_toolchains//:resolved_target_toolchain"), allow_single_file = True),
        "_host_libc": attr.label(default = Label("@postgres_snapshot_host//:libc-version.txt"), allow_single_file = True),
    },
    toolchains = [_TAR],
)
