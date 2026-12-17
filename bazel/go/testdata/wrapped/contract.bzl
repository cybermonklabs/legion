"""Regression fixtures for the merged tools/deadline/check wrapper pipeline.

The real macros declare these tests. Load-time checks inspect what Bazel's selection and runner
consume; each public test also executes the declared pipeline. No fixture replaces a rule or runner.
"""

load("//bazel/go:defs.bzl", "go_test", "go_test_part")
load("//bazel/go:services.bzl", "SANDBOX_EXITS")

def _require(value, message):
    if not value:
        fail("wrapper contract: " + message)

def _owner_external(name, external, why, network = False):
    """The service owner `name` runs in the sandbox under its tags less the sandbox exits, and is
    external exactly when `external` is: a sandbox exit says its tests read what no key holds. An
    owner that reads a job's server (`network`) carries requires-network instead, to reach it."""
    tags = native.existing_rule(name)["tags"]
    _require(("external" in tags) == external, "%s is %s, want %s: %s, got %r" % (name, "external" if "external" in tags else "cacheable", "external" if external else "cacheable", why, tags))
    _require(not [tag for tag in tags if tag in SANDBOX_EXITS and not (network and tag == "requires-network")], "%s kept a sandbox exit, which its owner runs without, got %r" % (name, tags))
    _require(("requires-network" in tags) == network, "%s %s requires-network, want it %s, got %r" % (name, "has" if "requires-network" in tags else "lacks", "present" if network else "absent", tags))

def _owner_outside(name, why):
    """The service owner `name`, tagged no-sandbox, keeps it and is external, cacheable or not, with
    no block-network, which only a sandbox gives (bazel/go/services.bzl's service_test_tags)."""
    tags = native.existing_rule(name)["tags"]
    _require("no-sandbox" in tags, "%s lost its no-sandbox: %s, got %r" % (name, why, tags))
    _require("external" in tags, "%s is cacheable, want external: %s, got %r" % (name, why, tags))
    _require("block-network" not in tags, "%s has block-network outside the sandbox, got %r" % (name, tags))

def shell_service_contract():
    for name, external, why in [
        ("service_deadline_test", True, "its local and requires-network say it reads what no key holds, and an exit other than no-sandbox still leaves it in the sandbox"),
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
        tags = ["local"],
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
        tags = ["local"],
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

    # service_test_tags' one exception: an owner tagged no-sandbox stays outside the sandbox and
    # external, cacheable or not. An owner tagged with another exit (service_pipeline_test,
    # cacheable_service_test) still runs in the sandbox, as every owner without no-sandbox does.
    go_test_part(
        name = "no_sandbox_service_test",
        of = "service_pipeline_test",
        args = ["-test.run", "^TestNoTools$$"],
        tags = ["no-sandbox"],
        cacheable = True,
    )
    _owner_outside("no_sandbox_service_test", "an owner tagged no-sandbox keeps it, and cacheable does not lift its external")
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
    for name in ["service_pipeline_test", "service_part_test", "network_service_test", "cacheable_service_test", "tagged_service_test"]:
        public = native.existing_rule(name)
        inner = native.existing_rule(name + "_inner")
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
        _require(any([str(dep).endswith(":" + name + "_inner") for dep in public["data"]]), name + " lost its direct Go dependency")
        inner_data = [str(label) for label in inner["data"]]
        _require([label for label in inner_data if label.endswith(":test_files")], name + " inner lost its package's test_files")
        _require(not [label for label in inner_data if label.endswith(":all_files")], name + " inner holds all_files, which it does not declare")
    for name, external, why in [
        ("service_pipeline_test", True, "its local says it reads what no key holds, and an owner without no-sandbox still runs in the sandbox"),
        ("service_part_test", True, "a part takes its owner's external"),
        ("network_service_test", True, "cacheable does not lift requires-network's external"),
        ("cacheable_service_test", False, "cacheable lifts local's external, and an owner without no-sandbox still runs in the sandbox"),
        ("tagged_service_test", False, "it has no sandbox exit"),
        ("external_service_test", True, "cacheable does not lift an explicit external"),
        ("job_service_test", True, "it reads a job's server, whose state no key holds"),
    ]:
        _owner_external(name, external, why, network = name == "job_service_test")

    for name in ["full_deadline_test", "pipeline_test", "part_test", "part_tools_test", "explicit_external_test"]:
        deadline = "480" if name == "full_deadline_test" else "65"
        public = native.existing_rule(name)
        inner = native.existing_rule(name + "_inner")
        _require(public["kind"] == "sh_test", name + " must have one public shell test")
        _require(inner["kind"] == "go_test", name + " must have one inner Go test")
        _require(sorted(inner["tags"]) == ["ci-inner", "manual"], name + " inner enters the selectable population")
        _require("ci-inner" not in public["tags"], name + " public label was excluded")
        _require(str(public["srcs"][0]).endswith("//bazel/sh:deadline.sh"), name + " lost its outer deadline")
        _require(public["args"][0] == deadline, name + " lost its outer deadline")
        _require("deadline:" + deadline in public["tags"], name + " has the wrong deadline tag")
        _require(not [arg for arg in public["args"] if arg.startswith("-test.timeout")], name + " passes its inner a Go timeout of its own, which overrides what is left of the deadline as deadline.sh and wrapper.sh give it in TEST_TIMEOUT, got %r" % (public["args"],))
        _require(list(public["args"][-len(inner["args"]):]) == list(inner["args"]), name + " must pass its inner its own args last, got %r" % (public["args"],))
        _require(inner["args"][0] == "-test.paniconexit0", name + " inner must take -test.paniconexit0 first, as go test passes it, got %r" % (inner["args"],))
        _require(public["env"].get("WRAPPER_USER_ENV") == "kept", name + " lost the user's env")
        _require("WRAPPER_TEST_INHERITED" in public["env_inherit"], name + " lost env_inherit")
        _require(public["target_compatible_with"] == inner["target_compatible_with"], name + " lost its platform constraint")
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
