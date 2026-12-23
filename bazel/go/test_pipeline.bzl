load("@rules_itest//:itest.bzl", "service_test", "service_test_binary")
load("@rules_shell//shell:sh_binary.bzl", "sh_binary")
load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/go:services.bzl", "SERVICES", "service_env", "service_test_tags")
load("//bazel/sh:defs.bzl", "deadline_test", "service_deadline_test", "test_tags")
load("//bazel/tools:defs.bzl", "image_attributes", "merge_data", "race_memory_attributes", "tool_attributes", "with_tools_test")

_SERVICE_RUN_ATTRS = ["size", "timeout", "shard_count", "flaky"]
_TAGGED_TESTS = "//tools/bazelci/cmd/tagged-tests"

def public_tests(name, inner, inner_args, data, tags, deadline, check, tagged, shards, tools, images, services, cacheable, public, target_compatible_with, race_memory_limit_kb = None, shard_resources = {}):
    """The public tests that run the go_test `inner` with inner_args: one, `name`, or with shards
    one a shard, `name` the first and `<name>_shard_<n>` the n-th. A tag, a check or shards runs
    the inner through wrapper.sh; public holds the run attributes (env, env_inherit, size, ...)."""
    for shard, overrides in shard_resources.items():
        if type(shard) != "int" or shard < 1 or shard > shards:
            fail("%s: shard_resources key %r is not in 1..%s" % (name, shard, shards))
        for resource, amount in overrides.items():
            if resource not in ["cpu", "memory"] or type(amount) != "int" or amount < 1:
                fail("%s: shard %d requires a positive integer cpu or memory override, not %r=%r" % (name, shard, resource, amount))
    for index in range(shards or 1):
        public_name = name if index == 0 else "%s_shard_%d" % (name, index + 1)
        public_tags = _shard_tags(tags, shard_resources.get(index + 1, {}))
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
        if runner_args:
            src = "//bazel/go:wrapper.sh"
            run_data = merge_data([":" + inner], merge_data(runner_data, data))
            args = runner_args + ["$(rootpath :%s)" % inner] + inner_args
        else:
            src = ":" + inner
            run_data = data
            args = inner_args
        if services:
            _service_go_test(public_name, inner, src, args, run_data, public_tags, tools, cacheable, deadline, services, images, public, target_compatible_with, race_memory_limit_kb)
            continue
        run = dict(
            name = public_name,
            deadline = deadline,
            data = run_data,
            args = args,
            tags = public_tags,
            cacheable = cacheable,
            target_compatible_with = target_compatible_with,
            **public
        )
        if tools or images or race_memory_limit_kb != None:
            with_tools_test(test = src, tools = tools, images = images, race_memory_limit_kb = race_memory_limit_kb, **run)
        else:
            deadline_test(src = src, **run)

def _shard_tags(tags, overrides):
    if not overrides:
        return tags
    cpu = overrides.get("cpu")
    memory = overrides.get("memory")
    result = [
        tag
        for tag in tags
        if not (cpu and (tag.startswith("cpu:") or tag.startswith("resources:cpu:"))) and
           not (memory and tag.startswith("resources:memory:"))
    ]
    if cpu:
        result.append("cpu:%d" % cpu)
    if memory:
        result.append("resources:memory:%d" % memory)
    return result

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
        declared = tool_attributes(tools)
        capped = race_memory_attributes(race_memory_limit_kb)
        loaded = image_attributes(images)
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
