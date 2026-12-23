"""Exercise the public Go wrapper with real tools, checkers and services."""

load("@bazel_skylib//lib:unittest.bzl", "asserts", "unittest")
load("//bazel/go:defs.bzl", "go_test", "go_test_part", "shared_deadline_refusal")
load("//bazel/go:services.bzl", "external_job_env_inherit", "service_test_tags")
load("//bazel/images:tags.bzl", "IMAGE_TAGS")
load("//bazel/sh:defs.bzl", "docker_refusal", "job_url_inherit", "test_tags")

_DOCKER_IMAGE = "//bazel/images:ci_busybox"
_LINUX = ["@platforms//os:linux"]
_USER_ENV = {"WRAPPER_USER_ENV": "kept"}

def _run(test):
    return ["-test.run", "^%s$$" % test]

def _exit_policy_test_impl(ctx):
    env = unittest.begin(ctx)
    for tags, cacheable, expected in [
        ([], False, []),
        (["no-sandbox"], False, ["external", "no-sandbox"]),
        (["no-sandbox"], True, ["no-sandbox"]),
        (["local"], True, ["local"]),
        (["external"], True, ["external"]),
        (["requires-network"], True, ["external", "requires-network"]),
    ]:
        asserts.equals(env, expected, sorted(test_tags(tags, cacheable = cacheable)), "execution policy for %r, cacheable=%r" % (tags, cacheable))
    for tags, expected in [
        ([], ["block-network"]),
        (["external", "requires-network"], ["block-network", "external"]),
        (["no-sandbox", "requires-network"], ["external", "no-sandbox"]),
    ]:
        asserts.equals(env, expected, sorted(service_test_tags(tags)), "service execution policy for %r" % tags)
    asserts.false(env, "LEGION_TEST_PG_DSN" in job_url_inherit([], []))
    asserts.true(env, "LEGION_TEST_PG_DSN" in job_url_inherit([], ["external"]))
    inherited = external_job_env_inherit(
        ["USER_INPUT", "LEGION_TEST_NATS_MONITOR_URL", "LEGION_TEST_PG_DSN"],
        {"LEGION_TEST_NATS_URL": "fixture", "LEGION_TEST_NATS_MONITOR_URL": ""},
    )
    asserts.false(env, "LEGION_TEST_NATS_URL" in inherited)
    asserts.false(env, "LEGION_TEST_NATS_MONITOR_URL" in inherited)
    asserts.equals(env, ["LEGION_TEST_PG_DSN"], [key for key in inherited if key == "LEGION_TEST_PG_DSN"])
    asserts.true(env, "BROKER_TEST_DATABASE_URL" in inherited)
    asserts.true(env, "USER_INPUT" in inherited)
    return unittest.end(env)

# Every test target holds //:bazel_pins (.bazelversion), so a new Bazel runs it again; a unittest
# rule has no data, so the pins come through an attribute.
_PINS = {"pins": attr.label_list(default = ["//:bazel_pins"], allow_files = True)}

_exit_policy_test = unittest.make(_exit_policy_test_impl, attrs = _PINS)

def _declaration_test_impl(ctx):
    env = unittest.begin(ctx)
    for tags, images, variables, accepted in [
        (["requires-docker"], [_DOCKER_IMAGE], {}, True),
        ([], [_DOCKER_IMAGE], {}, False),
        (["requires-docker"], [], {}, False),
        (["requires-docker", "block-network"], [_DOCKER_IMAGE], {}, False),
        (["requires-docker", "local"], [_DOCKER_IMAGE], {}, False),
        (["requires-docker", "no-sandbox"], [_DOCKER_IMAGE], {}, False),
        (["requires-docker"], ["//missing:loader"], {}, False),
        (["requires-docker"], [_DOCKER_IMAGE], {"IMAGE": IMAGE_TAGS[_DOCKER_IMAGE]}, True),
        (["requires-docker"], [_DOCKER_IMAGE], {"IMAGE": IMAGE_TAGS["//bazel/images:ci_nats_2_10"]}, False),
    ]:
        asserts.equals(env, accepted, not docker_refusal(tags, images, variables), "Docker declaration %r %r %r" % (tags, images, variables))
    for tags, deadline, accepted in [
        ([], None, False),
        ([], 65, True),
        (["deadline:65"], None, True),
        (["deadline:65"], 0, False),
    ]:
        asserts.equals(env, accepted, not shared_deadline_refusal("base", {"tags": tags}, deadline), "shared deadline %r %r" % (tags, deadline))
    return unittest.end(env)

_declaration_test = unittest.make(_declaration_test_impl, attrs = _PINS)

