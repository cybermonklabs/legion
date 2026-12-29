"""Exercise the public Go wrapper with real tools, checkers and services."""

load("@bazel_skylib//lib:unittest.bzl", "asserts", "unittest")
load("//bazel/go:defs.bzl", "go_case_cap", "go_test", "go_test_part", "shared_deadline_refusal")
load("//bazel/images:tags.bzl", "IMAGE_TAGS")
load("//bazel/sh:defs.bzl", "deadline_test", "docker_refusal", "test_tags")
load("//bazel/tools:defs.bzl", "tools_refusal")

_DOCKER_IMAGE = "//bazel/images:ci_busybox"
_LINUX = ["@platforms//os:linux"]
_USER_ENV = {"WRAPPER_USER_ENV": "kept"}

def _run(test):
    return ["-test.run", "^%s$$" % test]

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
        ([], 45, True),
        (["deadline:45"], None, True),
        (["deadline:45"], 0, False),
    ]:
        asserts.equals(env, accepted, not shared_deadline_refusal("base", {"tags": tags}, deadline), "shared deadline %r %r" % (tags, deadline))
    for tools, accepted in [
        (["cc", "go", "go_stdlib_cgo"], True),
        (["go_stdlib_cgo", "go", "cc"], True),
        (["go", "go_stdlib_cgo"], False),
        (["cc", "go_stdlib_cgo"], False),
        (["cc", "go_module_graph", "go_stdlib_cgo"], False),
        (["go_stdlib"], True),
        (["go", "go_stdlib"], True),
    ]:
        asserts.equals(env, accepted, not tools_refusal(tools), "tools %r" % tools)
    for tags, local_only in [
        (["requires-docker"], True),
        (["requires-userns"], True),
        (["requires-ptrace"], True),
        (["no-remote-exec"], False),
    ]:
        asserts.equals(env, local_only, "no-remote-exec" in test_tags(tags), "test_tags %r" % tags)
    return unittest.end(env)

_declaration_test = unittest.make(_declaration_test_impl)

def _timed_launcher_test_impl(ctx):
    env = unittest.begin(ctx)
    launcher = ctx.attr.launcher[DefaultInfo]
    owner = ctx.attr.owner[DefaultInfo]
    asserts.true(env, launcher.files_to_run == None or launcher.files_to_run.executable == None, "the private launcher must not build its own runfiles tree")
    asserts.true(env, owner.files_to_run.executable != None, "the public test is still executable")
    owner_files = {file: True for file in owner.default_runfiles.files.to_list()}
    for file in launcher.files.to_list() + launcher.default_runfiles.files.to_list():
        asserts.true(env, file in owner_files, "the public test lost %s" % file.short_path)
    return unittest.end(env)

_timed_launcher_test = unittest.make(
    _timed_launcher_test_impl,
    attrs = {"launcher": attr.label(mandatory = True), "owner": attr.label(mandatory = True)},
)

def wrapper_contract_tests():
    _declaration_test(name = "declaration_test", size = "small")
    go_test(
        name = "pipeline_test",
        size = "small",
        srcs = ["pipeline_test.go"],
        args = _run("TestTools"),
        check = ":check",
        deadline = 45,
        env = _USER_ENV,
        env_inherit = ["WRAPPER_TEST_INHERITED"],
        target_compatible_with = _LINUX,
        tools = ["go"],
        visibility = ["//visibility:public"],
    )
    go_test_part(name = "part_test", of = "pipeline_test", args = _run("TestNoTools"))
    go_test_part(name = "part_tools_test", of = "pipeline_test", args = _run("TestTools"), check = ":check", tools = ["go"])
    go_test_part(name = "full_deadline_test", of = "pipeline_test", args = _run("TestFullDeadline"), deadline = 50)
    go_test_part(
        name = "no_deadline_part_inner",
        of = "pipeline_test",
        args = _run("TestNoDeadline"),
        deadline = 0,
        fixture_binary = True,
        tags = ["ci-inner"],
        visibility = ["//visibility:private"],
    )
    fixture = native.existing_rule("no_deadline_part_inner")
    capped = go_case_cap(
        "no_deadline_part_test",
        dict(fixture["env"], GO_TEST_RUN_FROM_BAZEL = "1"),
        [":no_deadline_part_inner"] + list(fixture["data"]),
        None,
    )
    deadline_test(
        name = "no_deadline_part_test",
        size = fixture["size"],
        timeout = fixture["timeout"],
        src = "//bazel/go:wrapper.sh",
        args = ["$(rootpath :no_deadline_part_inner)"] + list(fixture["args"]),
        data = capped.data,
        env = capped.env,
        env_inherit = fixture["env_inherit"],
        tags = ["go-case-cap"],
        target_compatible_with = fixture["target_compatible_with"],
    )
    go_test(name = "plain_test", size = "small", srcs = ["pipeline_test.go"], args = _run("TestNoDeadline"), env = _USER_ENV)
    go_test(name = "no_deadline_test", size = "small", srcs = ["pipeline_test.go"], args = _run("TestToolWithoutDeadline"), check = ":check", env = _USER_ENV, target_compatible_with = _LINUX, tools = ["go"])

    for name, deadline in [("fixed_plain_test", None), ("fixed_wrapped_test", 45)]:
        go_test(
            name = name,
            size = "small",
            srcs = ["pipeline_test.go"],
            args = _run("TestFixedServiceVariables"),
            deadline = deadline,
            env = {"LEGION_TEST_NATS_URL": "private-fixture", "LEGION_TEST_NATS_MONITOR_URL": ""},
        )
    go_test_part(name = "fixed_part_test", of = "fixed_wrapped_test", args = _run("TestFixedServiceVariables"))

    go_test(
        name = "service_pipeline_test",
        size = "small",
        srcs = ["pipeline_test.go"],
        args = _run("TestServicesTools"),
        check = ":check",
        deadline = 45,
        env = _USER_ENV,
        services = ["postgres"],
        target_compatible_with = _LINUX,
        tools = ["go"],
    )
    _timed_launcher_test(
        name = "timed_launcher_contract_test",
        size = "small",
        launcher = ":service_pipeline_test_service",
        owner = ":service_pipeline_test",
        target_compatible_with = _LINUX,
    )
    go_test_part(name = "service_part_test", of = "service_pipeline_test", args = _run("TestServicesTools"), check = ":check", tools = ["go"])
    go_test_part(name = "no_service_part_test", of = "service_pipeline_test", args = _run("TestNoServices"), tags = ["no-test-services"])
    go_test(
        name = "tagged_service_test",
        size = "small",
        srcs = ["pipeline_test.go", "service_tagged_test.go"],
        check = ":check",
        deadline = 45,
        env = _USER_ENV,
        services = ["postgres"],
        tagged = "service_fixture",
        target_compatible_with = _LINUX,
        tools = ["go"],
    )
    _memory_cap_tests()
    _docker_tests()
    _shared_tests()

