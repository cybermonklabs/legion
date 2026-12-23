"""Build an empty cluster from the same PostgreSQL distribution the test runs."""

def _cluster_archive_impl(ctx):
    archive = ctx.actions.declare_file(ctx.label.name + ".tar")
    ctx.actions.run_shell(
        inputs = depset(
            direct = [ctx.file._script, ctx.file._postgres, ctx.file._locale_ctype],
            transitive = [ctx.attr._distribution[DefaultInfo].files, ctx.attr._locale[DefaultInfo].files],
        ),
        outputs = [archive],
        command = 'exec bash "$1" --prepare-template "$2" "$3" "$4" "$5"',
        arguments = [
            ctx.file._script.path,
            ctx.file._postgres.path,
            ctx.file._locale_ctype.path,
            archive.path,
            str(ctx.attr.scram_iterations),
        ],
        env = {"LC_ALL": "C", "PATH": "/usr/bin:/bin"},
        mnemonic = "PostgresClusterTemplate",
        progress_message = "Initializing the empty PostgreSQL cluster for %{label}",
    )
    return [DefaultInfo(files = depset([archive]))]

_cluster_archive = rule(
    implementation = _cluster_archive_impl,
    attrs = {
        "scram_iterations": attr.int(mandatory = True, values = [1, 4096]),
        "_distribution": attr.label(cfg = "exec", default = Label("//bazel/postgres:postgres")),
        "_locale": attr.label(cfg = "exec", default = Label("//bazel/postgres:locale")),
        "_locale_ctype": attr.label(allow_single_file = True, cfg = "exec", default = Label("//bazel/postgres:locale_ctype")),
        "_postgres": attr.label(allow_single_file = True, cfg = "exec", default = Label("//bazel/postgres:bin_postgres")),
        "_script": attr.label(allow_single_file = True, default = Label("//bazel/postgres:pg_server.sh")),
    },
)

def postgres_cluster_template(name, scram_iterations, visibility):
    """Select a template whose initdb and test platforms have the same CPU."""
    archives = {}
    for cpu in ["aarch64", "x86_64"]:
        constraint = "@platforms//cpu:" + cpu
        archive = name + "_" + cpu
        _cluster_archive(
            name = archive,
            exec_compatible_with = ["@platforms//os:linux", constraint],
            scram_iterations = scram_iterations,
            target_compatible_with = ["@platforms//os:linux", constraint],
        )
        archives[constraint] = ":" + archive
    native.alias(name = name, actual = select(archives), visibility = visibility)