def wrapper_contract_tests():
    _exit_policy_test(name = "exit_policy_test", size = "small")
    _declaration_test(name = "declaration_test", size = "small")
    go_test(
        name = "pipeline_test",
        size = "medium",
        srcs = ["pipeline_test.go"],
        args = _run("TestTools"),
        check = ":check",
        deadline = 65,
        env = _USER_ENV,
        env_inherit = ["WRAPPER_TEST_INHERITED"],
        target_compatible_with = _LINUX,
        tools = ["go"],
        visibility = ["//visibility:public"],
        case_caps = "//bazel/casecap/fragments:bazel/go/testdata/wrapped/pipeline_test.tsv",
    )
    go_test_part(name = "part_test", of = "pipeline_test", args = _run("TestNoTools"), case_caps = "//bazel/casecap/fragments:bazel/go/testdata/wrapped/part_test.tsv")
    go_test_part(name = "part_tools_test", of = "pipeline_test", args = _run("TestTools"), check = ":check", tools = ["go"], case_caps = "//bazel/casecap/fragments:bazel/go/testdata/wrapped/part_tools_test.tsv")
    go_test_part(name = "full_deadline_test", of = "pipeline_test", size = "large", args = _run("TestFullDeadline"), deadline = 480, case_caps = "//bazel/casecap/fragments:bazel/go/testdata/wrapped/full_deadline_test.tsv")
    go_test_part(name = "no_deadline_part_test", of = "pipeline_test", args = _run("TestNoDeadline"), deadline = 0, case_caps = "//bazel/casecap/fragments:bazel/go/testdata/wrapped/no_deadline_part_test.tsv")
    go_test(name = "plain_test", size = "small", srcs = ["pipeline_test.go"], args = _run("TestNoDeadline"), env = _USER_ENV)
    go_test(name = "no_deadline_test", size = "small", srcs = ["pipeline_test.go"], args = _run("TestTools"), check = ":check", env = _USER_ENV, target_compatible_with = _LINUX, tools = ["go"])

    for name, deadline in [("fixed_plain_test", None), ("fixed_wrapped_test", 65)]:
        go_test(
            name = name,
            size = "small" if deadline == None else "medium",
            srcs = ["pipeline_test.go"],
            args = _run("TestFixedServiceVariables"),
            deadline = deadline,
            env = {"LEGION_TEST_NATS_URL": "private-fixture", "LEGION_TEST_NATS_MONITOR_URL": ""},
            case_caps = {"fixed_wrapped_test": "//bazel/casecap/fragments:bazel/go/testdata/wrapped/fixed_wrapped_test.tsv"}.get(name),
        )
    go_test_part(name = "fixed_part_test", of = "fixed_wrapped_test", args = _run("TestFixedServiceVariables"), case_caps = "//bazel/casecap/fragments:bazel/go/testdata/wrapped/fixed_part_test.tsv")

    go_test(
        name = "service_pipeline_test",
        size = "medium",
        srcs = ["pipeline_test.go"],
        args = _run("TestServicesTools"),
        check = ":check",
        deadline = 65,
        env = _USER_ENV,
        services = ["postgres"],
        target_compatible_with = _LINUX,
        tools = ["go"],
        case_caps = "//bazel/casecap/fragments:bazel/go/testdata/wrapped/service_pipeline_test.tsv",
    )
    go_test_part(name = "service_part_test", of = "service_pipeline_test", args = _run("TestServicesTools"), check = ":check", tools = ["go"], case_caps = "//bazel/casecap/fragments:bazel/go/testdata/wrapped/service_part_test.tsv")
    go_test_part(name = "no_service_part_test", of = "service_pipeline_test", args = _run("TestNoServices"), tags = ["no-test-services"], case_caps = "//bazel/casecap/fragments:bazel/go/testdata/wrapped/no_service_part_test.tsv")
    go_test(
        name = "tagged_service_test",
        size = "medium",
        srcs = ["pipeline_test.go", "service_tagged_test.go"],
        check = ":check",
        deadline = 65,
        env = _USER_ENV,
        services = ["postgres"],
        tagged = "service_fixture",
        target_compatible_with = _LINUX,
        tools = ["go"],
        case_caps = "//bazel/casecap/fragments:bazel/go/testdata/wrapped/tagged_service_test.tsv",
    )
    _memory_cap_tests()
    _docker_tests()
    _shared_tests()

def _memory_cap_tests():
    for name, services in [("capped_test", []), ("capped_service_test", ["postgres"])]:
        go_test(
            name = name,
            size = "medium",
            srcs = ["pipeline_test.go"],
            args = _run("TestMemoryCap"),
            deadline = 65,
            env = _USER_ENV,
            race_memory_limit_kb = 8388608,
            services = services,
            target_compatible_with = _LINUX,
            case_caps = {"capped_test": "//bazel/casecap/fragments:bazel/go/testdata/wrapped/capped_test.tsv", "capped_service_test": "//bazel/casecap/fragments:bazel/go/testdata/wrapped/capped_service_test.tsv"}.get(name),
        )
    go_test_part(name = "capped_part_test", of = "capped_service_test", args = _run("TestMemoryCap"), race_memory_limit_kb = 8388608, case_caps = "//bazel/casecap/fragments:bazel/go/testdata/wrapped/capped_part_test.tsv")
    go_test_part(name = "uncapped_part_test", of = "capped_service_test", args = _run("TestNoMemoryCap"), case_caps = "//bazel/casecap/fragments:bazel/go/testdata/wrapped/uncapped_part_test.tsv")

