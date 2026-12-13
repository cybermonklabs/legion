"""Unit tests of defs.bzl's no_services_env and part_services.

no_services_env holds the rules of a go_test tagged no-test-services: it names no services, its env
gives each service URL variable empty (a test's env overrides --test_env, so the job's URL .bazelrc
passes reaches none of its tests), and a URL its caller gives it is refused, while one go_test_part
copied from its `of` is dropped.

part_services is the services a go_test_part starts: those it names, [] among them, whatever its
`of` starts; none, where it is tagged no-test-services and names none; else `of`'s. A part tagged
no-test-services that names a service keeps it, and no_services_env refuses it."""

load("@bazel_skylib//lib:unittest.bzl", "TOOLCHAIN_TYPE", "asserts", "unittest")
load(":defs.bzl", "job_services_error", "no_services_env", "part_services", "service_test_tags")

# //:bazel_pins, which every test target holds in its runfiles: unittest.make's rule has no data
# attribute, so each rule takes the pins as an attribute of its own and _end puts them in its
# runfiles.
_PIN_ATTRS = {"_bazel_pins": attr.label(default = Label("//:bazel_pins"))}

def _end(env):
    """unittest.end, with //:bazel_pins in the test's runfiles.

    Skylib's end writes the test's script to <name><file_ext of its toolchain> and returns a
    DefaultInfo of that executable alone, and a DefaultInfo built in Starlark does not give its
    executable back: so this declares the same file again and returns it with the pins.
    """
    unittest.end(env)
    ctx = env.ctx
    script = ctx.actions.declare_file(ctx.label.name + ctx.toolchains[TOOLCHAIN_TYPE].unittest_toolchain_info.file_ext)
    return [DefaultInfo(executable = script, runfiles = ctx.runfiles(files = ctx.files._bazel_pins))]

# The variables of bazel/go/services.bzl's services and the two NATS URLs a CI job runs, written
# out here so a service added there without a test of its variable fails the first case.
_URLS = [
    "BROKER_TEST_DATABASE_URL",
    "DISPATCH_PG_STAT_DATABASE_URL",
    "DISPATCH_TEST_DATABASE_URL",
    "LEGION_TEST_NATS_MONITOR_URL",
    "LEGION_TEST_NATS_URL",
    "LEGION_TEST_PG_DSN",
    "TESTS3_ENDPOINT",
    "TESTS3_FILER",
    "TESTS3_LOG",
    "TESTS3_MASTER",
    "TESTS3_WEED",
]
_EMPTY = {url: "" for url in _URLS}

def _empty_urls_impl(ctx):
    env = unittest.begin(ctx)
    given = no_services_env("//p:t", [], {"GOPROXY": "off"}, ["HOME"])
    asserts.equals(env, "", given.error)
    asserts.equals(env, {"GOPROXY": "off"} | _EMPTY, given.env)
    asserts.equals(env, ["HOME"], given.env_inherit)
    return _end(env)

empty_urls_test = unittest.make(_empty_urls_impl, attrs = _PIN_ATTRS)

def _accepts_an_empty_url_impl(ctx):
    env = unittest.begin(ctx)
    given = no_services_env("//p:t", [], {"LEGION_TEST_PG_DSN": ""}, [])
    asserts.equals(env, "", given.error)
    asserts.equals(env, _EMPTY, given.env)
    return _end(env)

accepts_an_empty_url_test = unittest.make(_accepts_an_empty_url_impl, attrs = _PIN_ATTRS)

def _drops_inherited_urls_impl(ctx):
    env = unittest.begin(ctx)
    given = no_services_env(
        "//p:t",
        [],
        {"LEGION_TEST_PG_DSN": "postgres://job", "QUINT": "1"},
        ["DISPATCH_TEST_DATABASE_URL", "HOME"],
        inherited = ["env", "env_inherit"],
    )
    asserts.equals(env, "", given.error)
    asserts.equals(env, {"QUINT": "1"} | _EMPTY, given.env)
    asserts.equals(env, ["HOME"], given.env_inherit)
    return _end(env)

