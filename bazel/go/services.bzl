"""The servers a test target may start before its tests, the variables each gives the test, and
the files it adds to the test's data for them.

Every test macro that takes `services` reads this one table: bazel/go/defs.bzl's go_test,
bazel/sh/defs.bzl's harness_test and deadline_test, and bazel/bun/defs.bzl's bun_test, which wrap
their test in a rules_itest service_test.

postgres_dispatch_disk is postgres_dispatch without its reservation of 2,048 MiB for a medium test,
so it keeps a medium test's files in the test's directory: name it for a medium test whose
databases can pass twice 2,048 MiB, as those of dispatch_full_margin_memory_test do.
clickhouse_migrated_in_memory uses //bazel/clickhouse:state_change_base: despite its name, its
store always lacks at least one migration.
"""

load("//bazel/seaweedfs:collection.bzl", "FILER_COLLECTION")

_POSTGRES_URL = "postgres://postgres:ci@127.0.0.1:$${@@%s}/postgres?sslmode=disable"
_POSTGRES17_URL = "postgres://dispatch_test:ci@127.0.0.1:$${@@//bazel/postgres:server17}/postgres?sslmode=disable"

NATS_JETSTREAM_POOL = ["server_jetstream_%d" % i for i in range(1, 9)]

def _nats_urls(servers):
    """The two variables the daemon's NATS fixture (packages/daemon/internal/testnats) reads for
    servers of //bazel/nats: their client URLs and their monitoring endpoints' base URLs, each list
    comma-separated in the same order."""
    return {
        "LEGION_TEST_NATS_MONITOR_URLS": ",".join(["http://127.0.0.1:$${@@//bazel/nats:%s.monitor}" % server for server in servers]),
        "LEGION_TEST_NATS_URLS": ",".join(["nats://127.0.0.1:$${@@//bazel/nats:%s.client}" % server for server in servers]),
    }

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
    "postgres17": struct(
        label = "//bazel/postgres:server17",
        env = {
            "BROKER_TEST_DATABASE_URL": _POSTGRES17_URL,
            "DISPATCH_TEST_DATABASE_URL": _POSTGRES17_URL,
            "LEGION_TEST_PG_DSN": _POSTGRES17_URL,
        },
        data = [],
    ),
    "postgres_dispatch": struct(
        label = "//bazel/postgres:server_dispatch",
        env = {
            "BROKER_TEST_DATABASE_URL": _POSTGRES_URL % "//bazel/postgres:server_dispatch",
            "DISPATCH_TEST_BAZEL_TEMPLATE": "1",
            "DISPATCH_TEST_DATABASE_URL": _POSTGRES_URL % "//bazel/postgres:server_dispatch",
            "LEGION_TEST_PG_DSN": _POSTGRES_URL % "//bazel/postgres:server_dispatch",
        },
        data = [],
    ),
    "postgres_dispatch_disk": struct(
        label = "//bazel/postgres:server_dispatch_disk",
        env = {
            "BROKER_TEST_DATABASE_URL": _POSTGRES_URL % "//bazel/postgres:server_dispatch_disk",
            "DISPATCH_TEST_BAZEL_TEMPLATE": "1",
            "DISPATCH_TEST_DATABASE_URL": _POSTGRES_URL % "//bazel/postgres:server_dispatch_disk",
            "LEGION_TEST_PG_DSN": _POSTGRES_URL % "//bazel/postgres:server_dispatch_disk",
        },
        data = [],
    ),
    "postgres_dispatch_cold_start": struct(
        label = "//bazel/postgres:server_dispatch_cold_start",
        env = {
            "BROKER_TEST_DATABASE_URL": _POSTGRES_URL % "//bazel/postgres:server_dispatch_cold_start",
            "DISPATCH_TEST_BAZEL_TEMPLATE": "1",
            "DISPATCH_TEST_COLD_START_TEMPLATES": "1",
            "DISPATCH_TEST_DATABASE_URL": _POSTGRES_URL % "//bazel/postgres:server_dispatch_cold_start",
            "LEGION_TEST_PG_DSN": _POSTGRES_URL % "//bazel/postgres:server_dispatch_cold_start",
        },
        data = [],
    ),
    "postgres_dispatch_client": struct(
        label = "//bazel/postgres:server_dispatch_client",
        env = {
            "LEGION_TEST_PG_DSN": _POSTGRES_URL % "//bazel/postgres:server_dispatch_client",
        },
        data = [],
    ),
    # postgres_dispatch's server with the API tests' speed corpora already written: its archive
    # holds each Snapshot Filled's template, which storetest finds and clones, and fills none.
    "postgres_speed_corpus": struct(
        label = "//bazel/postgres:server_speed_corpus",
        env = {
            "BROKER_TEST_DATABASE_URL": _POSTGRES_URL % "//bazel/postgres:server_speed_corpus",
            "DISPATCH_TEST_BAZEL_FILLED": "1",
            "DISPATCH_TEST_BAZEL_TEMPLATE": "1",
            "DISPATCH_TEST_DATABASE_URL": _POSTGRES_URL % "//bazel/postgres:server_speed_corpus",
            "LEGION_TEST_PG_DSN": _POSTGRES_URL % "//bazel/postgres:server_speed_corpus",
        },
        data = [],
    ),
    # postgres_dispatch's server with the search-at-a-cut corpora already written (searchcorpus):
    # storetest finds and clones each Snapshot Filled's template its archive holds, and fills none.
    "postgres_search_corpus": struct(
        label = "//bazel/postgres:server_search_corpus",
        env = {
            "BROKER_TEST_DATABASE_URL": _POSTGRES_URL % "//bazel/postgres:server_search_corpus",
            "DISPATCH_TEST_BAZEL_FILLED": "1",
            "DISPATCH_TEST_BAZEL_TEMPLATE": "1",
            "DISPATCH_TEST_DATABASE_URL": _POSTGRES_URL % "//bazel/postgres:server_search_corpus",
            "LEGION_TEST_PG_DSN": _POSTGRES_URL % "//bazel/postgres:server_search_corpus",
        },
        data = [],
    ),
    "postgres_nearest_corpus": struct(
        label = "//bazel/postgres:server_search_nearest_corpus",
        env = {
            "BROKER_TEST_DATABASE_URL": _POSTGRES_URL % "//bazel/postgres:server_search_nearest_corpus",
            "DISPATCH_TEST_BAZEL_FILLED": "1",
            "DISPATCH_TEST_BAZEL_TEMPLATE": "1",
            "DISPATCH_TEST_DATABASE_URL": _POSTGRES_URL % "//bazel/postgres:server_search_nearest_corpus",
            "LEGION_TEST_PG_DSN": _POSTGRES_URL % "//bazel/postgres:server_search_nearest_corpus",
        },
        data = [],
    ),
    "postgres_dispatch_search_at_cut": struct(
        label = "//bazel/postgres:server_dispatch_search_at_cut",
        env = {
            "BROKER_TEST_DATABASE_URL": _POSTGRES_URL % "//bazel/postgres:server_dispatch_search_at_cut",
            "DISPATCH_TEST_BAZEL_FILLED": "1",
            "DISPATCH_TEST_BAZEL_TEMPLATE": "1",
            "DISPATCH_TEST_DATABASE_URL": _POSTGRES_URL % "//bazel/postgres:server_dispatch_search_at_cut",
            "LEGION_TEST_PG_DSN": _POSTGRES_URL % "//bazel/postgres:server_dispatch_search_at_cut",
        },
        data = [],
    ),
    "postgres_autovacuum": struct(
        label = "//bazel/postgres:server_autovacuum",
        env = {
            "DISPATCH_TEST_BAZEL_TEMPLATE": "1",
            "DISPATCH_TEST_DATABASE_URL": _POSTGRES_URL % "//bazel/postgres:server_autovacuum",
        },
        data = [],
    ),
    "postgres_bun": struct(
        label = "//bazel/postgres:server_bun",
        env = {
            "BROKER_TEST_DATABASE_URL": _POSTGRES_URL % "//bazel/postgres:server_bun",
            "DISPATCH_TEST_DATABASE_URL": _POSTGRES_URL % "//bazel/postgres:server_bun",
            "LEGION_TEST_PG_DSN": _POSTGRES_URL % "//bazel/postgres:server_bun",
        },
        data = [],
    ),
    "postgres_large": struct(
        label = "//bazel/postgres:server_large",
        env = {
            "BROKER_TEST_DATABASE_URL": _POSTGRES_URL % "//bazel/postgres:server_large",
            "DISPATCH_TEST_DATABASE_URL": _POSTGRES_URL % "//bazel/postgres:server_large",
            "LEGION_TEST_PG_DSN": _POSTGRES_URL % "//bazel/postgres:server_large",
        },
        data = [],
    ),
    "postgres_commit_ts": struct(
        label = "//bazel/postgres:server_commit_ts",
        env = {
            "LEGION_TEST_PG_DSN": _POSTGRES_URL % "//bazel/postgres:server_commit_ts",
        },
        data = [],
    ),
    "nats": struct(
        label = "//bazel/nats:server",
        env = {
            "LEGION_TEST_NATS_MONITOR_URL": "http://127.0.0.1:$${@@//bazel/nats:server.monitor}",
            "LEGION_TEST_NATS_URL": "nats://127.0.0.1:$${@@//bazel/nats:server.client}",
        },
        data = [],
    ),
    "nats_jetstream": struct(
        label = "//bazel/nats:server_jetstream",
        env = _nats_urls(["server_jetstream"]),
        data = [],
    ),
    "nats_jetstream_pool": struct(
        label = "//bazel/nats:server_jetstream_pool",
        env = _nats_urls(NATS_JETSTREAM_POOL),
        data = [],
    ),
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
            "TELEMETRY_REPLICA_HTTP_2": "http://127.0.0.1:$${@@//bazel/clickhouse:replica_2.http}",
            "TELEMETRY_REPLICA_NATIVE_1": "127.0.0.1:$${@@//bazel/clickhouse:replica_1.native}",
            "TELEMETRY_REPLICA_NATIVE_2": "127.0.0.1:$${@@//bazel/clickhouse:replica_2.native}",
        },
        data = [],
    ),
    "clickhouse_replicas_first_migrated": struct(
        label = "//bazel/clickhouse:replicas_first_migrated",
        env = {
            "TELEMETRY_CLICKHOUSE_STATE": "migrated",
            "TELEMETRY_REPLICA_HTTP_1": "http://127.0.0.1:$${@@//bazel/clickhouse:replica_1_migrated.http}",
            "TELEMETRY_REPLICA_HTTP_2": "http://127.0.0.1:$${@@//bazel/clickhouse:replica_2.http}",
            "TELEMETRY_REPLICA_NATIVE_1": "127.0.0.1:$${@@//bazel/clickhouse:replica_1_migrated.native}",
            "TELEMETRY_REPLICA_NATIVE_2": "127.0.0.1:$${@@//bazel/clickhouse:replica_2.native}",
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
            "TELEMETRY_CLICKHOUSE_STATE": "migrated",
            "TELEMETRY_CLICKHOUSE_URL": "http://127.0.0.1:$${@@//bazel/clickhouse:server_claims.http}",
        },
        data = [],
    ),
    "clickhouse_migrated": struct(
        label = "//bazel/clickhouse:server_migrated",
        env = {
            "TELEMETRY_CLICKHOUSE_NATIVE": "127.0.0.1:$${@@//bazel/clickhouse:server_migrated.native}",
            "TELEMETRY_CLICKHOUSE_STATE": "migrated",
            "TELEMETRY_CLICKHOUSE_URL": "http://127.0.0.1:$${@@//bazel/clickhouse:server_migrated.http}",
        },
        data = [],
    ),
    "clickhouse_migrated_in_memory": struct(
        label = "//bazel/clickhouse:server_migrated_in_memory",
        env = {
            "TELEMETRY_CLICKHOUSE_NATIVE": "127.0.0.1:$${@@//bazel/clickhouse:server_migrated_in_memory.native}",
            "TELEMETRY_CLICKHOUSE_STATE": "migrated",
            "TELEMETRY_CLICKHOUSE_URL": "http://127.0.0.1:$${@@//bazel/clickhouse:server_migrated_in_memory.http}",
        },
        data = [],
    ),
    "clickhouse_volume_migrated": struct(
        label = "//bazel/clickhouse:server_volume_migrated",
        env = {
            "TELEMETRY_CLICKHOUSE_NATIVE": "127.0.0.1:$${@@//bazel/clickhouse:server_volume_migrated.native}",
            "TELEMETRY_CLICKHOUSE_STATE": "migrated",
            "TELEMETRY_CLICKHOUSE_URL": "http://127.0.0.1:$${@@//bazel/clickhouse:server_volume_migrated.http}",
        },
        data = [],
    ),
    "clickhouse_volume_timeline": struct(
        label = "//bazel/clickhouse:server_volume_timeline",
        env = {
            "TELEMETRY_CLICKHOUSE_BACKUP_RUNFILE": "$(rlocationpath //bazel/clickhouse:state_migrated)",
            "TELEMETRY_CLICKHOUSE_NATIVE": "127.0.0.1:$${@@//bazel/clickhouse:server_volume_timeline.native}",
            "TELEMETRY_CLICKHOUSE_STATE": "migrated",
            "TELEMETRY_CLICKHOUSE_URL": "http://127.0.0.1:$${@@//bazel/clickhouse:server_volume_timeline.http}",
        },
        data = ["//bazel/clickhouse:state_migrated"],
    ),
    "clickhouse_volume_timeline_held": struct(
        label = "//bazel/clickhouse:server_volume_timeline_held",
        env = {
            "TELEMETRY_CLICKHOUSE_BACKUP_RUNFILE": "$(rlocationpath //bazel/clickhouse:state_migrated)",
            "TELEMETRY_CLICKHOUSE_HOLDS_VIEWS": "1",
            "TELEMETRY_CLICKHOUSE_NATIVE": "127.0.0.1:$${@@//bazel/clickhouse:server_volume_timeline_held.native}",
            "TELEMETRY_CLICKHOUSE_STATE": "migrated",
            "TELEMETRY_CLICKHOUSE_URL": "http://127.0.0.1:$${@@//bazel/clickhouse:server_volume_timeline_held.http}",
        },
        data = ["//bazel/clickhouse:state_migrated"],
    ),
    "clickhouse_ci_wait_volume": struct(
        label = "//bazel/clickhouse:server_volume_ci_wait_volume",
        env = {
            "TELEMETRY_CLICKHOUSE_NATIVE": "127.0.0.1:$${@@//bazel/clickhouse:server_volume_ci_wait_volume.native}",
            "TELEMETRY_CLICKHOUSE_STATE": "migrated, CI volume filled",
            "TELEMETRY_CLICKHOUSE_URL": "http://127.0.0.1:$${@@//bazel/clickhouse:server_volume_ci_wait_volume.http}",
        },
        data = [],
    ),
    "clickhouse_github_use_volume": struct(
        label = "//bazel/clickhouse:server_volume_github_use",
        env = {
            "TELEMETRY_CLICKHOUSE_NATIVE": "127.0.0.1:$${@@//bazel/clickhouse:server_volume_github_use.native}",
            "TELEMETRY_CLICKHOUSE_STATE": "migrated, GitHub-use volume filled",
            "TELEMETRY_CLICKHOUSE_URL": "http://127.0.0.1:$${@@//bazel/clickhouse:server_volume_github_use.http}",
        },
        data = [],
    ),
    "clickhouse_before_starting_state": struct(
        label = "//bazel/clickhouse:server_before_starting_state",
        env = {
            "TELEMETRY_CLICKHOUSE_NATIVE": "127.0.0.1:$${@@//bazel/clickhouse:server_before_starting_state.native}",
            "TELEMETRY_CLICKHOUSE_STATE": "before 20261224013000",
            "TELEMETRY_CLICKHOUSE_URL": "http://127.0.0.1:$${@@//bazel/clickhouse:server_before_starting_state.http}",
        },
        data = [],
    ),
    "clickhouse_before_public_views_events_quota": struct(
        label = "//bazel/clickhouse:server_before_public_views_events_quota",
        env = {
            "TELEMETRY_CLICKHOUSE_NATIVE": "127.0.0.1:$${@@//bazel/clickhouse:server_before_public_views_events_quota.native}",
            "TELEMETRY_CLICKHOUSE_STATE": "before 20261230113000",
            "TELEMETRY_CLICKHOUSE_URL": "http://127.0.0.1:$${@@//bazel/clickhouse:server_before_public_views_events_quota.http}",
        },
        data = [],
    ),
    "clickhouse_before_unknown_intervals": struct(
        label = "//bazel/clickhouse:server_before_unknown_intervals",
        env = {
            "TELEMETRY_CLICKHOUSE_NATIVE": "127.0.0.1:$${@@//bazel/clickhouse:server_before_unknown_intervals.native}",
            "TELEMETRY_CLICKHOUSE_STATE": "before 20261222150227",
            "TELEMETRY_CLICKHOUSE_URL": "http://127.0.0.1:$${@@//bazel/clickhouse:server_before_unknown_intervals.http}",
        },
        data = [],
    ),
    "clickhouse_volume_before_check_attempts": struct(
        label = "//bazel/clickhouse:server_volume_before_check_attempts",
        env = {
            "TELEMETRY_CLICKHOUSE_NATIVE": "127.0.0.1:$${@@//bazel/clickhouse:server_volume_before_check_attempts.native}",
            "TELEMETRY_CLICKHOUSE_STATE": "before 20261222150341",
            "TELEMETRY_CLICKHOUSE_URL": "http://127.0.0.1:$${@@//bazel/clickhouse:server_volume_before_check_attempts.http}",
        },
        data = [],
    ),
    "clickhouse_before_phase_session_end": struct(
        label = "//bazel/clickhouse:server_before_phase_session_end",
        env = {
            "TELEMETRY_CLICKHOUSE_NATIVE": "127.0.0.1:$${@@//bazel/clickhouse:server_before_phase_session_end.native}",
            "TELEMETRY_CLICKHOUSE_STATE": "before 20261227063300",
            "TELEMETRY_CLICKHOUSE_URL": "http://127.0.0.1:$${@@//bazel/clickhouse:server_before_phase_session_end.http}",
        },
        data = [],
    ),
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
    "moto": struct(
        label = "//bazel/moto:server",
        env = {"AGENT_SECRETS_MOTO_URL": "http://127.0.0.1:$${@@//bazel/moto:server}"},
        data = [],
    ),
}

