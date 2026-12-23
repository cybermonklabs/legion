"""postgres_cluster: a PostgreSQL 18 cluster a build step makes and a program writes into, for a
postgres_server (bazel/postgres/defs.bzl) whose servers start on a copy of it."""

def _rlocationpath(ctx, file):
    """file's runfiles path, as $(rlocationpath) writes it."""
    if file.short_path.startswith("../"):
        return file.short_path[len("../"):]
    return ctx.workspace_name + "/" + file.short_path

def _postgres_cluster_impl(ctx):
    out = ctx.actions.declare_file(ctx.label.name + ".tar")
    server = ctx.attr._pg_server[DefaultInfo].files_to_run
    writer = ctx.attr.writer[DefaultInfo].files_to_run
    tar = ctx.attr._tar[DefaultInfo]
    ctx.actions.run(
        executable = ctx.attr._pg_cluster[DefaultInfo].files_to_run,
        arguments = [
            out.path,
            server.executable.path,
            _rlocationpath(ctx, ctx.file._postgres),
            _rlocationpath(ctx, ctx.file._locale_ctype),
            ctx.attr.url_variable,
            writer.executable.path,
            ctx.file._tar.path,
        ],
        inputs = depset(transitive = [tar.files, tar.default_runfiles.files]),
        tools = [server, writer],
        outputs = [out],
        mnemonic = "PostgresCluster",
        progress_message = "Making the PostgreSQL cluster %{label}",
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles(files = [out]))]

postgres_cluster = rule(
    implementation = _postgres_cluster_impl,
    doc = """A stopped PostgreSQL 18 cluster, as a tar archive of its data directory: the cluster
pg_server.sh makes for //bazel/postgres:server, after `writer` wrote into it, with pg_server.sh's
server settings written into its postgresql.auto.conf (bazel/postgres/pg_cluster.sh), so a server
started on a copy of it (pg_cluster_server.sh) runs as pg_server.sh's does. Its server listens on a
Unix socket alone, where the login postgres connects without a password, so the action needs no
network.""",
    attrs = {
        "url_variable": attr.string(
            mandatory = True,
            doc = "The variable that gives `writer` the server's URL.",
        ),
        "writer": attr.label(
            mandatory = True,
            executable = True,
            cfg = "exec",
            doc = "The program that writes into the cluster, run once with no arguments; the cluster fails to build when it fails.",
        ),
        "_locale_ctype": attr.label(default = "//bazel/postgres:locale_ctype", allow_single_file = True, cfg = "exec"),
        "_pg_cluster": attr.label(default = "//bazel/postgres:pg_cluster", executable = True, cfg = "exec"),
        "_pg_server": attr.label(default = "//bazel/postgres:pg_server", executable = True, cfg = "exec"),
        "_postgres": attr.label(default = "//bazel/postgres:bin_postgres", allow_single_file = True, cfg = "exec"),
        "_tar": attr.label(default = "@tar//:tar", allow_single_file = True, cfg = "exec"),
    },
)