drops_inherited_urls_test = unittest.make(_drops_inherited_urls_impl, attrs = _PIN_ATTRS)

def _refuses_services_impl(ctx):
    env = unittest.begin(ctx)
    given = no_services_env("//p:t", ["postgres"], {}, [])
    asserts.true(env, "tagged no-test-services" in given.error and "services names postgres" in given.error, given.error)
    return _end(env)

refuses_services_test = unittest.make(_refuses_services_impl, attrs = _PIN_ATTRS)

def _refuses_a_url_impl(ctx):
    env = unittest.begin(ctx)
    given = no_services_env("//p:t", [], {"DISPATCH_TEST_DATABASE_URL": "postgres://job"}, [])
    asserts.true(env, "env gives DISPATCH_TEST_DATABASE_URL a value" in given.error, given.error)
    asserts.false(env, "postgres:" in given.error, "the refusal names the URL's value: " + given.error.replace("postgres:", "<scheme>"))
    return _end(env)

refuses_a_url_test = unittest.make(_refuses_a_url_impl, attrs = _PIN_ATTRS)

def _refuses_an_inherited_url_impl(ctx):
    env = unittest.begin(ctx)
    given = no_services_env("//p:t", [], {}, ["BROKER_TEST_DATABASE_URL"])
    asserts.true(env, "env_inherit names BROKER_TEST_DATABASE_URL" in given.error, given.error)
    return _end(env)

refuses_an_inherited_url_test = unittest.make(_refuses_an_inherited_url_impl, attrs = _PIN_ATTRS)

def _refuses_a_nats_url_impl(ctx):
    env = unittest.begin(ctx)
    given = no_services_env("//p:t", [], {"LEGION_TEST_NATS_URL": "nats://job"}, [])
    asserts.true(env, "env gives LEGION_TEST_NATS_URL a value" in given.error, given.error)
    asserts.false(env, "nats:" in given.error, "the refusal names the URL's value: " + given.error.replace("nats:", "<scheme>"))
    given = no_services_env("//p:t", [], {}, ["LEGION_TEST_NATS_MONITOR_URL"])
    asserts.true(env, "env_inherit names LEGION_TEST_NATS_MONITOR_URL" in given.error, given.error)
    return _end(env)

refuses_a_nats_url_test = unittest.make(_refuses_a_nats_url_impl, attrs = _PIN_ATTRS)

def _waiting_part_of_an_owning_base_impl(ctx):
    """A part that names services = [] of a base with services starts no service."""
    env = unittest.begin(ctx)
    asserts.equals(env, [], part_services([], [], ["postgres"]))
    asserts.equals(env, [], part_services([], ["exclusive"], ["postgres", "postgres_pg_stat"]))
    return _end(env)

waiting_part_of_an_owning_base_test = unittest.make(_waiting_part_of_an_owning_base_impl, attrs = _PIN_ATTRS)

def _moved_part_of_a_waiting_base_impl(ctx):
    """A part that names its services starts them: of a base with none, which makes go_test wrap
    it in a service_test, and of a base with others, in place of the base's."""
    env = unittest.begin(ctx)
    asserts.equals(env, ["postgres"], part_services(["postgres"], [], []))
    asserts.equals(env, ["postgres"], part_services(["postgres"], ["exclusive"], ["postgres", "postgres_pg_stat"]))
    asserts.equals(env, ["postgres_pg_stat"], part_services(["postgres_pg_stat"], [], ["postgres"]))
    return _end(env)

moved_part_of_a_waiting_base_test = unittest.make(_moved_part_of_a_waiting_base_impl, attrs = _PIN_ATTRS)

def _part_inherits_its_bases_services_impl(ctx):
    """A part that names no services and is not tagged no-test-services starts its base's."""
    env = unittest.begin(ctx)
    asserts.equals(env, ["postgres"], part_services(None, [], ["postgres"]))
    asserts.equals(env, ["postgres", "postgres_pg_stat"], part_services(None, ["exclusive"], ["postgres", "postgres_pg_stat"]))
    asserts.equals(env, [], part_services(None, ["exclusive"], []))
    return _end(env)

