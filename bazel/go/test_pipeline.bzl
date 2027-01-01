load("@rules_itest//:itest.bzl", "service_test", "service_test_binary")
load("@rules_shell//shell:sh_binary.bzl", "sh_binary")
load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/go:services.bzl", "SERVICES", "service_env", "service_test_tags")
load("//bazel/sh:defs.bzl", "deadline_test", "service_deadline_test", "test_tags")
load("//bazel/tools:defs.bzl", "image_attributes", "merge_data", "race_memory_attributes", "tool_attributes", "with_tools_test")

_SERVICE_RUN_ATTRS = ["size", "timeout", "shard_count", "flaky"]
_TAGGED_TESTS = "//tools/tagged-tests"
_GO_WRAPPER = "//bazel/go:wrapper.sh"
_CASE_CHECKER = "//bazel/casecap:check"
_CASE_ENV = ["LEGION_CASE_CAPS", "LEGION_CASE_CAP_TARGET", "LEGION_CASE_CAP_CHECK"]

def go_case_cap(name, env, data, case_caps, mixed = False):
    """Declare the checker and target-local cap for a public Go action."""
    prefix = "LEGION_GO_RIG_CASE_" if mixed else "LEGION_CASE_"
    return struct(
        env = env | {
            prefix + "CAPS": "$(rlocationpath %s)" % case_caps if case_caps else "default",
            prefix + "CAP_TARGET": "//%s:%s" % (native.package_name(), name),
            prefix + "CAP_CHECK": "$(rlocationpath %s)" % _CASE_CHECKER,
        },
        data = merge_data(data, [_CASE_CHECKER] + ([case_caps] if case_caps else [])),
    )

def public_tests(name, inner, inner_args, data, tags, deadline, check, tagged, shards, tools, images, services, cacheable, public, target_compatible_with, race_memory_limit_kb = None, case_caps = None):
    """Run each public leg through wrapper.sh; every shard declares the binary's one case cap fragment.

    With shards, name is the test_suite of them. Bazel reads manual on a test_suite as a tag of the suite alone, and any
    other tag as a filter of its tests."""
    tags = list(tags) if "go-case-cap" in tags else list(tags) + ["go-case-cap"]
    names = ["%s_shard_%d" % (name, n + 1) for n in range(shards)] if shards else [name]
    for index, public_name in enumerate(names):
        runner_args = []
        runner_data = []
        if tagged:
            runner_args += ["--tagged", "$(rootpath %s)" % _TAGGED_TESTS, tagged, native.package_name() or "."]
            runner_data.append(_TAGGED_TESTS)
        if shards:
            runner_args += ["--shard", str(index), str(shards)]
        if check:
            runner_args += ["--check", "$(rootpath %s)" % check]
            runner_data.append(check)
        src = _GO_WRAPPER
        run_data = merge_data([":" + inner], merge_data(runner_data, data))
        args = runner_args + ["$(rootpath :%s)" % inner] + inner_args
        declared = go_case_cap(public_name, public.get("env") or {}, run_data, case_caps)
        if shards:
            declared.env["LEGION_GO_TARGET_ARG_COUNT"] = str(len(inner_args))
        run_attrs = dict(public, env = declared.env, env_inherit = [key for key in public.get("env_inherit") or [] if key not in _CASE_ENV])
        if services:
            _service_go_test(public_name, inner, src, args, declared.data, tags, tools, cacheable, deadline, services, images, run_attrs, target_compatible_with, race_memory_limit_kb)
            continue
        run = dict(
            name = public_name,
            deadline = deadline,
            data = declared.data,
            args = args,
            tags = tags,
            cacheable = cacheable,
            target_compatible_with = target_compatible_with,
            **run_attrs
        )
        if tools or images or race_memory_limit_kb != None:
            with_tools_test(test = src, tools = tools, images = images, race_memory_limit_kb = race_memory_limit_kb, **run)
        else:
            deadline_test(src = src, **run)
    if shards:
        native.test_suite(
            name = name,
            tests = names,
            tags = ["manual"],
            visibility = public.get("visibility"),
        )

def _service_go_test(name, inner, src, args, data, tags, tools, cacheable, deadline, services, images, public, target_compatible_with, race_memory_limit_kb):
    env = dict(public.get("env") or {})
    env.pop("GO_TEST_RUN_FROM_BAZEL", None)
    given = service_env("go_test //%s:%s" % (native.package_name(), name), services, env)
    run_env = {
        "SERVICE_TEST_INNER": "$(rlocationpath %s)" % src,
    }
    run_data = merge_data([":" + inner], [src, "//bazel/go:service-test-run.sh"])
    run_data = merge_data(run_data, data)
    env_inherit = public.get("env_inherit", [])
    if tools or images or race_memory_limit_kb != None:
        loaded = image_attributes(images)
        declared = tool_attributes(tools + [tool for tool in loaded.tools if tool not in tools])
        capped = race_memory_attributes(race_memory_limit_kb)
        run_env.update(declared.env)
        run_env.update(capped.env)
        run_env.update(loaded.env)
        run_env["SERVICE_TEST_TOOLS"] = "$(rlocationpath //bazel/tools:with-tools.sh)"
        run_data = merge_data(run_data, declared.data + capped.data + loaded.data + ["//bazel/tools:with-tools.sh"])
        env = {key: value for key, value in env.items() if key not in run_env}
        env_inherit = list(env_inherit) + [key for key in loaded.env_inherit if key not in env_inherit]
        tags = list(tags) + loaded.tags
    sh_binary(
        name = name + "_run",
        srcs = ["//bazel/go:service-test-run.sh"],
        data = run_data,
        env = run_env,
        tags = ["ci-service-inner"],
        testonly = True,
        visibility = ["//visibility:private"],
        target_compatible_with = target_compatible_with,
    )

    public_tags = service_test_tags(test_tags(tags, cacheable = cacheable))
    service_name = name + "_service" if deadline != None else name
    service_data_files = merge_data(data, run_data)
    run_attrs = {attr: public[attr] for attr in _SERVICE_RUN_ATTRS + ["visibility"] if attr in public}
    if deadline == None and run_attrs.get("size") == None:
        run_attrs["size"] = "medium"
    if target_compatible_with != None:
        run_attrs["target_compatible_with"] = target_compatible_with
    service_rule = service_test
    service_attrs = run_attrs
    if deadline != None:
        service_rule = service_test_binary
        service_attrs = {key: value for key, value in run_attrs.items() if key not in _SERVICE_RUN_ATTRS}
        service_attrs["testonly"] = True
    service_rule(
        name = service_name,
        test = ":" + name + "_run",
        services = [SERVICES[service].label for service in services],
        data = service_data_files,
        env = env | given,
        args = args,
        env_inherit = env_inherit,
        tags = ["ci-service-inner"] if deadline != None else public_tags,
        **service_attrs
    )
    if deadline != None:
        service_deadline_test(
            name = name,
            service = ":" + service_name,
            deadline = deadline,
            args = args,
            data = service_data_files,
            tags = public_tags,
            **run_attrs
        )
