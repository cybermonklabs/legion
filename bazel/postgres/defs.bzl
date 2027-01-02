"""postgres_server, the itest_service of a PostgreSQL server that bazel/postgres/pg_server.sh starts."""

load("@rules_itest//:itest.bzl", "itest_service")

def _server_declaration_impl(ctx):
    ctx.actions.write(ctx.outputs.out, ctx.attr.declaration)

_server_declaration = rule(
    implementation = _server_declaration_impl,
    attrs = {
        "declaration": attr.string(mandatory = True),
        "out": attr.output(mandatory = True),
    },
)

def postgres_server(
        name,
        args = [],
        postgres = "//bazel/postgres:bin_postgres",
        tree = "//bazel/postgres:postgres",
        init_sql = None,
        snapshot = None,
        shm_mib = 512,
        visibility = None,
        medium_shm_mib = None,
        parity_test_data = False):
    """An itest_service of a PostgreSQL server, a new cluster on the port svcinit assigns it.

    The settings are those of CI's job services (pg_server.sh says which). The port is svcinit's
    choice, not a fixed one: the job's own server holds 5432 on a runner where linux-sandbox is not
    in use. svcinit holds that port from its assignment until it exits (the rules_itest patch
    MODULE.bazel applies), and the server binds it beside that hold, which PostgreSQL's SO_REUSEADDR
    allows on Linux. SIGTERM is a smart shutdown, which waits for every client, and svcinit sends it
    after the test process ended, so none is left; 10 seconds leaves the checkpoint of a shutdown
    room before the SIGKILL.

    The launcher uses /dev/shm when it has room for the reservation.
    Small tests use shm_mib, and medium tests use medium_shm_mib when the server sets it.
    Other tests keep the server in their own directory.
    Servers of all kinds record their reservations in /dev/shm/legion-test-servers-<uid>
    using directory names of the form <MiB>.<random>.
    The launcher leaves free space for the portion of each active reservation not yet written.

    A healthy server can take more than it reserves, such as one that a test gives 200 MiB of
    history. So the launcher stops a server only when its files pass twice its reservation, as a guard
    against a runaway, and that fails the server's own test. Until then such a server takes up to as
    much again, and what it writes between two checks a second apart, from the room that others
    reserved. Where that fills /dev/shm, any server there can fail, of another kind too.

    Args:
      name: the service's name.
      args: options for postgres' command line after pg_server.sh's settings; a later -c wins.
      postgres: the server's bin/postgres. The default is PostgreSQL 18's.
      tree: the files of the tree that postgres runs from.
      init_sql: a file of statements run in template1 before the server starts, one on each line,
        since single-user mode ends a statement at the line's end.
      snapshot: optional stopped-cluster archive to unpack into a private writable data directory.
      shm_mib: the MiB that the server reserves in /dev/shm. A server that takes more than the default
        names more, from a measured peak, so that it takes no room that others reserved, and uses the
        disk where /dev/shm is too small for it.
      visibility: the service's visibility.
      medium_shm_mib: the positive whole number of MiB that a medium test's server reserves in
        /dev/shm. Choose it from a measured peak. None leaves the server in the test's directory.
      parity_test_data: publish the launch inputs for the sidecar parity tests.
    """
    max_shm_mib = 0x3fffffffffffffff
    if medium_shm_mib != None and (type(medium_shm_mib) != "int" or medium_shm_mib <= 0 or medium_shm_mib > max_shm_mib):
        fail("%s: medium_shm_mib must be None or an integer from 1 through %d MiB, got %r" % (name, max_shm_mib, medium_shm_mib))

    data = [
        "//bazel/postgres:bin_pg_isready",
        "//bazel/postgres:locale_ctype",
        postgres,
        tree,
    ] + ([init_sql] if init_sql else [])
    env = {
        "INIT_SQL": "$(rlocationpath %s)" % init_sql if init_sql else "",
        "LOCALE_CTYPE": "$(rlocationpath //bazel/postgres:locale_ctype)",
        "PG_SHM": "/dev/shm",
        "PG_SHM_MIB": str(shm_mib),
        "PG_SHM_MEDIUM_MIB": str(medium_shm_mib) if medium_shm_mib != None else "",
        "PORT": "$${PORT}",
        "POSTGRES": "$(rlocationpath %s)" % postgres,
    }
    if snapshot != None:
        tar = "@bsd_tar_toolchains//:resolved_target_toolchain"
        data += [snapshot, tar]
        env["PG_SNAPSHOT_ARCHIVE"] = "$(rlocationpath %s)" % snapshot
        env["PG_SNAPSHOT_TAR"] = "$(rlocationpath %s)" % tar
    itest_service(
        name = name,
        args = args,
        autoassign_port = True,
        data = data,
        env = env,
        exe = "//bazel/postgres:pg_server_in_memory",
        health_check = "//bazel/postgres:pg_ready",
        health_check_args = [
            "$${PORT}",
            "$(rlocationpath //bazel/postgres:bin_pg_isready)",
        ],
        health_check_timeout = "60s",
        hygienic = False,
        shutdown_timeout = "10s",
        so_reuseport_aware = False,
        testonly = snapshot != None,
        visibility = visibility,
    )
    if parity_test_data:
        native.alias(
            name = name + "_parity_postgres",
            actual = postgres,
            testonly = True,
        )
        _server_declaration(
            name = name + "_parity_declaration",
            declaration = json.encode({
                "args": args,
                "init_sql": str(init_sql) if init_sql != None else None,
                "snapshot": str(snapshot) if snapshot != None else None,
            }),
            out = name + "_parity.json",
            testonly = True,
        )