part_inherits_its_bases_services_test = unittest.make(_part_inherits_its_bases_services_impl, attrs = _PIN_ATTRS)

def _no_service_part_inherits_none_impl(ctx):
    """A part tagged no-test-services that names none starts none of its base's services."""
    env = unittest.begin(ctx)
    asserts.equals(env, [], part_services(None, ["no-test-services"], ["postgres"]))
    asserts.equals(env, [], part_services([], ["exclusive", "no-test-services"], ["postgres", "postgres_pg_stat"]))
    return _end(env)

no_service_part_inherits_none_test = unittest.make(_no_service_part_inherits_none_impl, attrs = _PIN_ATTRS)

def _no_service_part_naming_services_is_refused_impl(ctx):
    """A part tagged no-test-services that names a service keeps it, and no_services_env, which
    go_test runs on every target with the tag, refuses it."""
    env = unittest.begin(ctx)
    services = part_services(["postgres_pg_stat"], ["no-test-services"], ["postgres"])
    asserts.equals(env, ["postgres_pg_stat"], services)
    given = no_services_env("//p:t", services, {}, [])
    asserts.true(env, "tagged no-test-services" in given.error and "services names postgres_pg_stat" in given.error, given.error)
    return _end(env)

no_service_part_naming_services_is_refused_test = unittest.make(_no_service_part_naming_services_is_refused_impl, attrs = _PIN_ATTRS)

def _owner_tags_impl(ctx):
    env = unittest.begin(ctx)
    asserts.equals(env, ["exclusive", "block-network"], service_test_tags(
        ["no-sandbox", "local", "requires-network", "block-network", "exclusive"],
        [],
    ))
    return _end(env)

owner_tags_test = unittest.make(_owner_tags_impl, attrs = _PIN_ATTRS)

def _retained_tags_impl(ctx):
    env = unittest.begin(ctx)
    asserts.equals(env, ["exclusive"], service_test_tags(
        ["no-sandbox", "local", "requires-network", "block-network", "exclusive"],
        ["postgres"],
    ))
    return _end(env)

retained_tags_test = unittest.make(_retained_tags_impl, attrs = _PIN_ATTRS)

def _refuses_job_services_impl(ctx):
    env = unittest.begin(ctx)
    for services, job_services, tags, refusal in [
        ([], ["postgres"], [], "requires non-empty services"),
        (["postgres"], ["postgres"], [], "in both services and job_services"),
        (["seaweedfs"], ["postgres"], ["no-test-services"], "incompatible with no-test-services"),
    ]:
        error = job_services_error("//p:t", services, job_services, tags)
        asserts.true(env, "//p:t" in error and refusal in error, error)
    return _end(env)

refuses_job_services_test = unittest.make(_refuses_job_services_impl, attrs = _PIN_ATTRS)

def _accepts_job_services_impl(ctx):
    env = unittest.begin(ctx)
    asserts.equals(env, "", job_services_error("//p:t", ["seaweedfs"], ["postgres"], []))
    asserts.equals(env, "", job_services_error("//p:t", [], [], ["no-test-services"]))
    return _end(env)

accepts_job_services_test = unittest.make(_accepts_job_services_impl, attrs = _PIN_ATTRS)

def defs_test_suite(name):
    unittest.suite(
        name,
        empty_urls_test,
        accepts_an_empty_url_test,
        drops_inherited_urls_test,
        refuses_services_test,
        refuses_a_url_test,
        refuses_an_inherited_url_test,
        refuses_a_nats_url_test,
        waiting_part_of_an_owning_base_test,
        moved_part_of_a_waiting_base_test,
        part_inherits_its_bases_services_test,
        no_service_part_inherits_none_test,
        no_service_part_naming_services_is_refused_test,
        owner_tags_test,
        retained_tags_test,
        refuses_job_services_test,
        accepts_job_services_test,
    )
