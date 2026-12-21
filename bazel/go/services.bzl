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
# bazel/nats/BUILD.bazel defines from this list: as many as the daemon's test binaries run pool
# tests at once (-test.parallel=8, packages/daemon/internal/daemon's daemon_test).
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
    # nats-server 2.15.4 with no JetStream and no users, as CI's jobs run their NATS service for the
    # Bun suites that read LEGION_TEST_NATS_URL (bazel/nats/nats_server.sh): its client URL, and
    # its monitoring endpoint's base URL, the pair a test that reads one reads beside the other
    # (JOB_URLS). //bazel/nats:server_test and //bazel/bun:service_test check what a test that names
    # it sees.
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
    # servers at once: each test still holds one server alone, and eight run together, as
    # daemon_test and its group parts run them (-test.parallel=8).
    "nats_jetstream_pool": struct(
        label = "//bazel/nats:server_jetstream_pool",
        env = _nats_urls(NATS_JETSTREAM_POOL),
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

# The URLs of the servers a CI job runs, and the directory of its Postgres's test connection budget
# (testdb.TakeSlots), which every test that reads that server shares so that their slots bound it
# together. No configuration passes them to every test: the Go, shell and Bun macros add them to a
# test's env_inherit, every one for an external test (EXTERNAL_INHERIT) and those of its
# job_services for a service owner (job_service_inherit), so a test whose result may be reused
# reads no job's server.
JOB_URLS = [
    "BROKER_TEST_DATABASE_URL",
    "DISPATCH_TEST_DATABASE_URL",
    "DISPATCH_TEST_SLOTS_DIR",
    "LEGION_E2E_PG_DSN",
    "LEGION_TEST_NATS_MONITOR_URL",
    "LEGION_TEST_NATS_URL",
    "LEGION_TEST_PG_DSN",
]

# What an external test inherits from the job besides the variables it names: the job's server
# URLs, and the job's PATH, which holds every tool the job's steps installed. A test whose result
# may be reused takes neither: under --config=ci its PATH is one constant (.bazelrc), so it runs a
# declared tool's program only as that declared tool (bazel/tools/defs.bzl).
EXTERNAL_INHERIT = JOB_URLS + ["PATH"]

def with_job_urls(env_inherit, urls):
    """env_inherit, with each of urls it does not name added."""
    return list(env_inherit) + [key for key in urls if key not in env_inherit]

def job_service_urls(job_services):
    """The variables the services job_services names give a test, which an owner inherits from the job."""
    return [key for service in job_services for key in SERVICES[service].env]

def job_service_inherit(job_services):
    """What an owner of job_services inherits from the job: their URLs, and, since such an owner is
    external, the job's PATH (EXTERNAL_INHERIT)."""
    return job_service_urls(job_services) + (["PATH"] if job_services else [])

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

# The prefix of the tag that names each retained job service an owner's service_test reads
# (job_services), from which go_test_part gives a part the same job_services.
JOB_SERVICE_TAG = "job-service="

def service_test_tags(tags, job_services):
    """The tags of an owner's service_test: test_tags' tags of the target, less the sandbox exits,
    which the owner runs without.

    A sandbox exit says the target's tests read what no input of its key holds (the checkout, the
    host's tools), and linux-sandbox mounts the host's files read-only, so the owner's sandbox does
    not stop such a read: the external test_tags gave the target for it stays. An owner that reads
    no job's server runs under block-network, so its tests reach nothing but the servers it
    starts. One that also reads a job's server (job_services) needs requires-network to reach it,
    and that server's state is an input of no key, so it stays external: cacheable does not lift
    it. Such an owner also carries a JOB_SERVICE_TAG tag for each.

    One exception: an owner tagged no-sandbox keeps it, and stays external whatever cacheable
    says, since its tests write outside the sandbox's writable paths. svcinit holds each port it
    assigned until the server binds it (bazel/patches' rules_itest-hold-service-ports.patch), so its
    servers on the host's loopback collide with no other test's. It is for a test whose servers
    are its own while it still builds or runs host programs from the checkout (a chain that builds
    a binary with the host's go, or runs the host's Claude Code under the runner's HOME): once
    those reads are declared inputs, the test drops no-sandbox and runs in the sandbox."""
    kept = [tag for tag in without(tags, SANDBOX_EXITS + ["block-network"]) if not tag.startswith(JOB_SERVICE_TAG)]
    if "no-sandbox" in tags:
        kept = kept + ([] if "external" in kept else ["external"]) + ["no-sandbox"]
        return kept + ((["requires-network"] + [JOB_SERVICE_TAG + service for service in job_services]) if job_services else [])
    if job_services:
        return kept + ([] if "external" in kept else ["external"]) + ["requires-network"] + [JOB_SERVICE_TAG + service for service in job_services]
    return kept + ["block-network"]

def job_services_error(target, services, job_services):
    """The refusal of an invalid mixed-ownership declaration of target (the macro and its label,
    as service_env names it), or an empty string: job_services needs services of the target's own,
    and no service is both."""
    if not job_services:
        return ""
    if not services:
        return "%s: job_services requires non-empty services" % target
    for service in job_services:
        if service in services:
            return "%s: %s is in both services and job_services" % (target, service)
    return ""