def _memory_cap_tests():
    for name, services in [("capped_test", []), ("capped_service_test", ["postgres"])]:
        go_test(
            name = name,
            size = "small",
            srcs = ["pipeline_test.go"],
            args = _run("TestMemoryCap"),
            deadline = 45,
            env = _USER_ENV,
            race_memory_limit_kb = 8388608,
            services = services,
            target_compatible_with = _LINUX,
        )
    go_test_part(name = "capped_part_test", of = "capped_service_test", args = _run("TestMemoryCap"), race_memory_limit_kb = 8388608)
    go_test_part(name = "uncapped_part_test", of = "capped_service_test", args = _run("TestNoMemoryCap"))

def _docker_tests():
    docker_env = dict(_USER_ENV, WRAPPER_DOCKER_IMAGE = IMAGE_TAGS[_DOCKER_IMAGE])
    go_test(
        name = "docker_test",
        size = "small",
        srcs = ["pipeline_test.go"],
        args = _run("TestDocker"),
        env = docker_env,
        images = [_DOCKER_IMAGE],
        tags = ["requires-docker"],
        target_compatible_with = _LINUX,
    )
    go_test_part(name = "docker_part_test", of = "docker_test", args = _run("TestDocker"))
    go_test_part(name = "docker_no_images_part_test", of = "docker_test", args = _run("TestNoTools"), env = _USER_ENV, images = [])
    go_test(
        name = "docker_service_test",
        size = "small",
        srcs = ["pipeline_test.go"],
        args = _run("TestServicesDocker"),
        deadline = 45,
        env = docker_env,
        images = [_DOCKER_IMAGE],
        services = ["postgres"],
        tags = ["requires-docker"],
        target_compatible_with = _LINUX,
    )
    go_test(
        name = "docker_shared_service_base_test",
        size = "small",
        srcs = ["pipeline_test.go"],
        args = _run("TestNoTools"),
        deadline = 45,
        env = _USER_ENV,
        services = ["postgres"],
        shared_inner = True,
        target_compatible_with = _LINUX,
    )
    go_test_part(
        name = "docker_shared_service_part_test",
        of = "docker_shared_service_base_test",
        args = _run("TestServicesDocker"),
        env = docker_env,
        images = [_DOCKER_IMAGE],
        shared = True,
        tags = ["requires-docker"],
    )

def _shared_tests():
    for base, part, services, test in [
        ("shared_pipeline_test", "shared_part_tools_test", [], "TestTools"),
        ("shared_service_pipeline_test", "shared_service_part_tools_test", ["postgres"], "TestServicesTools"),
    ]:
        go_test(
            name = base,
            size = "small",
            srcs = ["pipeline_test.go"],
            args = _run("TestNoTools"),
            deadline = 45,
            env = _USER_ENV,
            services = services,
            shared_inner = True,
            target_compatible_with = _LINUX,
        )
        go_test_part(name = part, of = base, args = _run(test), shared = True, tools = ["go"])
    go_test_part(name = "shared_part_check_test", of = "shared_pipeline_test", args = _run("TestTools"), check = ":check", shared = True, tools = ["go"])
    go_test(
        name = "inherited_tool_base_test",
        size = "small",
        srcs = ["pipeline_test.go"],
        args = _run("TestNoTools"),
        deadline = 45,
        env = _USER_ENV,
        env_inherit = ["LEGION_GO_PROXY"],
        shared_inner = True,
        target_compatible_with = _LINUX,
    )
    for name, shared in [("inherited_tool_part_test", False), ("inherited_tool_shared_part_test", True)]:
        go_test_part(name = name, of = "inherited_tool_base_test", args = _run("TestTools"), shared = shared, tools = ["go"])
