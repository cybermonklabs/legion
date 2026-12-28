"""postgres_server, the itest_service of a PostgreSQL server that bazel/postgres/pg_server.sh starts."""

load("@rules_itest//:itest.bzl", "itest_service")

def postgres_server(
        name,
        args = [],
        postgres = "//bazel/postgres:bin_postgres",
        tree = "//bazel/postgres:postgres",
        init_sql = None,
        snapshot = None,
        shm_mib = 512,
        visibility = None):
    """An itest_service of a PostgreSQL server, a new cluster on the port svcinit assigns it.

    The settings are those of CI's job services (pg_server.sh says which). The port is svcinit's
    choice, not a fixed one: the job's own server holds 5432 on a runner where linux-sandbox is not
    in use. svcinit holds that port from its assignment until it exits (the rules_itest patch
    MODULE.bazel applies), and the server binds it beside that hold, which PostgreSQL's SO_REUSEADDR
    allows on Linux. SIGTERM is a smart shutdown, which waits for every client, and svcinit sends it
    after the test process ended, so none is left; 10 seconds leaves the checkpoint of a shutdown
    room before the SIGKILL.

    pg_server_in_memory.sh keeps a small test's server in /dev/shm where that has room for the
    shm_mib that the server reserves, and every other server in the test's directories. Only small
    tests run before a merge, and a larger test's server can take more than 1 GiB. The directory of
    a server is named <MiB>.<random> in /dev/shm/legion-test-servers-<uid>, so that the launchers of
    every kind of server see what the others reserved. Of the free space, the launcher leaves the
    running servers what they reserved and have yet to write, because servers that started together
    have written little. At 512 MiB each, 16 servers fit in 8 GiB.

    A healthy server can take more than it reserves, such as one that a test gives 200 MiB of
    history. So the launcher stops a server only when its files pass twice its shm_mib, as a guard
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
      shm_mib: the MiB that the server reserves in /dev/shm. A server that takes about 1 GiB or more
        names more than the default, so that it uses the disk where /dev/shm is that small.
      visibility: the service's visibility.
    """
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
