"""The servers a test target may start before its tests, the variables each gives the test, and
the files it adds to the test's data for them.

Both test macros that take `services` read this one table: bazel/go/defs.bzl's go_test and
bazel/sh/defs.bzl's harness_test, which wrap their test in a rules_itest service_test.
"""

# The URL of a server of //bazel/postgres as CI's job services gave it: superuser postgres with
# password ci, on the port svcinit assigned the service (`$${<label>}`), with no TLS.
_POSTGRES_URL = "postgres://postgres:ci@127.0.0.1:$${@@%s}/postgres?sslmode=disable"

# The services a test may name: each one's itest_service, the variables it gives the test, the
# names the repository's tests already read for that server (docs/testing.md, "The server
# `LEGION_TEST_PG_DSN` names"), and the files it adds to the test's data for them. On Linux, svcinit
# holds each port it assigns a service that is not so_reuseport_aware until svcinit exits
# (bazel/patches' rules_itest-hold-service-ports.patch), so the service's listener must set
# SO_REUSEADDR to bind it, as PostgreSQL and Go's net.Listen do; one that does not is refused it.
SERVICES = {
    "postgres": struct(
        label = "//bazel/postgres:server",
        env = {
            "BROKER_TEST_DATABASE_URL": _POSTGRES_URL % "//bazel/postgres:server",
            "DISPATCH_TEST_DATABASE_URL": _POSTGRES_URL % "//bazel/postgres:server",
            "LEGION_TEST_PG_DSN": _POSTGRES_URL % "//bazel/postgres:server",
        },
        data = [],
    ),
    "postgres_pg_stat": struct(
        label = "//bazel/postgres:server_pg_stat",
        env = {
            "DISPATCH_PG_STAT_DATABASE_URL": _POSTGRES_URL % "//bazel/postgres:server_pg_stat",
        },
        data = [],
    ),
    # nats-server 2.15.1 with no JetStream and no users, as CI's jobs ran their NATS service for the
    # Bun suites that read LEGION_TEST_NATS_URL (bazel/nats/nats_server.sh): its client URL, and
    # its monitoring endpoint's base URL, the pair a test that reads one reads beside the other
    # (JOB_URLS).
    "nats": struct(
        label = "//bazel/nats:server",
        env = {
            "LEGION_TEST_NATS_MONITOR_URL": "http://127.0.0.1:$${@@//bazel/nats:server.monitor}",
            "LEGION_TEST_NATS_URL": "nats://127.0.0.1:$${@@//bazel/nats:server.client}",
        },
        data = [],
    ),
    # nats-server 2.15.3 with JetStream and no users (bazel/nats/nats_server.sh): the pool of the
    # daemon's NATS fixture (packages/daemon/internal/testnats), which takes the server these two
    # variables name, empties it for each test and holds it for one test at a time.
    "nats_jetstream": struct(
        label = "//bazel/nats:server_jetstream",
        env = {
            "LEGION_TEST_NATS_MONITOR_URL": "http://127.0.0.1:$${@@//bazel/nats:server_jetstream.monitor}",
            "LEGION_TEST_NATS_URL": "nats://127.0.0.1:$${@@//bazel/nats:server_jetstream.client}",
        },
        data = [],
    ),
    # SeaweedFS's S3 gateway, which packages/envoy/internal/tests3's Start uses when TESTS3_ENDPOINT
    # is set: its endpoint; its master's and its filer's addresses in weed's own form,
    # <host>:<port>.<gRPC port>, which one-collection.sh takes; its log, in svcinit's socket
    # directory (bazel/seaweedfs:server writes it there); and the weed whose shell that script runs.
    "seaweedfs": struct(
        label = "//bazel/seaweedfs:server",
        env = {
            "TESTS3_ENDPOINT": "http://127.0.0.1:$${@@//bazel/seaweedfs:server.s3}",
            "TESTS3_FILER": "127.0.0.1:$${@@//bazel/seaweedfs:server.filer}.$${@@//bazel/seaweedfs:server.filer_grpc}",
            "TESTS3_LOG": "$${SOCKET_DIR}/seaweedfs.log",
            "TESTS3_MASTER": "127.0.0.1:$${@@//bazel/seaweedfs:server.master}.$${@@//bazel/seaweedfs:server.master_grpc}",
            "TESTS3_WEED": "$(rlocationpath //bazel/seaweedfs:weed)",
        },
        data = ["//bazel/seaweedfs:weed"],
    ),
}

# The tags that take a test out of the sandbox or let it reach the network. A target with services
# runs in the sandbox under block-network: linux-sandbox gives it a network namespace of its own,
# and its servers answer on its own loopback. Where no linux-sandbox runs (processwrapper-sandbox),
# svcinit on Linux still holds each port it assigned until the server binds it (bazel/patches'
# rules_itest-hold-service-ports.patch), so no other test's bind of port 0 or connect() gets it.
SANDBOX_EXITS = ["no-sandbox", "requires-network", "local"]

def without(tags, dropped):
    """tags, each once, less those of dropped."""
    kept = []
    for tag in tags:
        if tag not in dropped and tag not in kept:
            kept.append(tag)
    return kept

# The URLs of the servers a CI job runs. No configuration passes them to every test: the Go, shell
# and Bun macros add them to a test's env_inherit, every one for an external test and those of its
# job_services for a service owner (job_service_urls), so a test whose result may be reused reads
# no job's server.
JOB_URLS = [
    "BROKER_TEST_DATABASE_URL",
    "DISPATCH_TEST_DATABASE_URL",
    "LEGION_E2E_PG_DSN",
    "LEGION_TEST_NATS_MONITOR_URL",
    "LEGION_TEST_NATS_URL",
    "LEGION_TEST_PG_DSN",
]

def with_job_urls(env_inherit, urls):
    """env_inherit, with each of urls it does not name added."""
    return list(env_inherit) + [key for key in urls if key not in env_inherit]

def job_service_urls(job_services):
    """The variables the services job_services names give a test, which an owner inherits from the job."""
    return [key for service in job_services for key in SERVICES[service].env]

def service_env(target, services, env):
    """The variables services give the test of target, a label for a refusal's text: each URL of
    each service, refusing a service SERVICES does not hold and a key of env a service gives."""
    given = {}
    for service in services:
        if service not in SERVICES:
            fail("%s: services names %s, and bazel/go/services.bzl knows only %s" % (
                target,
                repr(service),
                ", ".join(sorted(SERVICES)),
            ))
        for key, value in SERVICES[service].env.items():
            if key in env:
                fail("%s: env gives %s, which its service %s gives the test as the URL of the server it starts" % (
                    target,
                    key,
                    service,
                ))
            given[key] = value
    return given

def service_data(services, data):
    """data, with each file services add to the test's data that data does not already hold, once:
    Bazel refuses a label that one data names twice. Call it after service_env, which refuses a
    service SERVICES does not hold."""
    held = None
    for service in services:
        for label in SERVICES[service].data:
            if held == None:
                held = [str(native.package_relative_label(entry)) for entry in data]
            if str(Label(label)) not in held:
                held.append(str(Label(label)))
                data = data + [label]
    return data
