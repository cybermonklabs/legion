"""The servers a test target may start before its tests, the variables each gives the test, and
the files it adds to the test's data for them.

Every test macro that takes `services` reads this one table: bazel/go/defs.bzl's go_test,
bazel/sh/defs.bzl's harness_test and deadline_test, and bazel/bun/defs.bzl's bun_test, which wrap
their test in a rules_itest service_test.
"""

load("//bazel/seaweedfs:collection.bzl", "FILER_COLLECTION")

# The URL of a server of //bazel/postgres as CI's job services gave it: superuser postgres with
# password ci, on the port svcinit assigned the service (`$${<label>}`), with no TLS.
_POSTGRES_URL = "postgres://postgres:ci@127.0.0.1:$${@@%s}/postgres?sslmode=disable"

# The itest_services of //bazel/nats's nats_jetstream_pool group, one server each, which
# bazel/nats/BUILD.bazel defines from this list: at least as many as the daemon's test binaries run
# pool tests at once (four, the -test.parallel internal/daemon's and internal/intake's TestMain set).
NATS_JETSTREAM_POOL = ["server_jetstream_%d" % i for i in range(1, 9)]

def _nats_urls(servers):
    """The two variables the daemon's NATS fixture (packages/daemon/internal/testnats) reads for
    servers of //bazel/nats: their client URLs and their monitoring endpoints' base URLs, each list
    comma-separated in the same order."""
    return {
        "LEGION_TEST_NATS_MONITOR_URLS": ",".join(["http://127.0.0.1:$${@@//bazel/nats:%s.monitor}" % server for server in servers]),
        "LEGION_TEST_NATS_URLS": ",".join(["nats://127.0.0.1:$${@@//bazel/nats:%s.client}" % server for server in servers]),
    }

