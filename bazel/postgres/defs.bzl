"""postgres_server, the itest_service of a PostgreSQL 18 server that bazel/postgres/pg_server.sh starts."""

load("@rules_itest//:itest.bzl", "itest_service")

# A measurement branch only, never merged: each server logs every statement at its start and with
# its duration, and each checkpoint with its cause, under a prefix of the time, the process, the
# database and the application name. Bind parameters stay out of the log.
_MEASUREMENT_ARGS = [
    "-c",
    "log_min_duration_statement=0",
    "-c",
    "log_statement=all",
    "-c",
    "log_checkpoints=on",
    "-c",
    "log_parameter_max_length=0",
    "-c",
    "log_line_prefix=%m|%p|%d|%a| ",
]

def postgres_server(name, args = [], deps = [], scram_iterations = 1, visibility = None):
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
      visibility: the service's visibility.
    """
    itest_service(
        name = name,
        args = _MEASUREMENT_ARGS + args,
        autoassign_port = True,
        data = [
            "//bazel/postgres:bin_pg_isready",
            "//bazel/postgres:bin_postgres",
            "//bazel/postgres:locale_ctype",
        ],
        deps = deps,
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
