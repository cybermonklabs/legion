"""postgres_server, the itest_service of a PostgreSQL 18 server that bazel/postgres/pg_server.sh
starts, and postgres_seeded_template, a dump of a database a test binary migrates and seeds."""

load("@rules_itest//:itest.bzl", "itest_service")

def postgres_server(name, args = [], scram_iterations = 1, visibility = None):
    """An itest_service of a PostgreSQL 18 server, a new cluster on the port svcinit assigns it.

    The settings are those of CI's job services (pg_server.sh says which). The port is svcinit's
    choice, not a fixed one: the job's own server holds 5432 on a runner where linux-sandbox is not
    in use. svcinit holds that port from its assignment until it exits (the rules_itest patch
    MODULE.bazel applies), and the server binds it beside that hold, which PostgreSQL's SO_REUSEADDR
    allows on Linux. SIGTERM is a smart shutdown, which waits for every client, and svcinit sends it
    after the test process ended, so none is left; 10 seconds leaves the checkpoint of a shutdown
    room before the SIGKILL.

    Args:
      name: the service's name.
      args: options for postgres' command line after pg_server.sh's settings; a later -c wins.
      scram_iterations: the iterations of the SCRAM verifier initdb stores for postgres's password:
        1, where every client authenticates by one HMAC (pg_server.sh says why), or 4096 for a
        server whose clients include Bun's SQL client, which refuses fewer.
      visibility: the service's visibility.
    """
    itest_service(
        name = name,
        args = args,
        autoassign_port = True,
        data = [
            "//bazel/postgres:bin_pg_isready",
            "//bazel/postgres:bin_postgres",
            "//bazel/postgres:locale_ctype",
        ],
        env = {
            "LOCALE_CTYPE": "$(rlocationpath //bazel/postgres:locale_ctype)",
            "PORT": "$${PORT}",
            "POSTGRES": "$(rlocationpath //bazel/postgres:bin_postgres)",
            "SCRAM_ITERATIONS": str(scram_iterations),
        },
        exe = "//bazel/postgres:pg_server",
        health_check = "//bazel/postgres:pg_ready",
        health_check_args = [
            "$${PORT}",
            "$(rlocationpath //bazel/postgres:bin_pg_isready)",
        ],
        health_check_timeout = "60s",
        hygienic = False,
        shutdown_timeout = "10s",
        so_reuseport_aware = False,
        visibility = visibility,
    )

def _seeded_template_impl(ctx):
    dump = ctx.actions.declare_file(ctx.label.name + ".dump")
    keys = ctx.actions.declare_file(ctx.label.name + ".keys")
    args = ctx.actions.args()
    args.add(ctx.file._postgres)
    args.add(ctx.file._locale_ctype)
    args.add(ctx.executable.writer)
    args.add(dump)
    args.add(keys)
    base = []
    if ctx.attr.base:
        info = ctx.attr.base[DefaultInfo]
        states = [file for file in info.files.to_list() if file.basename == "state"]
        if len(states) != 1:
            fail("%s: base names %s, whose files hold %d files named state, not one" % (ctx.label, ctx.attr.base.label, len(states)))
        if not ctx.attr.migrations:
            fail("%s: base names a change base, so migrations names the directory of its set below the base's files/" % ctx.label)
        args.add(states[0])
        args.add(ctx.attr.migrations)
        base = [info.files, info.default_runfiles.files]
    ctx.actions.run(
        executable = ctx.file._script,
        arguments = [args],
        # The writer is an input, not a tool: its runfiles, the data of the test it is the inner of,
        # would put that test's data, the change base among it, into the key of every template.
        inputs = depset(
            [ctx.file._postgres, ctx.file._locale_ctype, ctx.executable.writer],
            transitive = [ctx.attr._tree[DefaultInfo].files, ctx.attr._locale[DefaultInfo].files] + base,
        ),
        outputs = [dump, keys],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"block-network": "1"},
        resource_set = _seeded_template_resources,
        mnemonic = "PostgresSeededTemplate",
        progress_message = "Seeding the template %{label} on a PostgreSQL server of its own",
    )
    return [DefaultInfo(files = depset([dump]), runfiles = ctx.runfiles(files = [dump, keys]))]

def _seeded_template_resources(_os, _inputs_size):
    return {"cpu": 3, "memory": 1024}

postgres_seeded_template = rule(
    implementation = _seeded_template_impl,
    doc = """A dump of a seeded database, built by one action for each set of its inputs
    (seeded_template.sh), so that a test restores it in place of migrating and seeding it.

    The action starts a PostgreSQL 18 server of its own, listening only on a Unix socket, and runs
    writer, a store test binary, with DISPATCH_SEEDED_TEMPLATE_KEYS set: its TestMain migrates a
    database through the set and seeds it, and writes the made keys by schema, table and constraint
    name to <name>.keys, since a restore keeps names and not oids. pg_dump writes the database to
    <name>.dump. The target's file is the dump, and its runfiles hold the keys beside it. The set is
    the writer's embedded one, or, where base names @dispatch_migrations_base//:base, the change
    base's files below migrations; with a base whose state is not base, both files are empty.""",
    attrs = {
        "base": attr.label(allow_files = True, doc = "The change base's repository target, whose set the database is migrated through in place of the writer's embedded set."),
        "migrations": attr.string(doc = "The directory of the set below the base's files/."),
        "writer": attr.label(mandatory = True, executable = True, cfg = "target", doc = "The store test binary whose TestMain migrates and seeds the database, in the configuration of the tests, which build it already."),
        "_locale": attr.label(default = "//bazel/postgres:locale", cfg = "exec"),
        "_locale_ctype": attr.label(default = "//bazel/postgres:locale_ctype", allow_single_file = True, cfg = "exec"),
        "_postgres": attr.label(default = "//bazel/postgres:bin_postgres", allow_single_file = True, cfg = "exec"),
        "_script": attr.label(default = "//bazel/postgres:seeded_template.sh", allow_single_file = True, cfg = "exec"),
        "_tree": attr.label(default = "//bazel/postgres:postgres", cfg = "exec"),
    },
)
