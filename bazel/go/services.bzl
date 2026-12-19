"""The servers a test target may start before its tests, the variables each gives the test, and
the files it adds to the test's data for them.

Every test macro that takes `services` reads this one table: bazel/go/defs.bzl's go_test,
bazel/sh/defs.bzl's harness_test and deadline_test, and bazel/bun/defs.bzl's bun_test, which wrap
their test in a rules_itest service_test.
"""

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
# and its servers answer on its own loopback. An owner outside_sandbox keeps its exits
# (service_owner): dispatch_build_test's that prepares a build from git history, and a Go test
# whose subject is a container image it runs on the host's Docker, which no sandbox reaches. Where
# no linux-sandbox runs (processwrapper-sandbox, or such an owner), svcinit on Linux still holds
# each port it assigned until the server binds it (bazel/patches'
# rules_itest-hold-service-ports.patch), so no other test's bind of port 0 or connect() gets it.
SANDBOX_EXITS = ["no-sandbox", "requires-network", "local"]

def without(tags, dropped):
    """tags, each once, less those of dropped."""
    kept = []
    for tag in tags:
        if tag not in dropped and tag not in kept:
            kept.append(tag)
    return kept

# The URLs of the servers a CI job runs. Only the tests that docs/testing/running-tests-with-bazel.md
# ("The servers a test reads") names receive them (EXTERNAL_INHERIT, job_url_inherit), and the
# macros it names refuse one in a Go test target's env_inherit (job_url_refusal).
JOB_URLS = [
    "BROKER_TEST_DATABASE_URL",
    "DISPATCH_TEST_DATABASE_URL",
    "LEGION_E2E_PG_DSN",
    "LEGION_TEST_NATS_MONITOR_URL",
    "LEGION_TEST_NATS_URL",
    "LEGION_TEST_PG_DSN",
]

# What an external test that names no services inherits from the job besides the variables it
# names: the job's PATH, which holds every tool the job's steps installed, and, for a test that runs
# no Go test program, the job's server URLs (job_url_inherit). A test whose result may be reused
# takes neither: under --config=ci its PATH is one constant (.bazelrc), so it runs a declared tool's
# program only as that declared tool (bazel/tools/defs.bzl).
EXTERNAL_INHERIT = JOB_URLS + ["PATH"]

def with_job_urls(env_inherit, urls):
    """env_inherit, with each of urls it does not name added."""
    return list(env_inherit) + [key for key in urls if key not in env_inherit]

def job_url_refusal(target, env_inherit):
    """The refusal of the Go test target `target` (its macro and label) whose env_inherit names one
    of JOB_URLS, or an empty string (docs/testing/running-tests-with-bazel.md, "The servers a test
    reads")."""
    named = [key for key in JOB_URLS if key in env_inherit]
    if not named:
        return ""
    return "%s: env_inherit names %s, the URL of a server a CI job runs, which no Go test target reads (docs/testing/running-tests-with-bazel.md, \"The servers a test reads\")" % (target, ", ".join(named))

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

def service_test_tags(tags):
    """The tags of an owner's service_test: test_tags' tags of the target, less the sandbox exits,
    which the owner runs without, and block-network, so its tests reach nothing but the servers it
    starts.

    A sandbox exit says the target's tests read what no input of its key holds (the checkout, the
    host's tools), and linux-sandbox mounts the host's files read-only, so the owner's sandbox does
    not stop such a read: the external test_tags gave the target for it stays."""
    return without(tags, SANDBOX_EXITS + ["block-network"]) + ["block-network"]

# Why a service owner takes outside_sandbox or requires-docker, not both (service_owner, and
# bazel/sh/defs.bzl's docker_refusal, which the Go macros and service_runner_test run first).
OUTSIDE_SANDBOX_DOCKER = "outside_sandbox keeps a service owner outside the sandbox and external, and a requires-docker test runs in the sandbox on CI's closed test Docker, cached by its images, so a service owner takes outside_sandbox or requires-docker, not both"

def service_owner(target, tags, env_inherit, outside_sandbox):
    """The public tags and env_inherit of the service owner `target` (its macro and label), from
    test_tags' tags of the target and its own env_inherit.

    In the sandbox, the owner takes service_test_tags' tags and its own env_inherit. An owner
    outside_sandbox, whose tests read what no sandbox holds, keeps its tags as they are, its sandbox
    exits and external among them, and takes no block-network. As an external test does, it
    inherits the job's PATH; it inherits none of the job's server URLs, since it starts its own. An
    owner outside_sandbox that carries no sandbox exit is refused: it would run in the sandbox all
    the same. So is one tagged requires-docker (OUTSIDE_SANDBOX_DOCKER), and one whose external
    cacheable lifted: its result could be reused, though it inherits the job's PATH."""
    if not outside_sandbox:
        return struct(tags = service_test_tags(tags), env_inherit = env_inherit)
    if not [tag for tag in tags if tag in SANDBOX_EXITS]:
        fail("%s: outside_sandbox keeps a service owner's sandbox exits, and it carries none of %s" % (target, ", ".join(SANDBOX_EXITS)))
    if "requires-docker" in tags:
        fail("%s: %s" % (target, OUTSIDE_SANDBOX_DOCKER))
    if "external" not in tags:
        fail("%s: outside_sandbox keeps a service owner's external, which cacheable lifted: such an owner inherits the job's PATH, so no result of it may be reused" % target)
    return struct(tags = tags, env_inherit = with_job_urls(env_inherit, ["PATH"]))
