"""postgres_server, the itest_service of a PostgreSQL 18 server that bazel/postgres/pg_server.sh starts."""

load("@rules_itest//:itest.bzl", "itest_service")

def postgres_server(name, args = [], scram_iterations = 1, cluster = None, visibility = None):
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
      cluster: a postgres_cluster (bazel/postgres/cluster.bzl) whose copy the server starts on, in
        place of a new cluster (pg_cluster_server.sh): the cluster holds what its writer wrote, and
        its verifier and settings are those pg_server.sh gives a new cluster, so scram_iterations
        is not read.
      visibility: the service's visibility.
    """
    data = [
        "//bazel/postgres:bin_pg_isready",
        "//bazel/postgres:bin_postgres",
        "//bazel/postgres:locale_ctype",
    ]
    env = {
        "LOCALE_CTYPE": "$(rlocationpath //bazel/postgres:locale_ctype)",
        "PORT": "$${PORT}",
        "POSTGRES": "$(rlocationpath //bazel/postgres:bin_postgres)",
        "SCRAM_ITERATIONS": str(scram_iterations),
    }
    exe = "//bazel/postgres:pg_server"
    if cluster:
        data.extend([cluster, "@tar//:tar"])
        env.pop("SCRAM_ITERATIONS")
        env["CLUSTER"] = "$(rlocationpath %s)" % cluster
        env["CLUSTER_TAR"] = "$(rlocationpath @tar//:tar)"
        exe = "//bazel/postgres:pg_cluster_server"
    itest_service(
        name = name,
        args = args,
        autoassign_port = True,
        data = data,
        env = env,
        exe = exe,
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
