"""postgres_server, the itest_service of a PostgreSQL 18 server that bazel/postgres/pg_server.sh starts."""

load("@rules_itest//:itest.bzl", "itest_service")

def postgres_server(name, args = [], deps = [], scram_iterations = 1, visibility = None):
    """An itest_service of a PostgreSQL 18 server, a new cluster on the port svcinit assigns it.

    The full-size connection budget comes from Dispatch's Go code; pg_server.sh describes the
    other settings. The port is svcinit's choice, not a fixed one: svcinit holds it from assignment
    until it exits (the rules_itest patch in MODULE.bazel). On Linux, SO_REUSEADDR lets PostgreSQL
    bind beside that hold. SIGTERM is a smart shutdown, which waits for every client, and svcinit sends it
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
        args = args,
        autoassign_port = True,
        data = [
            "//bazel/postgres:bin_pg_isready",
            "//bazel/postgres:bin_postgres",
            "//bazel/postgres:locale_ctype",
            "//bazel/postgres:test_connection_count",
        ],
        deps = deps,
        env = {
            "LOCALE_CTYPE": "$(rlocationpath //bazel/postgres:locale_ctype)",
            "PORT": "$${PORT}",
            "POSTGRES": "$(rlocationpath //bazel/postgres:bin_postgres)",
            "SCRAM_ITERATIONS": str(scram_iterations),
            "TEST_CONNECTION_COUNT": "$(rlocationpath //bazel/postgres:test_connection_count)",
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
