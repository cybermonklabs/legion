"""postgres_filled_snapshot, the archive of a stopped PostgreSQL cluster restored from a
postgres_snapshot and filled by a Go test binary: templates whose tests clone them rather than fill
them."""

_TAR = "@tar.bzl//tar/toolchain:type"

def _fill_server(_os, _inputs_size):
    # The server and the Go test binary that fills it, as a test of the API package runs them.
    return {"cpu": 2, "memory": 3000}

def _postgres_filled_snapshot_impl(ctx):
    tar = ctx.toolchains[_TAR]
    output = ctx.actions.declare_file(ctx.label.name + ".tar.zst")
    files = [
        ctx.file._launcher,
        ctx.file._postgres,
        ctx.file._locale_ctype,
        ctx.file.base,
    ]
    ctx.actions.run_shell(
        command = 'bash "$@"',
        arguments = [ctx.file._script.path] + [file.path for file in files] + [
            tar.tarinfo.binary.path,
            ctx.executable.builder.path,
            ctx.workspace_name + "/" + ctx.attr.builder.label.package,
            output.path,
        ] + ctx.attr.builder_args,
        # _host_libc keeps machines with different GNU libc versions apart in a shared cache, as
        # postgres_snapshot's does (snapshot.bzl).
        inputs = depset(
            [ctx.file._script, ctx.file._locales, ctx.file._host_libc] + files,
            transitive = [ctx.attr._distribution.files, ctx.attr._locale.files, tar.default.files],
        ),
        tools = [ctx.attr.builder[DefaultInfo].files_to_run],
        outputs = [output],
        env = tar.tarinfo.default_env | {"PATH": "/usr/bin:/bin"} | ctx.attr.builder_env,
        execution_requirements = {"block-network": "1"},
        resource_set = _fill_server,
        mnemonic = "PostgresFilledSnapshot",
        progress_message = "Filling the PostgreSQL snapshot %{label}",
    )
    return [DefaultInfo(files = depset([output]))]

postgres_filled_snapshot = rule(
    implementation = _postgres_filled_snapshot_impl,
    doc = """The cluster of base, a postgres_snapshot, once builder has filled it, archived as
postgres_snapshot archives its cluster, for postgres_server's snapshot.

pg_filled_snapshot.sh starts the server a test's service starts from base (pg_server.sh, with its
settings), on a socket alone, and runs builder, a Go test binary, with builder_args and builder_env,
in its package's runfiles directory, as Bazel runs a test, against that server
(DISPATCH_TEST_DATABASE_URL, DISPATCH_TEST_BAZEL_TEMPLATE). It then stops the server and archives
its data directory, so each page of what builder wrote keeps its layout. Its inputs are builder
with its runfiles, base, PostgreSQL's tree and the launcher, so Bazel fills a new archive whenever
the code that fills it, the migrations or PostgreSQL change.""",
    attrs = {
        "base": attr.label(mandatory = True, allow_single_file = [".tar.zst"]),
        "builder": attr.label(cfg = "target", executable = True, mandatory = True),
        "builder_args": attr.string_list(),
        "builder_env": attr.string_dict(),
        "_distribution": attr.label(default = ":postgres"),
        "_host_libc": attr.label(default = "@postgres_snapshot_host//:libc-version.txt", allow_single_file = True),
        "_launcher": attr.label(default = ":pg_server.sh", allow_single_file = True),
        "_locale": attr.label(default = ":locale"),
        "_locale_ctype": attr.label(default = ":locale_ctype", allow_single_file = True),
        "_locales": attr.label(default = ":bin/locale", allow_single_file = True),
        "_postgres": attr.label(default = ":bin_postgres", allow_single_file = True),
        "_script": attr.label(default = ":pg_filled_snapshot.sh", allow_single_file = True),
    },
    toolchains = [_TAR],
)
