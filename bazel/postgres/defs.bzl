"""postgres_server, the itest_service of a PostgreSQL 18 server that bazel/postgres/pg_server.sh starts."""

load("@rules_itest//:itest.bzl", "itest_service")

def postgres_server(name, args = [], deps = [], scram_iterations = 1, counted = False, visibility = None):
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
      deps: the services svcinit starts, and waits on, before this one.
      scram_iterations: the iterations of the SCRAM verifier initdb stores for postgres's password:
        1, where every client authenticates by one HMAC (pg_server.sh says why), or 4096 for a
        server whose clients include Bun's SQL client, which refuses fewer.
      counted: whether the server runs under the instruction counter with the insnproc plugin,
        keeping each of its processes' instructions in $TEST_TMPDIR/postgres-server-counts
        (pg_server.sh says how, and where it cannot).
      visibility: the service's visibility.
    """
    counter_data = ["//bazel/qemu:insnproc", "//bazel/qemu:qemu"] if counted else []
    counter_env = {
        "COUNTER_PLUGIN": "$(rlocationpath //bazel/qemu:insnproc)",
        "COUNTER_QEMU": "$(rlocationpath //bazel/qemu:qemu)",
    } if counted else {}
    itest_service(
        name = name,
        args = args,
        autoassign_port = True,
        data = [
            "//bazel/postgres:bin_pg_isready",
            "//bazel/postgres:bin_postgres",
            "//bazel/postgres:locale_ctype",
        ] + counter_data,
        deps = deps,
        env = {
            "LOCALE_CTYPE": "$(rlocationpath //bazel/postgres:locale_ctype)",
            "PORT": "$${PORT}",
            "POSTGRES": "$(rlocationpath //bazel/postgres:bin_postgres)",
            "SCRAM_ITERATIONS": str(scram_iterations),
        } | counter_env,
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
