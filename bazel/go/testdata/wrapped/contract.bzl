"""Regression fixtures for the merged tools/deadline/check wrapper pipeline.

The real macros declare these tests. Load-time checks inspect what Bazel's selection and runner
consume; each public test also executes the declared pipeline. No fixture replaces a rule or runner.
"""

load("//bazel/go:defs.bzl", "go_test", "go_test_part", "shared_deadline_refusal")
load("//bazel/go:services.bzl", "SANDBOX_EXITS")
load("//bazel/images:tags.bzl", "IMAGE_TAGS")
load("//bazel/sh:defs.bzl", "DOCKER_ENV", "IMAGE_TAG", "REQUIRES_DOCKER", "docker_refusal")

def _require(value, message):
    if not value:
        fail("wrapper contract: " + message)

def _owner_external(name, external, why):
    """The service owner runs in the sandbox without sandbox exits."""
    tags = native.existing_rule(name)["tags"]
    _require(("external" in tags) == external, "%s is %s, want %s: %s, got %r" % (name, "external" if "external" in tags else "cacheable", "external" if external else "cacheable", why, tags))
    _require(not [tag for tag in tags if tag in SANDBOX_EXITS], "%s kept a sandbox exit, which its owner runs without, got %r" % (name, tags))
    _require("block-network" in tags, "%s lost block-network, got %r" % (name, tags))

