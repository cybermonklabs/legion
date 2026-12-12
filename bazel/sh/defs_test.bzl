"""Unit tests for non-Go service ownership, aliases, scrubbing and tag behavior."""

load("@bazel_skylib//lib:unittest.bzl", "TOOLCHAIN_TYPE", "asserts", "unittest")
load("//bazel/go:services.bzl", "NON_GO_SCRUBBED_SERVICE_VARS", "SERVICES", "non_go_service_env", "non_go_service_env_error", "service_env")
load("//bazel/tools:defs.bzl", "test_tags")

# Match the Go macro unit tests: Skylib's test rule has no data attribute, so put the pins in
# its runfiles through a private attribute and the DefaultInfo returned by _end.
_PIN_ATTRS = {"_bazel_pins": attr.label(default = Label("//:bazel_pins"))}
_PG = "postgres://postgres:ci@127.0.0.1:$${@@//bazel/postgres:server}/postgres?sslmode=disable"
_TAGS = ["no-sandbox", "requires-network", "local", "exclusive", "cpu:4", "external"]

# List the coordinates independently, so removing a scrub from the implementation fails a test.
_JOB_VARS = [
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

def _end(env):
    unittest.end(env)
    ctx = env.ctx
    script = ctx.actions.declare_file(ctx.label.name + ctx.toolchains[TOOLCHAIN_TYPE].unittest_toolchain_info.file_ext)
    return [DefaultInfo(executable = script, runfiles = ctx.runfiles(files = ctx.files._bazel_pins))]

def _aliases_impl(ctx):
    env = unittest.begin(ctx)
    original = dict(SERVICES["postgres"].env)
    caller = {"CUSTOM": "kept"}
    aliases = {"DATABASE_URL": "postgres", "LEGION_E2E_PG_DSN": "postgres"}
    given = non_go_service_env("//p:t", ["postgres"], caller, aliases)
    asserts.equals(env, _PG, given["DATABASE_URL"])
    asserts.equals(env, _PG, given["LEGION_E2E_PG_DSN"])
    asserts.equals(env, "kept", given["CUSTOM"])
    asserts.equals(env, {"CUSTOM": "kept"}, caller)
    asserts.equals(env, original, SERVICES["postgres"].env)
    asserts.equals(env, {
        "BROKER_TEST_DATABASE_URL": _PG,
        "DISPATCH_TEST_DATABASE_URL": _PG,
        "LEGION_TEST_PG_DSN": _PG,
    }, service_env("//p:go_test", ["postgres"], {}))
    for key in _JOB_VARS:
        if key not in aliases:
            asserts.equals(env, "", given[key], key)
    return _end(env)

aliases_test = unittest.make(_aliases_impl, attrs = _PIN_ATTRS)

def _dual_nats_impl(ctx):
    env = unittest.begin(ctx)
    services = ["nats_core", "nats", "postgres"]
    aliases = {
        "SKILL_SCENARIOS_NATS_URL": "nats",
        "SKILL_SCENARIOS_POSTGRES_URL": "postgres",
    }
    given = non_go_service_env("//packages/pi-legion:bun_test", services, {}, aliases)
    owned = {
        "LEGION_TEST_NATS_URL": "nats://127.0.0.1:$${@@//bazel/nats:server_core.client}",
        "LEGION_TEST_NATS_MONITOR_URL": "http://127.0.0.1:$${@@//bazel/nats:server_core.monitor}",
        "SKILL_SCENARIOS_NATS_URL": "nats://127.0.0.1:$${@@//bazel/nats:server.client}",
        "SKILL_SCENARIOS_POSTGRES_URL": _PG,
    }
    asserts.equals(env, {key: "" for key in _JOB_VARS} | owned, given)
    asserts.equals(env, given, non_go_service_env("//p:t", ["postgres", "nats", "nats_core"], {}, aliases))
    for key, value in owned.items():
        asserts.equals(env, value, given[key], key)
    asserts.true(env, "both export LEGION_TEST_NATS" in non_go_service_env_error("//p:t", ["nats_core", "nats"], {}))
    return _end(env)

dual_nats_test = unittest.make(_dual_nats_impl, attrs = _PIN_ATTRS)

def _scrubs_impl(ctx):
    env = unittest.begin(ctx)
    asserts.equals(env, sorted(_JOB_VARS), sorted(NON_GO_SCRUBBED_SERVICE_VARS))
    given = non_go_service_env("//p:t", ["nats"], {"DATABASE_URL": "caller-owned", "OTHER": "kept"})
    for key in _JOB_VARS:
        if key not in SERVICES["nats"].env and key != "DATABASE_URL":
            asserts.equals(env, "", given[key], key)
    asserts.equals(env, "caller-owned", given["DATABASE_URL"])
    asserts.equals(env, "kept", given["OTHER"])
    asserts.equals(env, {key: "" for key in _JOB_VARS}, non_go_service_env("//p:t", [], {}))
    return _end(env)

scrubs_test = unittest.make(_scrubs_impl, attrs = _PIN_ATTRS)

def _refuses_env_impl(ctx):
    env = unittest.begin(ctx)
    for service, key, aliases in [
        ("postgres", "LEGION_TEST_PG_DSN", {}),
        ("postgres", "DATABASE_URL", {"DATABASE_URL": "postgres"}),
        ("postgres", "BROKER_TEST_DATABASE_URL", {"DATABASE_URL": "postgres"}),
        ("nats", "LEGION_TEST_NATS_URL", {}),
    ]:
        for value in ["", "scheme://password-must-not-appear"]:
            error = non_go_service_env_error("//p:t", [service], {key: value}, aliases)
            asserts.true(env, "//p:t" in error and "env gives " + key in error, error)
            asserts.false(env, "password-must-not-appear" in error, error)
    for key in _JOB_VARS + ["CUSTOM_ALIAS"]:
        error = non_go_service_env_error("//p:t", ["postgres"], {}, {"CUSTOM_ALIAS": "postgres"}, [key])
        asserts.true(env, "env_inherit names " + key in error, error)
    asserts.equals(env, "", non_go_service_env_error("//p:t", ["postgres"], {}, {}, ["HOME"]))
    return _end(env)

refuses_env_test = unittest.make(_refuses_env_impl, attrs = _PIN_ATTRS)

def _refuses_aliases_impl(ctx):
    env = unittest.begin(ctx)
    for services, aliases, refusal in [
        (["unknown"], {}, "unknown service"),
        (["postgres"], {"DATABASE_URL": "unknown"}, "unknown service"),
        (["postgres"], {"NATS_URL": "nats"}, "not in services"),
        (["postgres"], {"not-a-variable": "postgres"}, "no environment variable name"),
        (["postgres"], [], "must map environment variable names"),
        (["seaweedfs"], {"S3_URL": "seaweedfs"}, "no single URL to alias"),
        (["postgres", "nats_core"], {"LEGION_TEST_NATS_URL": "postgres"}, "which service nats_core owns"),
    ]:
        error = non_go_service_env_error("//p:t", services, {}, aliases)
        asserts.true(env, "//p:t" in error and refusal in error, error)
    return _end(env)

refuses_aliases_test = unittest.make(_refuses_aliases_impl, attrs = _PIN_ATTRS)

def _tags_impl(ctx):
    env = unittest.begin(ctx)
    tags = _TAGS + ["bun-no-install"]
    asserts.equals(env, tags, test_tags(tags))
    asserts.equals(env, ["no-sandbox", "cpu:4", "external"], test_tags(["no-sandbox", "cpu:4"]))
    asserts.equals(env, ["requires-network", "external"], test_tags(["requires-network"]))
    return _end(env)

tags_test = unittest.make(_tags_impl, attrs = _PIN_ATTRS)

def defs_test_suite(name):
    unittest.suite(
        name,
        aliases_test,
        dual_nats_test,
        scrubs_test,
        refuses_env_test,
        refuses_aliases_test,
        tags_test,
    )
