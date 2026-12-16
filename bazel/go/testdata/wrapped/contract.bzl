"""Regression fixtures for the merged tools/deadline/check wrapper pipeline.

The real macros declare these tests. Load-time checks inspect what Bazel's selection and runner
consume; each public test also executes the declared pipeline. No fixture replaces a rule or runner.
"""

load("//bazel/go:defs.bzl", "go_test", "go_test_part")
load("//bazel/go:services.bzl", "SANDBOX_EXITS")

def _require(value, message):
    if not value:
        fail("wrapper contract: " + message)

def _make_variables_impl(ctx):
    return [platform_common.TemplateVariableInfo({"WRAPPED_GC_FLAG": ctx.attr.flag})]

# A provider of a make variable, as a go_test's toolchains attribute names one: the compiler flag
# its gc_goopts expands.
_make_variables = rule(implementation = _make_variables_impl, attrs = {"flag": attr.string(mandatory = True)})

def _owner_external(name, external, why, network = False):
    """The service owner `name` runs in the sandbox under its tags less the sandbox exits, and is
    external exactly when `external` is: a sandbox exit says its tests read what no key holds. An
    owner that reads a job's server (`network`) carries requires-network instead, to reach it."""
    tags = native.existing_rule(name)["tags"]
    _require(("external" in tags) == external, "%s is %s, want %s: %s, got %r" % (name, "external" if "external" in tags else "cacheable", "external" if external else "cacheable", why, tags))
    _require(not [tag for tag in tags if tag in SANDBOX_EXITS and not (network and tag == "requires-network")], "%s kept a sandbox exit, which its owner runs without, got %r" % (name, tags))
    _require(("requires-network" in tags) == network, "%s %s requires-network, want it %s, got %r" % (name, "has" if "requires-network" in tags else "lacks", "present" if network else "absent", tags))

def shell_service_contract():
    for name, external, why in [
        ("service_deadline_test", True, "its no-sandbox and requires-network say it reads what no key holds"),
        ("no_exit_service_test", False, "it has no sandbox exit"),
    ]:
        public = native.existing_rule(name)
        _require(public["kind"] == "timed_service_test", name + " lost its outer deadline")
        _require(native.existing_rule(name + "_service")["kind"] == "service_test", name + " lost its service owner")
        _owner_external(name, external, why)
        _require("block-network" in public["tags"], name + " lost network isolation")
        _require("ci-service-inner" in native.existing_rule(name + "_service")["tags"], name + " service owner enters CI selection")
        _require("ci-service-inner" in native.existing_rule(name + "_inner")["tags"], name + " service runner enters CI selection")

