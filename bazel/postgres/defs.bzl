"""postgres_server, the itest_service of a PostgreSQL 18 server that bazel/postgres/pg_server.sh starts."""

load("@rules_itest//:itest.bzl", "itest_service")

_CLUSTER_TEMPLATES = {
    1: "//bazel/postgres:cluster_template",
    4096: "//bazel/postgres:cluster_template_bun",
}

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
      scram_iterations: the iterations of the SCRAM verifier initdb stores for postgres's password.
        1 and 4096 select prebuilt clusters; other values initialize a new cluster at startup.
      visibility: the service's visibility.
    """
    _postgres_service(name, args, deps, scram_iterations, visibility, _CLUSTER_TEMPLATES.get(scram_iterations))

def postgres_server_for_test(name, scram_iterations, template = None):
    """Start a fresh or deliberately incompatible server in the template test."""
    _postgres_service(name, [], [], scram_iterations, ["//visibility:private"], template)

def _postgres_service(name, args, deps, scram_iterations, visibility, template):
    env = {
        "LOCALE_CTYPE": "$(rlocationpath //bazel/postgres:locale_ctype)",
        "PG_CLUSTER_TEMPLATE": "$(rlocationpath %s)" % template if template else "",
        "PORT": "$${PORT}",
        "POSTGRES": "$(rlocationpath //bazel/postgres:bin_postgres)",
        "SCRAM_ITERATIONS": str(scram_iterations),
    }
    itest_service(
        name = name,
        args = args,
        autoassign_port = True,
        data = [
            "//bazel/postgres:bin_pg_isready",
            "//bazel/postgres:bin_postgres",
            "//bazel/postgres:locale_ctype",
        ] + ([template] if template else []),
        deps = deps,
        env = env,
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