def shell_service_contract():
    for name, external, why in [
        ("service_deadline_test", True, "its local and requires-network say it reads what no key holds"),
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
        tags = ["no-sandbox"],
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
    # A shared part runs its base's binary, compiled once, and its tools are its own: the base names
    # none, and the part runs that binary under with-tools.sh with the Go it declares.
    go_test(
        name = "shared_tools_base_test",
        srcs = ["pipeline_test.go"],
        args = ["-test.run", "^TestNoTools$$"],
        env = {"WRAPPER_USER_ENV": "kept"},
        deadline = 65,
        shared_inner = True,
        cacheable = True,
    )
    go_test_part(
        name = "shared_tools_part_test",
        of = "shared_tools_base_test",
        args = ["-test.run", "^TestTools$$"],
        shared = True,
        tools = ["go"],
    )
    # The other direction: a base with tools whose shared part names none. The part runs the base's
    # inner, which holds no tool variable, so it runs with no tools (TestNoTools checks the variables).
    go_test(
        name = "shared_tooled_base_test",
        srcs = ["pipeline_test.go"],
        args = ["-test.run", "^TestTools$$"],
        env = {"WRAPPER_USER_ENV": "kept"},
        deadline = 65,
        shared_inner = True,
        cacheable = True,
        tools = ["go"],
    )
    go_test_part(
        name = "shared_untooled_part_test",
        of = "shared_tooled_base_test",
        args = ["-test.run", "^TestNoTools$$"],
        shared = True,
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

    go_test_part(
        name = "no_sandbox_service_test",
        of = "service_pipeline_test",
        args = ["-test.run", "^TestNoTools$$"],
        tags = ["no-sandbox"],
        cacheable = True,
    )
    outside = native.existing_rule("no_sandbox_service_test")["tags"]
    _require("no-sandbox" in outside and "external" in outside and "block-network" not in outside, "the service owner must keep its explicit sandbox exit and stay external: %r" % (outside,))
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
        ("service_pipeline_test", True, "its local says it reads what no key holds"),
        ("service_part_test", True, "a part takes its owner's external"),
        ("network_service_test", True, "cacheable does not lift requires-network's external"),
        ("cacheable_service_test", False, "cacheable lifts local's external"),
        ("tagged_service_test", False, "it has no sandbox exit"),
        ("external_service_test", True, "cacheable does not lift an explicit external"),
    ]:
        _owner_external(name, external, why)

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
        _require(not [arg for arg in public["args"] if arg.startswith("-test.timeout")], name + " passes its inner a Go timeout of its own, which overrides what is left of deadline.sh's budget as deadline.sh and wrapper.sh give it in TEST_TIMEOUT, got %r" % (public["args"],))
        _require(list(public["args"][-len(inner["args"]):]) == list(inner["args"]), name + " must pass its inner its own args last, got %r" % (public["args"],))
        _require(inner["args"][0] == "-test.paniconexit0", name + " inner must take -test.paniconexit0 first, as go test passes it, got %r" % (inner["args"],))
        _require(public["env"].get("WRAPPER_USER_ENV") == "kept", name + " lost the user's env")
        _require("WRAPPER_TEST_INHERITED" in public["env_inherit"], name + " lost env_inherit")
        _require(public["target_compatible_with"] == inner["target_compatible_with"], name + " lost its platform constraint")
        _require(public["visibility"] == inner["visibility"], name + " inner lost visibility for source collectors")
        if name not in ["explicit_external_test", "pipeline_test"]:
            _require("external" not in public["tags"], name + " lost its cacheable opt-out")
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
    shared = native.existing_rule("shared_tools_part_test")
    _require(str(shared["srcs"][0]).endswith("//bazel/sh:deadline.sh"), "a shared part with tools lost its outer deadline")
    _require(shared["env"].get("LEGION_WRAPPED_TEST") == "$(rlocationpath :shared_tools_base_test_inner)", "a shared part with tools does not run its base's binary under with-tools.sh, got %r" % (shared["env"].get("LEGION_WRAPPED_TEST"),))
    _require("LEGION_TOOL_PATH" in shared["env"], "a shared part lost the tools it names")
    _require("LEGION_TOOL_PATH" in native.existing_rule("shared_tooled_base_test")["env"], "a base with tools lost them")
    untooled = native.existing_rule("shared_untooled_part_test")
    _require("LEGION_TOOL_PATH" not in untooled["env"], "a shared part that names no tools took its base's")
    _require("LEGION_WRAPPED_TEST" not in untooled["env"], "a shared part that names no tools runs under with-tools.sh")
    _require(not native.existing_rule("shared_tools_part_test_inner"), "a shared part with tools compiled a binary of its own")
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
    memory_cap_contract()
    docker_contract()
    shared_contract()
    inherited_tool_contract()

_SAMPLER = "$(rlocationpath //bazel/tools:race_memory.py)"

def memory_cap_contract():
    """race_memory_limit_kb (bazel/go/defs.bzl): a capped service owner with a deadline, a part of
    it with its own cap, a part with none, and a capped target with no services. Each capped test
    runs its inner under race_memory.py through with-tools.sh, with the cap in its env, and the
    part with no cap runs its inner alone (TestMemoryCap, TestNoMemoryCap)."""
    go_test(
        name = "capped_service_test",
        srcs = ["pipeline_test.go"],
        args = ["-test.run", "^TestMemoryCap$$"],
        env = {"WRAPPER_USER_ENV": "kept"},
        services = ["postgres"],
        deadline = 65,
        race_memory_limit_kb = 8388608,
        target_compatible_with = ["@platforms//os:linux"],
    )
    go_test_part(
        name = "capped_part_test",
        of = "capped_service_test",
        args = ["-test.run", "^TestMemoryCap$$"],
        race_memory_limit_kb = 8388608,
    )
    go_test_part(
        name = "uncapped_part_test",
        of = "capped_service_test",
        args = ["-test.run", "^TestNoMemoryCap$$"],
    )
    go_test(
        name = "capped_test",
        srcs = ["pipeline_test.go"],
        args = ["-test.run", "^TestMemoryCap$$"],
        env = {"WRAPPER_USER_ENV": "kept"},
        deadline = 65,
        race_memory_limit_kb = 8388608,
        target_compatible_with = ["@platforms//os:linux"],
    )
    for name in ["capped_service_test", "capped_part_test"]:
        run = native.existing_rule(name + "_run")
        _require(run["env"].get("RACE_MEM_LIMIT_KB") == "8388608", name + " runs without its cap, got %r" % (run["env"],))
        _require(run["env"].get("LEGION_RACE_MEMORY") == _SAMPLER, name + " runs no sampler, got %r" % (run["env"],))
        _require(run["env"].get("SERVICE_TEST_TOOLS") == "$(rlocationpath //bazel/tools:with-tools.sh)", name + " skips with-tools.sh, which runs the sampler")
        _require(any([str(label).endswith("//bazel/tools:race_memory.py") for label in run["data"]]), name + " does not hold the sampler in data, so it is in no key of it")
        _require("RACE_MEM_LIMIT_KB" not in native.existing_rule(name + "_service")["env"], name + " gives its cap to svcinit and its test both, which rules_itest refuses")
        _require(native.existing_rule(name)["kind"] == "timed_service_test", name + " lost its outer deadline")
    uncapped = native.existing_rule("uncapped_part_test_run")
    for variable in ["RACE_MEM_LIMIT_KB", "LEGION_RACE_MEMORY", "SERVICE_TEST_TOOLS"]:
        _require(variable not in uncapped["env"], "uncapped_part_test took %s from its base" % variable)
    capped = native.existing_rule("capped_test")
    _require(capped["kind"] == "sh_test" and str(capped["srcs"][0]).endswith("//bazel/sh:deadline.sh"), "capped_test lost its outer deadline")
    _require(capped["args"][1] == "$(rootpath //bazel/tools:with-tools.sh)", "capped_test does not run with-tools.sh under its deadline, got %r" % (capped["args"],))
    _require(capped["env"].get("RACE_MEM_LIMIT_KB") == "8388608" and capped["env"].get("LEGION_RACE_MEMORY") == _SAMPLER, "capped_test runs without its cap, got %r" % (capped["env"],))
    _require(capped["env"].get("LEGION_WRAPPED_TEST") == "$(rlocationpath :capped_test_inner)", "capped_test samples something other than its inner")

# The image the requires-docker fixtures start, and a loader they do not name.
_DOCKER_IMAGE = "//bazel/images:ci_busybox"
_OTHER_IMAGE = "//bazel/images:ci_nats_2_10"

def docker_contract():
    """requires-docker (bazel/sh/defs.bzl): a Go test that starts containers names its images and
    runs under with-tools.sh, which loads them; it stays in the sandbox and cacheable; a part starts
    its base's images, or none with images = []; a service owner, and a shared part of one, loads
    them after svcinit has started its servers and runs in the runner's network namespace, not
    under block-network; and docker_refusal refuses each declaration the macros fail on. manual: a
    machine with no Docker fails the ones that load an image, with nothing wrong; CI's selection
    keeps manual tests, so a test leg runs them."""
    go_test(
        name = "docker_test",
        srcs = ["pipeline_test.go"],
        args = ["-test.run", "^TestDocker$$"],
        env = {
            "WRAPPER_USER_ENV": "kept",
            "WRAPPER_DOCKER_IMAGE": IMAGE_TAGS[_DOCKER_IMAGE],
        },
        images = [_DOCKER_IMAGE],
        tags = [
            "manual",
            REQUIRES_DOCKER,
        ],
    )
    go_test_part(
        name = "docker_part_test",
        of = "docker_test",
        args = ["-test.run", "^TestDocker$$"],
    )
    go_test_part(
        name = "docker_no_images_part_test",
        of = "docker_test",
        args = ["-test.run", "^TestNoTools$$"],
        images = [],
    )
    for name in ["docker_test", "docker_part_test"]:
        public = native.existing_rule(name)
        tags = public["tags"]
        _require(public["kind"] == "sh_test" and str(public["srcs"][0]).endswith("//bazel/tools:with-tools.sh"), name + " does not run under with-tools.sh, which loads its images")
        _require(REQUIRES_DOCKER in tags and "requires-network" in tags, "%s lost requires-docker or the requires-network it brings, got %r" % (name, tags))
        _require(not [tag for tag in tags if tag in ["external", "block-network", "no-sandbox", "local"]], "%s is external or leaves the sandbox, but its images are its inputs, got %r" % (name, tags))
        # The base names the loader as written; a part, by the canonical label its image= tag holds.
        _require(public["env"].get("LEGION_TEST_IMAGES") in ["$(rlocationpath %s)" % label for label in [_DOCKER_IMAGE, str(Label(_DOCKER_IMAGE))]], "%s does not load its image, got %r" % (name, public["env"]))
        _require(public["env"].get("TESTCONTAINERS_RYUK_DISABLED") == "true", name + " starts Testcontainers' reaper, an image no target loads")
        _require(public["env"].get("WRAPPER_USER_ENV") == "kept", name + " lost the user's env")
        _require([variable for variable in DOCKER_ENV if variable in public["env_inherit"]] == DOCKER_ENV, "%s does not inherit the test Docker's settings, got %r" % (name, public["env_inherit"]))
        _require([tag for tag in tags if tag.startswith(IMAGE_TAG)] == [IMAGE_TAG + str(Label(_DOCKER_IMAGE))], "%s names its images in no image= tag a part can read, got %r" % (name, tags))
        _require(any([str(label).endswith(_DOCKER_IMAGE) for label in public["data"]]), name + " does not hold its image's loader in data")
        _require(any([str(label).endswith("//.github/actions/setup-bazel:test-docker.sh") for label in public["data"]]), name + " does not hold test-docker.sh in data, so the rules that close its network are in no key of it")
    _require(not [label for label in native.existing_rule("docker_no_images_part_test")["data"] if str(label).endswith("setup-bazel:test-docker.sh")], "docker_no_images_part_test starts no image, yet holds test-docker.sh")
    no_images = native.existing_rule("docker_no_images_part_test")
    _require(no_images["kind"] == "go_test", "docker_no_images_part_test starts no image, yet is a %s" % no_images["kind"])
    _require(not [tag for tag in no_images["tags"] if tag in [REQUIRES_DOCKER, "requires-network", "external"] or tag.startswith(IMAGE_TAG)], "docker_no_images_part_test kept its base's Docker tags, got %r" % (no_images["tags"],))
    _require("LEGION_TEST_IMAGES" not in (no_images.get("env") or {}), "docker_no_images_part_test loads its base's images")
    _require(not [variable for variable in DOCKER_ENV if variable in no_images["env_inherit"]], "docker_no_images_part_test inherits the test Docker's settings, got %r" % (no_images["env_inherit"],))

    # A service owner that starts containers (_service_go_test), and a shared part of a service
    # owner that names images (_shared_part): both run TestServicesDocker, which reads the loaded
    # image and the target's Postgres.
    docker_env = {
        "WRAPPER_USER_ENV": "kept",
        "WRAPPER_DOCKER_IMAGE": IMAGE_TAGS[_DOCKER_IMAGE],
    }
    go_test(
        name = "docker_service_test",
        srcs = ["pipeline_test.go"],
        args = ["-test.run", "^TestServicesDocker$$"],
        deadline = 65,
        env = docker_env,
        images = [_DOCKER_IMAGE],
        services = ["postgres"],
        tags = [
            "manual",
            REQUIRES_DOCKER,
        ],
    )
    go_test(
        name = "docker_shared_service_base_test",
        srcs = ["pipeline_test.go"],
        args = ["-test.run", "^TestNoTools$$"],
        deadline = 65,
        env = {"WRAPPER_USER_ENV": "kept"},
        services = ["postgres"],
        shared_inner = True,
    )
    go_test_part(
        name = "docker_shared_service_part_test",
        of = "docker_shared_service_base_test",
        args = ["-test.run", "^TestServicesDocker$$"],
        env = docker_env,
        images = [_DOCKER_IMAGE],
        shared = True,
        tags = [
            "manual",
            REQUIRES_DOCKER,
        ],
    )
    for name in ["docker_service_test", "docker_shared_service_part_test"]:
        public = native.existing_rule(name)
        service = native.existing_rule(name + "_service")
        run = native.existing_rule(name + "_run")
        tags = public["tags"]
        _require(public["kind"] == "timed_service_test", "%s is no service owner under its deadline, got %s" % (name, public["kind"]))
        _require(REQUIRES_DOCKER in tags and "requires-network" in tags, "%s does not run in the runner's network namespace, where Docker answers, got %r" % (name, tags))
        _require(not [tag for tag in tags if tag in ["external", "block-network", "no-sandbox", "local"]], "%s is external, leaves the sandbox or takes a network namespace of its own, got %r" % (name, tags))
        _require([tag for tag in tags if tag.startswith(IMAGE_TAG)] == [IMAGE_TAG + str(Label(_DOCKER_IMAGE))], "%s names its images in no image= tag a part can read, got %r" % (name, tags))
        env = dict(service["env"] or {}, **(run.get("env") or {}))
        _require(env.get("LEGION_TEST_IMAGES") in ["$(rlocationpath %s)" % label for label in [_DOCKER_IMAGE, str(Label(_DOCKER_IMAGE))]], "%s does not load its image, got %r" % (name, env))
        _require(env.get("TESTCONTAINERS_RYUK_DISABLED") == "true", name + " starts Testcontainers' reaper, an image no target loads")
        _require("LEGION_TEST_PG_DSN" in env, name + " lost its Postgres service's URL")
        _require([variable for variable in DOCKER_ENV if variable in service["env_inherit"]] == DOCKER_ENV, "%s does not inherit the test Docker's settings, got %r" % (name, service["env_inherit"]))
        for held in [_DOCKER_IMAGE, "//.github/actions/setup-bazel:test-docker.sh", "//bazel/tools:with-tools.sh"]:
            _require(any([str(label).endswith(held) for label in service["data"]]), "%s does not hold %s in data" % (name, held))

    for what, tags, images, env, refused in [
        ("a requires-docker test", [REQUIRES_DOCKER], [_DOCKER_IMAGE], {}, ""),
        ("images without requires-docker", [], [_DOCKER_IMAGE], {}, "requires-docker and images go together"),
        ("requires-docker without images", [REQUIRES_DOCKER], [], {}, "requires-docker and images go together"),
        ("requires-docker beside block-network", [REQUIRES_DOCKER, "block-network"], [_DOCKER_IMAGE], {}, "takes none of block-network"),
        ("requires-docker beside local", [REQUIRES_DOCKER, "local"], [_DOCKER_IMAGE], {}, "takes none of local"),
        ("requires-docker beside no-sandbox", [REQUIRES_DOCKER, "no-sandbox"], [_DOCKER_IMAGE], {}, "takes none of no-sandbox"),
        ("an image that is no loader of the tag table", [REQUIRES_DOCKER], ["//i:a"], {}, "is no loader of bazel/images/tags.bzl"),
        ("an env tag of a loader its images name", [REQUIRES_DOCKER], [_DOCKER_IMAGE], {"T": IMAGE_TAGS[_DOCKER_IMAGE]}, ""),
        ("an env tag of a loader its images do not name", [REQUIRES_DOCKER], [_DOCKER_IMAGE], {"T": IMAGE_TAGS[_OTHER_IMAGE]}, "images do not name //bazel/images:ci_nats_2_10"),
        ("an env tag no loader loads", [REQUIRES_DOCKER], [_DOCKER_IMAGE], {"T": "ghcr.io/cybermonklabs/legion/ci:postgres-3950ad7c"}, ""),
    ]:
        reason = docker_refusal(tags, images, env)
        _require(refused in reason if refused else reason == "", "%s: docker_refusal says %r, want %s" % (what, reason, repr(refused) if refused else "no refusal"))

def shared_contract():
    """go_test_part's shared: a part runs its base's one inner Go binary under a wrapper of its own,
    bounded by its own deadline, and takes the tools and the check it names as every other part does.
    with-tools.sh puts each tool first on PATH and sets its variables before the binary runs; with
    services, with-tools.sh is the service owner's runner. With a check, wrapper.sh runs the binary
    and then the check over its log, inside the deadline. Each base names no tools and no check, so
    a tool or a check reaches the run only through its part."""
    for base, part, services, test in [
        ("shared_pipeline_test", "shared_part_tools_test", [], "TestTools"),
        ("shared_service_pipeline_test", "shared_service_part_tools_test", ["postgres"], "TestServicesTools"),
    ]:
        go_test(
            name = base,
            srcs = ["pipeline_test.go"],
            args = ["-test.run", "^TestNoTools$$"],
            env = {"WRAPPER_USER_ENV": "kept"},
            services = services,
            deadline = 65,
            shared_inner = True,
        )
        go_test_part(
            name = part,
            of = base,
            args = ["-test.run", "^%s$$" % test],
            tools = ["go"],
            shared = True,
        )
        data = [str(label) for label in native.existing_rule(part)["data"]]
        _require([label for label in data if label.endswith("//bazel/tools:with-tools.sh")], "%s runs %s without with-tools.sh, so the tools it names reach no run; its data: %r" % (part, test, data))
        _require([label for label in data if label.endswith(":%s_inner" % base)], "%s does not run %s_inner, the binary it shares" % (part, base))
        _require(not native.existing_rule(part + "_inner"), part + " compiles a binary of its own")
        _require("deadline:65" in native.existing_rule(part)["tags"], "%s runs %s_inner outside a deadline of its own, got %r" % (part, base, native.existing_rule(part)["tags"]))
        public = native.existing_rule(part)
        if services:
            # A part takes its base's tags, its deadline:<seconds> among them, so the tag row above
            # holds only what it inherits: the owner's kind shows a deadline of its own, as
            # timed_service_test runs it under deadline.sh.
            _require(public["kind"] == "timed_service_test", "%s runs %s_inner outside a deadline of its own: it is a %s" % (part, base, public["kind"]))
        else:
            _require(str(public["srcs"][0]).endswith("//bazel/sh:deadline.sh") and public["args"][0] == "65", "%s runs %s_inner outside a deadline of its own, got %r" % (part, base, public["args"]))
    go_test_part(
        name = "shared_part_check_test",
        of = "shared_pipeline_test",
        args = ["-test.run", "^TestTools$$"],
        tools = ["go"],
        check = ":check",
        shared = True,
    )
    checked = native.existing_rule("shared_part_check_test")
    _require(not native.existing_rule("shared_part_check_test_inner"), "shared_part_check_test compiles a binary of its own")
    _require(str(checked["srcs"][0]).endswith("//bazel/sh:deadline.sh") and checked["args"][0] == "65", "shared_part_check_test lost its own deadline, got %r" % (checked["args"],))
    _require(checked["env"].get("LEGION_WRAPPED_TEST") == "$(rlocationpath //bazel/go:wrapper.sh)", "shared_part_check_test runs its binary without wrapper.sh, so its check never runs")
    _require(list(checked["args"][-6:]) == [
        "--check",
        "$(rootpath :check)",
        "$(rootpath :shared_pipeline_test_inner)",
        "-test.paniconexit0",
        "-test.run",
        "^TestTools$$",
    ], "shared_part_check_test does not run its check after shared_pipeline_test_inner with its own args, got %r" % (checked["args"],))

    # A shared part runs under its own deadline or its base's: shared_deadline_refusal refuses one
    # with neither, and a deadline of 0. no_deadline_test's wrapper runs tools and a check, under no
    # deadline.
    for what, base, deadline, refused in [
        ("a part with no deadline of a base with none", "no_deadline_test", None, "has none: give it a deadline"),
        ("a part with a deadline of a base with none", "no_deadline_test", 65, None),
        ("a part with no deadline of a base with one", "shared_pipeline_test", None, None),
        ("a part with a deadline of 0", "shared_pipeline_test", 0, "which takes a deadline"),
    ]:
        reason = shared_deadline_refusal(base, native.existing_rule(base), deadline)
        _require(refused in reason if refused else reason == "", "%s: shared_deadline_refusal says %r, want %s" % (what, reason, repr(refused) if refused else "no refusal"))

def inherited_tool_contract():
    """A part that names a tool whose variable its base inherits (a base that runs Oh My Pi
    inherits LEGION_TEST_OMP) gets the tool's runfile in that variable, not the client's value: Bazel
    gives an inherited variable the client's value over env, and with-tools.sh resolves each tool
    variable as a runfile. A shared part and a part of its own both run under with_tools_test."""
    go_test(
        name = "inherited_tool_base_test",
        srcs = ["pipeline_test.go"],
        args = ["-test.run", "^TestNoTools$$"],
        env = {"WRAPPER_USER_ENV": "kept"},
        env_inherit = ["LEGION_GO_PROXY"],
        deadline = 65,
        shared_inner = True,
    )
    for part, shared in [("inherited_tool_part_test", False), ("inherited_tool_shared_part_test", True)]:
        go_test_part(
            name = part,
            of = "inherited_tool_base_test",
            args = ["-test.run", "^TestTools$$"],
            tools = ["go"],
            shared = shared,
        )
        inherited = native.existing_rule(part)["env_inherit"]
        _require("LEGION_GO_PROXY" not in inherited, "%s inherits LEGION_GO_PROXY, the variable of the go tool it names, so a client that sets it overrides the runfile with-tools.sh resolves; its env_inherit: %r" % (part, inherited))