def wrapper_contract_tests():
    go_test(
        name = "pipeline_test",
        srcs = ["pipeline_test.go"],
        args = ["-test.run", "^TestTools$$"],
        env = {"WRAPPER_USER_ENV": "kept"},
        env_inherit = ["WRAPPER_TEST_INHERITED"],
        target_compatible_with = ["@platforms//os:linux"],
        visibility = ["//visibility:public"],
        tools = ["go"],
        check = ":check",
        deadline = 65,
        tags = ["daily-compare", "no-sandbox"],
    )
    go_test_part(
        name = "part_test",
        of = "pipeline_test",
        args = ["-test.run", "^TestNoTools$$"],
        cacheable = True,
    )
    go_test_part(
        name = "part_tools_test",
        of = "pipeline_test",
        args = ["-test.run", "^TestTools$$"],
        tools = ["go"],
        check = ":check",
        cacheable = True,
    )
    go_test_part(
        name = "explicit_external_test",
        of = "pipeline_test",
        args = ["-test.run", "^TestNoTools$$"],
        tags = ["external"],
        cacheable = True,
    )
    go_test_part(
        name = "network_cacheable_test",
        of = "pipeline_test",
        args = ["-test.run", "^TestNoTools$$"],
        tags = ["requires-network"],
        cacheable = True,
    )
    go_test_part(
        name = "full_deadline_test",
        of = "pipeline_test",
        args = ["-test.run", "^TestFullDeadline$$"],
        deadline = 480,
        cacheable = True,
    )

    # A part that is no test run of its own, as a rig's executable is: deadline = 0 drops the
    # deadline its base carries, so the part is the Go test binary itself, which a runner calls
    # with test flags, never deadline.sh, which would read the first flag as its deadline.
    # Its base has a deadline and nothing else that wraps it (no check, no tools, no services). A
    # part takes no check and no tools from its base, each being per target, and the rig's parts
    # give services = [], so each part of a rig's api_test, daemon_test and workflow_test is the Go
    # test binary alone, as this part is, though workflow_test has a check.
    go_test(
        name = "deadline_base_test",
        srcs = ["pipeline_test.go"],
        args = ["-test.run", "^TestNoTools$$"],
        env = {"WRAPPER_USER_ENV": "kept"},
        deadline = 65,
        cacheable = True,
    )
    go_test_part(
        name = "no_deadline_part_test",
        of = "deadline_base_test",
        args = ["-test.run", "^TestNoTools$$"],
        deadline = 0,
        cacheable = True,
    )
    no_deadline_part = native.existing_rule("no_deadline_part_test")
    _require(no_deadline_part["kind"] == "go_test", "no_deadline_part_test is a %s, not the Go test binary" % no_deadline_part["kind"])
    _require(not [tag for tag in no_deadline_part["tags"] if tag.startswith("deadline:")], "no_deadline_part_test kept a deadline tag: %r" % (no_deadline_part["tags"],))
    _require("deadline:65" in native.existing_rule("deadline_base_test")["tags"], "deadline_base_test lost the deadline no_deadline_part_test drops")
    go_test(
        name = "plain_test",
        srcs = ["pipeline_test.go"],
        args = ["-test.run", "^TestNoTools$$"],
        env = {"WRAPPER_USER_ENV": "kept"},
        cacheable = True,
    )
    go_test(
        name = "no_deadline_test",
        srcs = ["pipeline_test.go"],
        args = ["-test.run", "^TestTools$$"],
        env = {"WRAPPER_USER_ENV": "kept"},
        tools = ["go"],
        check = ":check",
        cacheable = True,
    )
    for name, deadline in [("fixed_plain_test", None), ("fixed_wrapped_test", 65)]:
        go_test(
            name = name,
            srcs = ["pipeline_test.go"],
            args = ["-test.run", "^TestFixedServiceVariables$$"],
            env = {
                "LEGION_TEST_NATS_URL": "private-fixture",
                "LEGION_TEST_NATS_MONITOR_URL": "",
            },
            deadline = deadline,
            tags = ["requires-network"],
        )
        public = native.existing_rule(name)
        _require("LEGION_TEST_NATS_URL" not in public["env_inherit"], name + " inherited a fixed NATS URL")
        _require("LEGION_TEST_NATS_MONITOR_URL" not in public["env_inherit"], name + " inherited a fixed NATS monitor URL")
        _require("LEGION_TEST_PG_DSN" in public["env_inherit"], name + " lost unrelated job service inputs")
    go_test_part(
        name = "fixed_part_test",
        of = "fixed_wrapped_test",
        args = ["-test.run", "^TestFixedServiceVariables$$"],
    )
    fixed_part = native.existing_rule("fixed_part_test")
    _require("LEGION_TEST_NATS_URL" not in fixed_part["env_inherit"], "part inherited a fixed NATS URL")
    _require("LEGION_TEST_NATS_MONITOR_URL" not in fixed_part["env_inherit"], "part inherited a fixed NATS monitor URL")
    _require("LEGION_TEST_PG_DSN" in fixed_part["env_inherit"], "part lost unrelated job service inputs")
    go_test(
        name = "service_pipeline_test",
        srcs = ["pipeline_test.go"],
        args = ["-test.run", "^TestServicesTools$$"],
        env = {"WRAPPER_USER_ENV": "kept"},
        services = ["postgres"],
        tools = ["go"],
        check = ":check",
        deadline = 65,
        tags = ["no-sandbox"],
    )
    go_test_part(
        name = "service_part_test",
        of = "service_pipeline_test",
        args = ["-test.run", "^TestServicesTools$$"],
        tools = ["go"],
        check = ":check",
    )
    go_test_part(
        name = "network_service_test",
        of = "service_pipeline_test",
        args = ["-test.run", "^TestNoTools$$"],
        tags = ["requires-network"],
        cacheable = True,
    )
    go_test_part(
        name = "cacheable_service_test",
        of = "service_pipeline_test",
        args = ["-test.run", "^TestNoTools$$"],
        tags = ["no-sandbox"],
        cacheable = True,
    )
    go_test_part(
        name = "external_service_test",
        of = "service_pipeline_test",
        args = ["-test.run", "^TestServicesTools$$"],
        tools = ["go"],
        tags = ["external"],
        cacheable = True,
    )

    # Its own empty tags keep service_pipeline_test's external off it, so only its job's server
    # makes it external.
    go_test_part(
        name = "job_service_test",
        of = "service_pipeline_test",
        args = ["-test.run", "^TestServicesTools$$"],
        tools = ["go"],
        job_services = ["postgres_pg_stat"],
        tags = [],
    )
    go_test_part(
        name = "no_service_part_test",
        of = "service_pipeline_test",
        args = ["-test.run", "^TestNoServices$$"],
        tags = ["no-test-services"],
    )
    go_test(
        name = "tagged_service_test",
        srcs = ["pipeline_test.go", "service_tagged_test.go"],
        env = {"WRAPPER_USER_ENV": "kept"},
        services = ["postgres"],
        tools = ["go"],
        check = ":check",
        tagged = "service_fixture",
        deadline = 65,
    )

    # Each service part builds its base's binary, so it runs its base's inner and declares none of
    # its own; the base, and a tagged test, whose build differs, each run their own.
    for name, inner_name in [
        ("service_pipeline_test", "service_pipeline_test_inner"),
        ("service_part_test", "service_pipeline_test_inner"),
        ("network_service_test", "service_pipeline_test_inner"),
        ("cacheable_service_test", "service_pipeline_test_inner"),
        ("tagged_service_test", "tagged_service_test_inner"),
    ]:
        public = native.existing_rule(name)
        inner = native.existing_rule(inner_name)
        service = native.existing_rule(name + "_service")
        _require(public["kind"] == "timed_service_test", name + " lost its outer deadline")
        _require("deadline:65" in public["tags"], name + " lost the deadline tag")
        _require("block-network" in public["tags"], name + " lost the isolated network")
        _require(sorted(inner["tags"]) == ["ci-inner", "manual"], name + " inner is selectable")
        _require(service["kind"] == "service_test", name + " lost its service owner")
        _require("ci-service-inner" in service["tags"], name + " service owner enters CI selection")
        _require("ci-service-inner" in native.existing_rule(name + "_run")["tags"], name + " service runner enters CI selection")
        _require("ci-service-inner" not in public["tags"], name + " public test is excluded from CI selection")
        _require("manual" in service["tags"], name + " service owner is selectable")
        _require(any([str(dep).endswith(":" + inner_name) for dep in public["data"]]), name + " lost its direct Go dependency")
        _require(inner_name == name + "_inner" or not native.existing_rule(name + "_inner"), name + " compiles an inner of its own though it builds its base's binary")
    for name, external, why in [
        ("service_pipeline_test", True, "its no-sandbox says it reads what no key holds"),
        ("service_part_test", True, "a part takes its owner's external"),
        ("network_service_test", True, "cacheable does not lift requires-network's external"),
        ("cacheable_service_test", False, "cacheable lifts no-sandbox's external"),
        ("tagged_service_test", False, "it has no sandbox exit"),
        ("external_service_test", True, "cacheable does not lift an explicit external"),
        ("job_service_test", True, "it reads a job's server, whose state no key holds"),
    ]:
        _owner_external(name, external, why, network = name == "job_service_test")

    # The test's own args, which its public test passes last, -test.paniconexit0 first, as go test
    # passes it; the inner keeps only that flag of them, so one inner serves each public test of its
    # build. Each part here builds pipeline_test's binary and runs pipeline_test's inner.
    own_args = {
        "full_deadline_test": ["-test.paniconexit0", "-test.run", "^TestFullDeadline$$"],
        "pipeline_test": ["-test.paniconexit0", "-test.run", "^TestTools$$"],
        "part_test": ["-test.paniconexit0", "-test.run", "^TestNoTools$$"],
        "part_tools_test": ["-test.paniconexit0", "-test.run", "^TestTools$$"],
        "explicit_external_test": ["-test.paniconexit0", "-test.run", "^TestNoTools$$"],
    }
    for name in ["full_deadline_test", "pipeline_test", "part_test", "part_tools_test", "explicit_external_test"]:
        deadline = "480" if name == "full_deadline_test" else "65"
        public = native.existing_rule(name)
        inner = native.existing_rule("pipeline_test_inner")
        _require(public["kind"] == "sh_test", name + " must have one public shell test")
        _require(inner["kind"] == "go_test", name + " must have one inner Go test")
        _require(sorted(inner["tags"]) == ["ci-inner", "manual"], name + " inner enters the selectable population")
        _require("ci-inner" not in public["tags"], name + " public label was excluded")
        _require(name == "pipeline_test" or not native.existing_rule(name + "_inner"), name + " compiles an inner of its own though it builds pipeline_test's binary")
        _require(":pipeline_test_inner" in [":" + str(dep).rpartition(":")[2] for dep in public["data"]], name + " does not hold pipeline_test's inner, which it runs")
        _require(str(public["srcs"][0]).endswith("//bazel/sh:deadline.sh"), name + " lost its outer deadline")
        _require(public["args"][0] == deadline, name + " lost its outer deadline")
        _require("deadline:" + deadline in public["tags"], name + " has the wrong deadline tag")
        _require(not [arg for arg in public["args"] if arg.startswith("-test.timeout")], name + " passes its inner a Go timeout of its own, which overrides what is left of the deadline as deadline.sh and wrapper.sh give it in TEST_TIMEOUT, got %r" % (public["args"],))
        _require(list(public["args"][-len(own_args[name]):]) == own_args[name], name + " must pass its inner its own args last, got %r" % (public["args"],))
        _require(list(inner["args"]) == ["-test.paniconexit0"], name + " inner must keep -test.paniconexit0 alone of its args, got %r" % (inner["args"],))
        _require(public["env"].get("WRAPPER_USER_ENV") == "kept", name + " lost the user's env")
        _require("WRAPPER_TEST_INHERITED" in public["env_inherit"], name + " lost env_inherit")
        _require(public["target_compatible_with"] == inner["target_compatible_with"], name + " lost its platform constraint")
        if name == "pipeline_test":
            _require(public["visibility"] == inner["visibility"], name + " inner lost visibility for source collectors")
        if name not in ["explicit_external_test", "pipeline_test"]:
            _require("external" not in public["tags"], name + " lost its cacheable opt-out")
        if name != "pipeline_test":
            _require("daily-compare" not in public["tags"], name + " inherited its parent's pairing")
        if name in ["pipeline_test", "part_tools_test"]:
            _require(public["env"].get("LEGION_WRAPPED_TEST") == "$(rlocationpath //bazel/go:wrapper.sh)", name + " bypasses its check")
            _require("LEGION_TOOL_PATH" in public["env"], name + " lost its declared Go tool")
        else:
            _require("LEGION_WRAPPED_TEST" not in public["env"], name + " inherited its parent's wrapper")
            _require("LEGION_TOOL_PATH" not in public["env"], name + " inherited its parent's tools")

    # A part shares its base's inner only where it builds the same binary and holds every input of
    # that inner: one built with other compiler flags, or one that holds less data than its base,
    # compiles an inner of its own; a part that only runs other tests does not.
    go_test(
        name = "data_base_test",
        srcs = ["pipeline_test.go"],
        args = ["-test.run", "^TestNoTools$$"],
        data = ["check.sh"],
        env = {"WRAPPER_USER_ENV": "kept"},
        deadline = 65,
        cacheable = True,
    )
    go_test_part(
        name = "same_build_part_test",
        of = "data_base_test",
        args = ["-test.run", "^TestNoTools$$"],
        cacheable = True,
    )
    go_test_part(
        name = "other_build_part_test",
        of = "data_base_test",
        args = ["-test.run", "^TestNoTools$$"],
        gc_goopts = ["-l"],
        cacheable = True,
    )
    go_test_part(
        name = "less_data_part_test",
        of = "data_base_test",
        args = ["-test.run", "^TestNoTools$$"],
        data = [],
        cacheable = True,
    )
    _require(not native.existing_rule("same_build_part_test_inner"), "a part that builds its base's binary compiled an inner of its own")
    _require(":data_base_test_inner" in [":" + str(dep).rpartition(":")[2] for dep in native.existing_rule("same_build_part_test")["data"]], "a part that builds its base's binary does not run its base's inner")
    for name in ["other_build_part_test", "less_data_part_test"]:
        _require(native.existing_rule(name + "_inner"), name + " runs its base's inner, which is not its binary or holds data it lacks")
        _require(":data_base_test_inner" not in [":" + str(dep).rpartition(":")[2] for dep in native.existing_rule(name)["data"]], name + " holds its base's inner as well as its own")

    # A base whose inner sets a build attribute a part does not inherit (gc_linkopts) builds
    # another binary than a part written without it, which keeps its own.
    go_test(
        name = "linkopts_base_test",
        srcs = ["pipeline_test.go"],
        args = ["-test.run", "^TestNoTools$$"],
        env = {"WRAPPER_USER_ENV": "kept"},
        gc_linkopts = ["-s"],
        deadline = 65,
        cacheable = True,
    )
    go_test_part(
        name = "linkopts_part_test",
        of = "linkopts_base_test",
        args = ["-test.run", "^TestNoTools$$"],
        cacheable = True,
    )
    _require(native.existing_rule("linkopts_part_test_inner"), "a part runs its base's inner, which its base built with linker flags the part's build does not take")

    # The same for a Bazel feature the base's inner sets, which reaches its C compile and link.
    go_test(
        name = "feature_base_test",
        srcs = ["pipeline_test.go"],
        args = ["-test.run", "^TestNoTools$$"],
        env = {"WRAPPER_USER_ENV": "kept"},
        features = ["-thin_lto"],
        deadline = 65,
        cacheable = True,
    )
    go_test_part(
        name = "feature_part_test",
        of = "feature_base_test",
        args = ["-test.run", "^TestNoTools$$"],
        cacheable = True,
    )
    _require(native.existing_rule("feature_part_test_inner"), "a part runs its base's inner, which its base built with a feature the part's build does not take")

    # The same for a make variable the base's toolchains give its gc_goopts: a part that names
    # another provider of that variable takes the same raw option and builds another binary.
    _make_variables(name = "wrapped_make_variables", flag = "-l")
    _make_variables(name = "other_make_variables", flag = "-N")
    go_test(
        name = "toolchains_base_test",
        srcs = ["pipeline_test.go"],
        args = ["-test.run", "^TestNoTools$$"],
        env = {"WRAPPER_USER_ENV": "kept"},
        gc_goopts = ["$(WRAPPED_GC_FLAG)"],
        toolchains = [":wrapped_make_variables"],
        deadline = 65,
        cacheable = True,
    )
    go_test_part(
        name = "toolchains_part_test",
        of = "toolchains_base_test",
        args = ["-test.run", "^TestNoTools$$"],
        toolchains = [":other_make_variables"],
        cacheable = True,
    )
    _require(native.existing_rule("toolchains_part_test_inner"), "a part runs its base's inner, which its base built with another provider of its make variables than the part's")

    # A test whose inner the parts below hold, name or run as their check, though none runs it as
    # its own test: its one test passes whatever its args (decoy_test.go).
    go_test(
        name = "decoy_test",
        srcs = ["decoy_test.go"],
        args = ["-test.run", "^TestDecoy$$"],
        deadline = 65,
        cacheable = True,
    )

    # A part of a part reads the inner its base's wrapper runs, not another inner the base's own
    # data holds before it.
    go_test_part(
        name = "decoy_data_part_test",
        of = "data_base_test",
        args = ["-test.run", "^TestNoTools$$"],
        data = [":decoy_test_inner", ":data_base_test_inner", "check.sh"],
        cacheable = True,
    )
    go_test_part(
        name = "decoy_grandpart_test",
        of = "decoy_data_part_test",
        args = ["-test.run", "^TestNoTools$$"],
        cacheable = True,
    )
    _require(not native.existing_rule("decoy_grandpart_test_inner"), "a part of a part compiled an inner of its own though it builds its base's binary")
    _require(":data_base_test_inner" in [":" + str(dep).rpartition(":")[2] for dep in native.existing_rule("decoy_grandpart_test")["data"]], "a part of a part does not run the inner its base's wrapper runs")
    _require("$(rootpath :data_base_test_inner)" in native.existing_rule("decoy_grandpart_test")["args"], "a part of a part runs another inner than its base's wrapper names")

    # A part of a checked service part, whose runner names wrapper.sh and whose service test's args
    # name the inner, reads that inner too.
    go_test_part(
        name = "service_grandpart_test",
        of = "service_part_test",
        args = ["-test.run", "^TestServicesTools$$"],
        tools = ["go"],
        check = ":check",
    )
    _require(not native.existing_rule("service_grandpart_test_inner"), "a part of a checked service part compiled an inner of its own though it builds its base's binary")
    _require(":service_pipeline_test_inner" in [":" + str(dep).rpartition(":")[2] for dep in native.existing_rule("service_grandpart_test")["data"]], "a part of a checked service part does not run the inner its base's service runs")

    # A part of a tools part, whose base's user env names another inner ahead of the key the tools
    # wrapper names its test in, reads the inner the wrapper runs.
    go_test(
        name = "env_decoy_base_test",
        srcs = ["pipeline_test.go"],
        args = ["-test.run", "^TestTools$$"],
        data = [":decoy_test_inner"],
        env = {"WRAPPER_USER_ENV": "kept", "AAA_DECOY": "$(rlocationpath :decoy_test_inner)"},
        tools = ["go"],
        cacheable = True,
    )
    go_test_part(
        name = "env_decoy_part_test",
        of = "env_decoy_base_test",
        args = ["-test.run", "^TestTools$$"],
        tools = ["go"],
        cacheable = True,
    )
    go_test_part(
        name = "env_decoy_grandpart_test",
        of = "env_decoy_part_test",
        args = ["-test.run", "^TestTools$$"],
        tools = ["go"],
        cacheable = True,
    )
    _require(not native.existing_rule("env_decoy_grandpart_test_inner"), "a part of a tools part compiled an inner of its own though it builds its base's binary")
    _require(native.existing_rule("env_decoy_grandpart_test")["env"].get("LEGION_WRAPPED_TEST") == "$(rlocationpath :env_decoy_base_test_inner)", "a part of a tools part runs another inner than its base's wrapper names, got %r" % (native.existing_rule("env_decoy_grandpart_test")["env"].get("LEGION_WRAPPED_TEST"),))

    # A part of a checked part, whose check is another Go test's inner named ahead of the inner in
    # wrapper.sh's args, reads the inner, not the check.
    go_test(
        name = "check_decoy_base_test",
        srcs = ["pipeline_test.go"],
        args = ["-test.run", "^TestNoTools$$"],
        env = {"WRAPPER_USER_ENV": "kept"},
        check = ":decoy_test_inner",
        deadline = 65,
        cacheable = True,
    )
    go_test_part(
        name = "check_decoy_part_test",
        of = "check_decoy_base_test",
        args = ["-test.run", "^TestNoTools$$"],
        check = ":decoy_test_inner",
        cacheable = True,
    )
    go_test_part(
        name = "check_decoy_grandpart_test",
        of = "check_decoy_part_test",
        args = ["-test.run", "^TestNoTools$$"],
        check = ":decoy_test_inner",
        cacheable = True,
    )
    _require(not native.existing_rule("check_decoy_grandpart_test_inner"), "a part of a checked part compiled an inner of its own though it builds its base's binary")
    _require("$(rootpath :check_decoy_base_test_inner)" in native.existing_rule("check_decoy_grandpart_test")["args"], "a part of a checked part runs another inner than its base's wrapper names, got %r" % (native.existing_rule("check_decoy_grandpart_test")["args"],))
    _require("external" in native.existing_rule("explicit_external_test")["tags"], "cacheable removed an explicit external tag")
    _require("external" in native.existing_rule("network_cacheable_test")["tags"], "cacheable removed requires-network protection")
    _require("external" in native.existing_rule("pipeline_test")["tags"], "undeclared inputs lost their external protection")
    _require(native.existing_rule("full_deadline_test")["timeout"] == "long", "480 s deadline lost its Bazel timeout category")
    plain = native.existing_rule("plain_test")
    _require(plain["kind"] == "go_test", "an unwrapped test gained a wrapper")
    _require(list(plain["args"]) == ["-test.paniconexit0", "-test.run", "^TestNoTools$$"], "an unwrapped test's args changed")
    _require(not native.existing_rule("plain_test_inner"), "an unwrapped test gained an inner")
    no_deadline = native.existing_rule("no_deadline_test")
    _require(str(no_deadline["srcs"][0]).endswith("//bazel/tools:with-tools.sh"), "a test without a deadline gained an outer timer")
    _require(not [tag for tag in no_deadline["tags"] if tag.startswith("deadline:")], "a test without a deadline gained a deadline tag")
    _require(list(no_deadline["args"]) == [
        "--check",
        "$(rootpath :check)",
        "$(rootpath :no_deadline_test_inner)",
        "-test.paniconexit0",
        "-test.run",
        "^TestTools$$",
    ], "a wrapper without a deadline gained a Go timeout or reordered args")