def _docker_tests():
    docker_env = dict(_USER_ENV, WRAPPER_DOCKER_IMAGE = IMAGE_TAGS[_DOCKER_IMAGE])
    go_test(
        name = "docker_test",
        size = "medium",
        srcs = ["pipeline_test.go"],
        args = _run("TestDocker"),
        env = docker_env,
        images = [_DOCKER_IMAGE],
        tags = ["requires-docker"],
        target_compatible_with = _LINUX,
        case_caps = "//bazel/casecap/fragments:bazel/go/testdata/wrapped/docker_test.tsv",
    )
    go_test_part(name = "docker_part_test", of = "docker_test", args = _run("TestDocker"), case_caps = "//bazel/casecap/fragments:bazel/go/testdata/wrapped/docker_part_test.tsv")
    go_test_part(name = "docker_no_images_part_test", of = "docker_test", args = _run("TestNoTools"), env = _USER_ENV, images = [], case_caps = "//bazel/casecap/fragments:bazel/go/testdata/wrapped/docker_no_images_part_test.tsv")
    go_test(
        name = "docker_service_test",
        size = "medium",
        srcs = ["pipeline_test.go"],
        args = _run("TestServicesDocker"),
        deadline = 65,
        env = docker_env,
        images = [_DOCKER_IMAGE],
        services = ["postgres"],
        tags = ["requires-docker"],
        target_compatible_with = _LINUX,
        case_caps = "//bazel/casecap/fragments:bazel/go/testdata/wrapped/docker_service_test.tsv",
    )
    go_test(
        name = "docker_shared_service_base_test",
        size = "medium",
        srcs = ["pipeline_test.go"],
        args = _run("TestNoTools"),
        deadline = 65,
        env = _USER_ENV,
        services = ["postgres"],
        shared_inner = True,
        target_compatible_with = _LINUX,
        case_caps = "//bazel/casecap/fragments:bazel/go/testdata/wrapped/docker_shared_service_base_test.tsv",
    )
    go_test_part(
        name = "docker_shared_service_part_test",
        of = "docker_shared_service_base_test",
        args = _run("TestServicesDocker"),
        env = docker_env,
        images = [_DOCKER_IMAGE],
        shared = True,
        tags = ["requires-docker"],
        case_caps = "//bazel/casecap/fragments:bazel/go/testdata/wrapped/docker_shared_service_part_test.tsv",
    )

def _shared_tests():
    for base, part, services, test in [
        ("shared_pipeline_test", "shared_part_tools_test", [], "TestTools"),
        ("shared_service_pipeline_test", "shared_service_part_tools_test", ["postgres"], "TestServicesTools"),
    ]:
        go_test(
            name = base,
            size = "medium",
            srcs = ["pipeline_test.go"],
            args = _run("TestNoTools"),
            deadline = 65,
            env = _USER_ENV,
            services = services,
            shared_inner = True,
            target_compatible_with = _LINUX,
            case_caps = {"shared_pipeline_test": "//bazel/casecap/fragments:bazel/go/testdata/wrapped/shared_pipeline_test.tsv", "shared_service_pipeline_test": "//bazel/casecap/fragments:bazel/go/testdata/wrapped/shared_service_pipeline_test.tsv"}.get(base),
        )
        go_test_part(name = part, of = base, args = _run(test), shared = True, tools = ["go"], case_caps = {"shared_part_tools_test": "//bazel/casecap/fragments:bazel/go/testdata/wrapped/shared_part_tools_test.tsv", "shared_service_part_tools_test": "//bazel/casecap/fragments:bazel/go/testdata/wrapped/shared_service_part_tools_test.tsv"}.get(part))
    go_test_part(name = "shared_part_check_test", of = "shared_pipeline_test", args = _run("TestTools"), check = ":check", shared = True, tools = ["go"], case_caps = "//bazel/casecap/fragments:bazel/go/testdata/wrapped/shared_part_check_test.tsv")
    go_test(
        name = "inherited_tool_base_test",
        size = "medium",
        srcs = ["pipeline_test.go"],
        args = _run("TestNoTools"),
        deadline = 65,
        env = _USER_ENV,
        env_inherit = ["LEGION_GO_PROXY"],
        shared_inner = True,
        target_compatible_with = _LINUX,
        case_caps = "//bazel/casecap/fragments:bazel/go/testdata/wrapped/inherited_tool_base_test.tsv",
    )
    for name, shared in [("inherited_tool_part_test", False), ("inherited_tool_shared_part_test", True)]:
        go_test_part(name = name, of = "inherited_tool_base_test", args = _run("TestTools"), shared = shared, tools = ["go"], case_caps = {"inherited_tool_part_test": "//bazel/casecap/fragments:bazel/go/testdata/wrapped/inherited_tool_part_test.tsv", "inherited_tool_shared_part_test": "//bazel/casecap/fragments:bazel/go/testdata/wrapped/inherited_tool_shared_part_test.tsv"}.get(name))
