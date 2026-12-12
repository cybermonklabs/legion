"""The servers a test target may start before its tests, the variables each gives the test, and
the files it adds to the test's data for them.

Go, shell and Bun test macros read this table and wrap service owners in rules_itest's
service_test. Non-Go aliases select a service's exported URL names without changing Go's env.
"""

# The URL of a server of //bazel/postgres as CI's job services gave it: superuser postgres with
# password ci, on the port svcinit assigned the service (`$${<label>}`), with no TLS.
_POSTGRES_URL = "postgres://postgres:ci@127.0.0.1:$${@@%s}/postgres?sslmode=disable"

# The services a test may name: each one's itest_service, the variables it gives the test, the
# names the repository's tests already read for that server (docs/testing.md, "The server
# `LEGION_TEST_PG_DSN` names"), and the files it adds to the test's data for them.
SERVICES = {
    "nats": struct(
        label = "//bazel/nats:server",
        env = {
            "LEGION_TEST_NATS_URL": "nats://127.0.0.1:$${@@//bazel/nats:server.client}",
            "LEGION_TEST_NATS_MONITOR_URL": "http://127.0.0.1:$${@@//bazel/nats:server.monitor}",
        },
        data = [],
    ),
    "nats_core": struct(
        label = "//bazel/nats:server_core",
        env = {
            "LEGION_TEST_NATS_URL": "nats://127.0.0.1:$${@@//bazel/nats:server_core.client}",
            "LEGION_TEST_NATS_MONITOR_URL": "http://127.0.0.1:$${@@//bazel/nats:server_core.monitor}",
        },
        data = [],
    ),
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
# so no other test takes the port svcinit assigned, and its servers answer on its own loopback.
SANDBOX_EXITS = ["no-sandbox", "requires-network", "local"]

def without(tags, dropped):
    """tags, each once, less those of dropped."""
    kept = []
    for tag in tags:
        if tag not in dropped and tag not in kept:
            kept.append(tag)
    return kept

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

# Aliases export this one URL of each service. Naming any aliases for a service REPLACES that
# service's default exports, so a core NATS server can own LEGION_TEST_NATS_URL while a separate
# JetStream server exports only SKILL_SCENARIOS_NATS_URL. Go callers keep SERVICES' env unchanged.
NON_GO_SERVICE_ALIAS_SOURCES = {
    "nats": "LEGION_TEST_NATS_URL",
    "nats_core": "LEGION_TEST_NATS_URL",
    "postgres": "LEGION_TEST_PG_DSN",
    "postgres_pg_stat": "DISPATCH_PG_STAT_DATABASE_URL",
}

NON_GO_SCRUBBED_SERVICE_VARS = [
    "BROKER_TEST_DATABASE_URL",
    "DISPATCH_TEST_DATABASE_URL",
    "LEGION_TEST_PG_DSN",
    "DISPATCH_PG_STAT_DATABASE_URL",
    "DATABASE_URL",
    "LEGION_E2E_PG_DSN",
    "LEGION_TEST_NATS_URL",
    "LEGION_TEST_NATS_MONITOR_URL",
    "SKILL_SCENARIOS_POSTGRES_URL",
    "SKILL_SCENARIOS_NATS_URL",
    "TESTS3_ENDPOINT",
    "TESTS3_FILER",
    "TESTS3_LOG",
    "TESTS3_MASTER",
    "TESTS3_WEED",
]

def non_go_service_env_error(target, services, env, aliases = {}, env_inherit = []):
    """Return a declaration's refusal without exposing any caller URL's value."""
    if type(aliases) != "dict":
        return "%s: service_aliases must map environment variable names to services" % target
    for service in services:
        if service not in SERVICES:
            return "%s: unknown service %s; choose from %s" % (target, repr(service), ", ".join(sorted(SERVICES)))
    for key, service in aliases.items():
        if type(key) != "string" or not key or key[0] not in "_ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz" or any([c not in "_ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789" for c in key.elems()]):
            return "%s: service_aliases key %s is no environment variable name" % (target, repr(key))
        if service not in SERVICES:
            return "%s: service_aliases names unknown service %s" % (target, repr(service))
        if service not in services:
            return "%s: service_aliases names %s, which is not in services" % (target, service)
        if service not in NON_GO_SERVICE_ALIAS_SOURCES:
            return "%s: service %s has no single URL to alias" % (target, service)
        for other in services:
            if other != service and key in SERVICES[other].env:
                return "%s: service_aliases gives %s, which service %s owns" % (target, key, other)
    owners = {}
    for service in services:
        # Even an aliased service's original variables remain service-owned: a caller must not
        # smuggle a job server back in under a name the alias replaced.
        for key in SERVICES[service].env:
            if key in env:
                return "%s: env gives %s, which service %s owns" % (target, key, service)
        exported = [key for key, owner in aliases.items() if owner == service] or SERVICES[service].env.keys()
        for key in exported:
            if key in env:
                return "%s: env gives %s, which service %s owns" % (target, key, service)
            if key in owners:
                return "%s: services %s and %s both export %s; use service_aliases to select distinct URL names" % (target, owners[key], service, key)
            owners[key] = service
    for key in env_inherit:
        if key in NON_GO_SCRUBBED_SERVICE_VARS or key in owners:
            return "%s: env_inherit names %s, which would override an owned or scrubbed service variable" % (target, key)
    return ""

def non_go_service_env(target, services, env, aliases = {}, env_inherit = []):
    """Caller env plus owned URLs, with unowned job coordinates explicitly empty.

    Each aliased service exports only its aliases; services with no aliases export their usual
    env. Explicit caller env for unowned variables is kept. Inheritance cannot override scrubs.
    """
    error = non_go_service_env_error(target, services, env, aliases, env_inherit)
    if error:
        fail(error)
    given = {key: "" for key in NON_GO_SCRUBBED_SERVICE_VARS}
    given.update(env)
    for service in services:
        names = [key for key, owner in aliases.items() if owner == service]
        if names:
            value = SERVICES[service].env[NON_GO_SERVICE_ALIAS_SOURCES[service]]
            given.update({key: value for key in names})
        else:
            given.update(SERVICES[service].env)
    return given