# The services a test may name: each one's itest_service, the variables it gives the test, the
# names the repository's tests already read for that server (docs/testing/the-server-legion_test_pg_dsn-names.md, "The server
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
    # The postgres service's server for Bun clients (//bazel/postgres:server_bun): the same three
    # variables, its verifier at 4,096 SCRAM iterations, which Bun's SQL client requires.
    "postgres_bun": struct(
        label = "//bazel/postgres:server_bun",
        env = {
            "BROKER_TEST_DATABASE_URL": _POSTGRES_URL % "//bazel/postgres:server_bun",
            "DISPATCH_TEST_DATABASE_URL": _POSTGRES_URL % "//bazel/postgres:server_bun",
            "LEGION_TEST_PG_DSN": _POSTGRES_URL % "//bazel/postgres:server_bun",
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
    "postgres_without_textsearch": struct(
        label = "//bazel/postgres:server_without_textsearch",
        env = {"DISPATCH_TEST_NO_TEXTSEARCH_DATABASE_URL": _POSTGRES_URL % "//bazel/postgres:server_without_textsearch"},
        data = [],
    ),
    "postgres_without_textsearch_preload": struct(
        label = "//bazel/postgres:server_without_textsearch_preload",
        env = {"DISPATCH_TEST_TEXTSEARCH_NOT_PRELOADED_DATABASE_URL": _POSTGRES_URL % "//bazel/postgres:server_without_textsearch_preload"},
        data = [],
    ),
    "postgres_autovacuum": struct(
        label = "//bazel/postgres:server_autovacuum",
        env = {"DISPATCH_TEST_DATABASE_URL": _POSTGRES_URL % "//bazel/postgres:server_autovacuum"},
        data = [],
    ),
    # nats-server 2.15.4 with no JetStream and no users, as CI's jobs run their NATS service for the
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
    # nats-server 2.15.4 with JetStream and no users (bazel/nats/nats_server.sh): the pool of the
    # daemon's NATS fixture (packages/daemon/internal/testnats), which empties the server these two
    # variables name for each test and holds it for one test at a time. For a target whose tests
    # take it one at a time.
    "nats_jetstream": struct(
        label = "//bazel/nats:server_jetstream",
        env = _nats_urls(["server_jetstream"]),
        data = [],
    ),
    # The same pool of eight such servers (NATS_JETSTREAM_POOL), for a target whose tests hold
    # servers at once: each test still holds one server alone, and as many run together as the
    # target's TestMain runs tests at once (four in internal/daemon and internal/intake).
    "nats_jetstream_pool": struct(
        label = "//bazel/nats:server_jetstream_pool",
        env = _nats_urls(NATS_JETSTREAM_POOL),
        data = [],
    ),
    # The event-store fixture needs JetStream before migration, and takes the reader
    # binary as data so the test can start and stop it after migration.
    "nats_event_store": struct(
        label = "//bazel/nats:server_event_store",
        env = {
            "TELEMETRY_NATS_URL": "nats://127.0.0.1:$${@@//bazel/nats:server_event_store.client}",
            "TELEMETRY_READER_RUNFILE": "$(rlocationpath //bazel/redpanda:connect)",
        },
        data = ["//bazel/redpanda:connect"],
    ),
    "clickhouse": struct(
        label = "//bazel/clickhouse:server",
        env = {
            "TELEMETRY_CLICKHOUSE_NATIVE": "127.0.0.1:$${@@//bazel/clickhouse:server.native}",
            "TELEMETRY_CLICKHOUSE_URL": "http://127.0.0.1:$${@@//bazel/clickhouse:server.http}",
        },
        data = [],
    ),
    "clickhouse_replicas": struct(
        label = "//bazel/clickhouse:replicas",
        env = {
            "TELEMETRY_REPLICA_HTTP_1": "http://127.0.0.1:$${@@//bazel/clickhouse:replica_1.http}",
            "TELEMETRY_REPLICA_HTTP_2": "http://[::1]:$${@@//bazel/clickhouse:replica_2.http}",
            "TELEMETRY_REPLICA_NATIVE_PORT": "$${@@//bazel/clickhouse:keeper.replicas_native}",
        },
        data = [],
    ),
    "clickhouse_volume": struct(
        label = "//bazel/clickhouse:server_volume",
        env = {
            "TELEMETRY_CLICKHOUSE_NATIVE": "127.0.0.1:$${@@//bazel/clickhouse:server_volume.native}",
            "TELEMETRY_CLICKHOUSE_URL": "http://127.0.0.1:$${@@//bazel/clickhouse:server_volume.http}",
        },
        data = [],
    ),
    "clickhouse_claims": struct(
        label = "//bazel/clickhouse:server_claims",
        env = {
            "TELEMETRY_CLICKHOUSE_NATIVE": "127.0.0.1:$${@@//bazel/clickhouse:server_claims.native}",
            "TELEMETRY_CLICKHOUSE_URL": "http://127.0.0.1:$${@@//bazel/clickhouse:server_claims.http}",
        },
        data = [],
    ),
    # SeaweedFS's S3 gateway, which packages/envoy/internal/tests3's Start uses when TESTS3_ENDPOINT
    # is set: its endpoint; its master's and its filer's addresses in weed's own form,
    # <host>:<port>.<gRPC port>, which one-collection.sh takes; the -filer.collection the server
    # started with, which that script grows; its log, in svcinit's socket directory
    # (bazel/seaweedfs:server writes it there); and the weed whose shell that script runs.
    "seaweedfs": struct(
        label = "//bazel/seaweedfs:server",
        env = {
            "TESTS3_ENDPOINT": "http://127.0.0.1:$${@@//bazel/seaweedfs:server.s3}",
            "TESTS3_FILER": "127.0.0.1:$${@@//bazel/seaweedfs:server.filer}.$${@@//bazel/seaweedfs:server.filer_grpc}",
            "TESTS3_FILER_COLLECTION": FILER_COLLECTION,
            "TESTS3_LOG": "$${SOCKET_DIR}/seaweedfs.log",
            "TESTS3_MASTER": "127.0.0.1:$${@@//bazel/seaweedfs:server.master}.$${@@//bazel/seaweedfs:server.master_grpc}",
            "TESTS3_MASTER_GET": "$(rlocationpath //packages/envoy/internal/tests3/cmd/masterget)",
            "TESTS3_WEED": "$(rlocationpath //bazel/seaweedfs:weed)",
        },
        data = [
            "//bazel/seaweedfs:weed",
            "//packages/envoy/internal/tests3/cmd/masterget",
        ],
    ),
}

# The tags that take a test out of the sandbox or let it reach the network. A service owner runs
# under block-network unless it is tagged no-sandbox or requires-docker (service_test_tags):
# linux-sandbox gives it a network namespace of its own, and its servers answer on its own
# loopback. Where no linux-sandbox runs (processwrapper-sandbox), and in the runner's namespace a
# requires-docker owner shares, svcinit on Linux still holds each port it assigned until the server
# binds it (bazel/patches' rules_itest-hold-service-ports.patch), so no other test's bind of port 0
# or connect() gets it.
SANDBOX_EXITS = ["no-sandbox", "requires-network", "local"]

# The tag of a test that starts containers (bazel/sh/defs.bzl's REQUIRES_DOCKER, which loads this
# file, so it cannot be loaded from there).
_REQUIRES_DOCKER = "requires-docker"

def without(tags, dropped):
    """tags, each once, less those of dropped."""
    kept = []
    for tag in tags:
        if tag not in dropped and tag not in kept:
            kept.append(tag)
    return kept

# The URLs of the servers a CI job runs, and the directory of its Postgres's test connection budget
# (testdb.TakeSlots), which every test that reads that server shares so that their slots bound it
# together. The Go, shell and Bun macros add them to an external test that starts no services;
# a Go test tagged no-test-services takes none. No configuration passes them to every test.
JOB_URLS = [
    "BROKER_TEST_DATABASE_URL",
    "DISPATCH_TEST_DATABASE_URL",
    "DISPATCH_TEST_SLOTS_DIR",
    "LEGION_E2E_PG_DSN",
    "LEGION_TEST_NATS_MONITOR_URL",
    "LEGION_TEST_NATS_URL",
    "LEGION_TEST_PG_DSN",
]

def with_job_urls(env_inherit, urls):
    """env_inherit, with each of urls it does not name added."""
    return list(env_inherit) + [key for key in urls if key not in env_inherit]

def external_job_env_inherit(env_inherit, fixed_env):
    """Job URLs fill only the variables the external test does not set itself."""
    return with_job_urls(
        [key for key in env_inherit if key not in fixed_env],
        [key for key in JOB_URLS if key not in fixed_env],
    )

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

                # An inherited data attribute from native.existing_rule is a tuple.
                data = list(data)
            if str(Label(label)) not in held:
                held.append(str(Label(label)))
                data.append(label)
    return data

def service_test_tags(tags):
    """The tags of an owner's service_test: test_tags' tags of the target, less the sandbox exits,
    which the owner runs without.

    A sandbox exit says the target's tests read what no input of its key holds (the checkout, the
    host's tools), and linux-sandbox mounts the host's files read-only, so the owner's sandbox does
    not stop such a read: the external test_tags gave the target for it stays. An owner runs under
    block-network, so its tests reach nothing but the servers it starts.

    Two exceptions. An owner tagged requires-docker (bazel/sh/defs.bzl) runs under the
    requires-network test_tags gave it for that tag, in the runner's network namespace, where Docker
    answers and publishes its containers' ports (in a namespace of its own neither does), and stays
    cacheable, as every requires-docker test: its images are inputs of its key, and CI's runner
    closes every route of its test but to that Docker's networks and to loopback's local port range
    (.github/actions/setup-bazel/test-docker.sh), where svcinit's ports for its servers are.

    An owner tagged no-sandbox keeps it, and stays external whatever cacheable
    says, since its tests write outside the sandbox's writable paths. svcinit holds each port it
    assigned until the server binds it (bazel/patches' rules_itest-hold-service-ports.patch), so its
    servers on the host's loopback collide with no other test's. It is for a test whose servers
    are its own while it still builds or runs host programs from the checkout (a chain that builds
    a binary with the host's go, or runs the host's Claude Code under the runner's HOME): once
    those reads are declared inputs, the test drops no-sandbox and runs in the sandbox."""
    kept = without(tags, SANDBOX_EXITS + ["block-network"])
    if "no-sandbox" in tags:
        return kept + ([] if "external" in kept else ["external"]) + ["no-sandbox"]
    if _REQUIRES_DOCKER in tags:
        return kept + ["requires-network"]
    return kept + ["block-network"]
