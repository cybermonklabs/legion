load("@rules_itest//:itest.bzl", "service_test", "service_test_binary")
load("@rules_shell//shell:sh_binary.bzl", "sh_binary")
load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/go:services.bzl", "SERVICES", "service_env", "service_test_tags")
load("//bazel/sh:defs.bzl", "deadline_test", "service_deadline_test", "test_tags")
load("//bazel/tools:defs.bzl", "image_attributes", "merge_data", "race_memory_attributes", "tool_attributes", "with_tools_test")

_SERVICE_RUN_ATTRS = ["size", "timeout", "shard_count", "flaky"]
_TAGGED_TESTS = "//tools/tagged-tests"
_GO_WRAPPER = "//bazel/go:wrapper.sh"
_GO_TESTSELECT = "//bazel/go/testselect"
_CASE_CHECKER = "//bazel/casecap:check"
_CASE_ENV = ["LEGION_CASE_CAPS", "LEGION_CASE_CAP_TARGET", "LEGION_CASE_CAP_CHECK", "LEGION_GO_TESTSELECT", "LEGION_GO_TARGET_ARG_COUNT"]

PART_OF = "part-of:"

def go_case_cap(name, env, data, case_caps, mixed = False):
    """Declare the checker and target-local cap for a public Go action."""
    prefix = "LEGION_GO_RIG_CASE_" if mixed else "LEGION_CASE_"
    selector = "LEGION_GO_RIG_TESTSELECT" if mixed else "LEGION_GO_TESTSELECT"
    return struct(
        env = env | {
            prefix + "CAPS": "$(rlocationpath %s)" % case_caps if case_caps else "default",
            prefix + "CAP_TARGET": "//%s:%s" % (native.package_name(), name),
            prefix + "CAP_CHECK": "$(rlocationpath %s)" % _CASE_CHECKER,
            selector: "$(rlocationpath %s)" % _GO_TESTSELECT,
        },
        data = merge_data(data, [_CASE_CHECKER, _GO_TESTSELECT] + ([case_caps] if case_caps else [])),
    )

_SINGULAR_LOCATIONS = ("location", "execpath", "rootpath", "rlocationpath")

def _with_locations_as_words(name, arg):
    literal = []
    end = 0
    for i in range(len(arg)):
        if i < end:
            continue
        pair = arg[i:i + 2]
        if pair == "$$":
            literal.append("$")
            end = i + 2
        elif pair == "$(":
            closing = arg.find(")", i + 2)
            kind, separator, label = arg[i + 2:closing].partition(" ")
            if closing < 0 or not separator or kind not in _SINGULAR_LOCATIONS or not label.strip():
                fail("%s: Go test argument %r must use a singular location expansion" % (name, arg))
            literal.append("x")
            end = closing + 1
        else:
            literal.append(arg[i])
    return "".join(literal)

def owned_arg_count(name, args):
    """Count Bazel's Bourne words before the caller's test arguments."""
    count = 0
    for arg in args:
        quote = ""
        escaped = False
        in_word = False
        for char in _with_locations_as_words(name, arg).elems():
            if escaped:
                escaped = False
            elif char == "\\" and quote != "'":
                escaped = True
                in_word = True
            elif quote:
                if char == quote:
                    quote = ""
            elif char == "'" or char == "\"":
                quote = char
                in_word = True
            elif char == " " or char == "\t":
                if in_word:
                    count += 1
                    in_word = False
            else:
                in_word = True
        if quote or escaped:
            fail("%s: Go test argument %r has unfinished Bourne quoting" % (name, arg))
        if in_word:
            count += 1
    return count

def _part_name(name, number):
    return "%s_shard_%d" % (name, number)

def part_names(name, parts):
    """The names of the public tests of a group of `parts` parts.

    `name` itself is none of them: it is the suite of them all, so that a pass of `name` is a pass of
    the whole group.
    """
    return [_part_name(name, number) for number in range(1, parts + 1)]

def first_part(test):
    """The rule of the Go test `test`, or of its first part where `test` has shards; None before it is written."""
    return native.existing_rule(_part_name(test, 1)) or native.existing_rule(test)

def part_of(test):
    """The tags of a target that is made from the Go test `test`, or that runs tests which `test` skips.

    They put the target in the suite `test`, or, where `test` is itself made from a Go test, in the
    suite that `test` is in.
    """
    rule = first_part(test)
    if not rule:
        fail("no Go test %s is written before the target that is a part of it in //%s" % (test, native.package_name()))
    tags = [tag for tag in rule["tags"] if tag.startswith(PART_OF)]
    if not tags:
        fail("//%s:%s has parts, so it needs shards: without them its name runs its own tests alone. Write shards = 1 where one target runs them" % (native.package_name(), test))
    return tags

def parts_suite(name, parts):
    """Declare `name`, the suite of a group of `parts` tests (part_names), none of them a Go test's shard."""
    native.test_suite(
        name = name,
        tags = ["manual"],
        tests = [":" + part for part in part_names(name, parts)],
    )

def public_tests(name, inner, inner_args, data, tags, deadline, check, tagged, shards, tools, images, services, cacheable, public, target_compatible_with, race_memory_limit_kb = None, case_caps = None):
    """Run each public leg through wrapper.sh; every shard declares the binary's one case cap fragment."""
    target_arg_count = owned_arg_count(name, inner_args)
    tags = list(tags) if "go-case-cap" in tags else list(tags) + ["go-case-cap"]
    if shards:
        # Bazel fills a suite without `tests` by its tags once it has read the whole BUILD file, so a part
        # written later is in it. The suite's `manual` keeps it out of wildcard patterns, and Bazel
        # leaves a `manual` part out of the suite.
        native.test_suite(name = name, tags = ["manual", PART_OF + name])
        tags.append(PART_OF + name)
    for index, public_name in enumerate([_part_name(name, number) for number in range(1, shards + 1)] if shards else [name]):
        runner_args = []
        runner_data = []
        if tagged:
            runner_args += ["--tagged", "$(rootpath %s)" % _TAGGED_TESTS, tagged, native.package_name() or "."]
            runner_data.append(_TAGGED_TESTS)
        if shards and shards > 1:
            runner_args += ["--shard", str(index), str(shards)]
        if check:
            runner_args += ["--check", "$(rootpath %s)" % check]
            runner_data.append(check)
        src = _GO_WRAPPER
        run_data = merge_data([":" + inner], merge_data(runner_data, data))
        args = runner_args + ["$(rootpath :%s)" % inner] + inner_args
        declared = go_case_cap(public_name, public.get("env") or {}, run_data, case_caps)
        # wrapper.sh reads the arguments after these as the caller's, whose selection narrows the target's own.
        declared.env["LEGION_GO_TARGET_ARG_COUNT"] = str(target_arg_count)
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
