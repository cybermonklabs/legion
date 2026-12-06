"""Unit tests of defs.bzl's no_services_env, the rules of a go_test tagged no-test-services: it names
no services, its env gives each service URL variable empty (a test's env overrides --test_env, so
the job's URL .bazelrc passes reaches none of its tests), and a URL its caller gives it is refused,
while one go_test_part copied from its `of` is dropped."""

load("@bazel_skylib//lib:unittest.bzl", "TOOLCHAIN_TYPE", "asserts", "unittest")
load(":defs.bzl", "no_services_env")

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
    )