SANDBOX_EXITS = ["no-sandbox", "requires-network", "local"]

_REQUIRES_DOCKER = "requires-docker"

def without(tags, dropped):
    """tags, each once, less those of dropped."""
    kept = []
    for tag in tags:
        if tag not in dropped and tag not in kept:
            kept.append(tag)
    return kept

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

def go_program_inherit(target, env_inherit):
    """Refuse explicit job service inputs for Go steps that do not inherit them."""
    for key in env_inherit:
        if key in JOB_URLS:
            fail("%s: env_inherit names %s; use services for a Go test that needs a server" % (target, key))
    return env_inherit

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
    (bazel/tools/test-docker.sh), where svcinit's ports for its servers are.

    An owner tagged no-sandbox keeps it, and stays external whatever cacheable
    says, since its tests write outside the sandbox's writable paths. On Linux, svcinit keeps its
    assigned ports reserved until it exits (bazel/patches/rules_itest-hold-service-ports.patch).
    This tag is for a test that starts its own servers and needs access to the checkout or
    another path outside its sandbox. The test declares the managed programs that it runs.
    Once its files are declared inputs and its writes fit the sandbox, it drops no-sandbox."""
    kept = without(tags, SANDBOX_EXITS + ["block-network"])
    if "no-sandbox" in tags:
        return kept + ([] if "external" in kept else ["external"]) + ["no-sandbox"]
    if _REQUIRES_DOCKER in tags:
        return kept + ["requires-network"]
    return kept + ["block-network"]
