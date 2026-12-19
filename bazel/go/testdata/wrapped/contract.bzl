"""Regression fixtures for the merged tools/deadline/check wrapper pipeline.

The real macros declare these tests. Load-time checks inspect what Bazel's selection and runner
consume; each public test also executes the declared pipeline. No fixture replaces a rule or runner.
"""

load("//bazel/bun:defs.bzl", "bun_test")
load("//bazel/go:defs.bzl", "go_test", "go_test_part")
load("//bazel/go:services.bzl", "SANDBOX_EXITS")
load("//bazel/images:tags.bzl", "IMAGE_TAGS")
load("//bazel/sh:defs.bzl", "CLOSED_EGRESS", "DOCKER_ENV", "IMAGE_TAG", "REQUIRES_DOCKER", "built_image_tag", "closed_egress_refusal", "docker_refusal")
load("//bazel/tools:defs.bzl", "with_tools_test")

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
    docker_contract()
    closed_egress_contract()
    shared_contract()
    inherited_tool_contract()

# The image the requires-docker fixtures start, and a loader they do not name.
_DOCKER_IMAGE = "//bazel/images:ci_busybox"
_OTHER_IMAGE = "//bazel/images:ci_nats_2_10"
# The loader BUILD.bazel's built_image_loader makes, over the pulled busybox image as an image this
# repository builds would be, and a loader of that form no rule here is.
_BUILT_IMAGE = "//bazel/go/testdata/wrapped:contract_image_built_load"
_OTHER_BUILT_IMAGE = "//bazel/go/testdata/wrapped:other_built_load"

def docker_contract():
    """requires-docker (bazel/sh/defs.bzl): a Go test that starts containers names its images and
    runs under with-tools.sh, which loads them; it stays in the sandbox and cacheable; a part starts
    its base's images, or none with images = []; built_image_loader's loader loads its image under
    the tag derived from its own label; and docker_refusal refuses each declaration the macros fail
    on. manual: a machine with no Docker fails the two that load an image, with nothing wrong; CI's
    selection keeps manual tests, so a test leg runs them."""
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

    # built_image_loader (bazel/images/defs.bzl): its loader is <name>_built_load, and it loads the
    # image under the tag built_image_tag derives from that loader's own label.
    built = native.existing_rule(Label(_BUILT_IMAGE).name)
    _require(built and built["kind"] == "oci_load", "built_image_loader made no oci_load %s" % _BUILT_IMAGE)
    tag = built_image_tag(Label(_BUILT_IMAGE))
    _require(tag == "legion-built/bazel/go/testdata/wrapped:contract_image", "built_image_tag derives %r from %s, want legion-built/<package>:<name>" % (tag, _BUILT_IMAGE))
    tags_file = native.existing_rule(str(built["repo_tags"]).rpartition(":")[2])
    _require(tags_file and list(tags_file["content"]) == [tag], "%s loads its image under %r, not the tag %s derived from its label" % (_BUILT_IMAGE, tags_file and tags_file["content"], tag))

    for what, tags, images, services, env, refused in [
        ("a requires-docker test", [REQUIRES_DOCKER], [_DOCKER_IMAGE], [], {}, ""),
        ("images without requires-docker", [], [_DOCKER_IMAGE], [], {}, "requires-docker and images go together"),
        ("requires-docker without images", [REQUIRES_DOCKER], [], [], {}, "requires-docker and images go together"),
        ("requires-docker beside block-network", [REQUIRES_DOCKER, "block-network"], [_DOCKER_IMAGE], [], {}, "takes none of block-network"),
        ("requires-docker beside local", [REQUIRES_DOCKER, "local"], [_DOCKER_IMAGE], [], {}, "takes none of local"),
        ("requires-docker beside no-sandbox", [REQUIRES_DOCKER, "no-sandbox"], [_DOCKER_IMAGE], [], {}, "takes none of no-sandbox"),
        ("a service owner with images", [REQUIRES_DOCKER], [_DOCKER_IMAGE], ["postgres"], {}, "a service owner runs under block-network"),
        ("an image that is no loader of the tag table", [REQUIRES_DOCKER], ["//i:a"], [], {}, "is no loader of bazel/images/tags.bzl"),
        ("a service owner tagged requires-docker", [REQUIRES_DOCKER], [], ["postgres"], {}, "a service owner runs under block-network"),
        ("a service owner", [], [], ["postgres"], {}, ""),
        ("an env tag of a loader its images name", [REQUIRES_DOCKER], [_DOCKER_IMAGE], [], {"T": IMAGE_TAGS[_DOCKER_IMAGE]}, ""),
        ("an env tag of a loader its images do not name", [REQUIRES_DOCKER], [_DOCKER_IMAGE], [], {"T": IMAGE_TAGS[_OTHER_IMAGE]}, "images do not name //bazel/images:ci_nats_2_10"),
        ("an env tag no loader loads", [REQUIRES_DOCKER], [_DOCKER_IMAGE], [], {"T": "ghcr.io/cybermonklabs/legion/ci:postgres-3950ad7c"}, ""),
        ("a loader built_image_loader makes", [REQUIRES_DOCKER], [_BUILT_IMAGE], [], {}, ""),
        ("an env tag a built loader its images name derives", [REQUIRES_DOCKER], [_BUILT_IMAGE], [], {"T": built_image_tag(Label(_BUILT_IMAGE))}, ""),
        ("an env tag of the built form no loader its images name derives", [REQUIRES_DOCKER], [_DOCKER_IMAGE], [], {"T": built_image_tag(Label(_BUILT_IMAGE))}, "no loader its images name derives"),
        ("an env tag another built loader derives", [REQUIRES_DOCKER], [_BUILT_IMAGE], [], {"T": built_image_tag(Label(_OTHER_BUILT_IMAGE))}, "no loader its images name derives"),
        ("an env tag of the built form no loader derives", [REQUIRES_DOCKER], [_BUILT_IMAGE], [], {"T": "legion-built/no-such-image"}, "no loader its images name derives"),
    ]:
        reason = docker_refusal(tags, images, services, env)
        _require(refused in reason if refused else reason == "", "%s: docker_refusal says %r, want %s" % (what, reason, repr(refused) if refused else "no refusal"))

def closed_egress_contract():
    """closed-egress (bazel/sh/defs.bzl): a no-sandbox, cacheable with_tools_test, bun_test or Go
    test (a go_test, a part and a shared part) with no tools and no images runs under with-tools.sh,
    which joins the closed cgroup, inherits LEGION_TEST_NET_CGROUP, so the cgroup is in its key, and
    stays cacheable; a no-sandbox bun_test with cacheable and no closed-egress carries no external
    and runs no with-tools.sh; and closed_egress_refusal refuses each declaration the macros fail on.
    Each runs: the with_tools_test and the Go tests run a case that reads only their env, and each
    bun_test runs `bun test` over no test file, which --pass-with-no-tests passes."""
    with_tools_test(
        name = "closed_egress_test",
        test = ":plain_test",
        tools = [],
        args = ["-test.run", "^TestFixedServiceVariables$$"],
        env = {
            "LEGION_TEST_NATS_URL": "private-fixture",
            "LEGION_TEST_NATS_MONITOR_URL": "",
        },
        tags = ["no-sandbox", CLOSED_EGRESS],
        cacheable = True,
    )
    for name, tags in [("closed_egress_bun_test", ["no-sandbox", CLOSED_EGRESS]), ("cacheable_bun_test", ["no-sandbox"])]:
        bun_test(
            name = name,
            srcs = [],
            bun_args = ["--pass-with-no-tests"],
            install = False,
            script = None,
            tags = tags,
            cacheable = True,
        )
    for name, wrapped in [("closed_egress_test", ":plain_test"), ("closed_egress_bun_test", "//bazel/bun:runner.sh")]:
        public = native.existing_rule(name)
        tags = public["tags"]
        _require(public["kind"] == "sh_test" and str(public["srcs"][0]).endswith("//bazel/tools:with-tools.sh"), name + " does not run under with-tools.sh, which joins the closed cgroup")
        _require(public["env"].get("LEGION_WRAPPED_TEST") == "$(rlocationpath %s)" % wrapped, "%s does not run %s under with-tools.sh, got %r" % (name, wrapped, public["env"]))
        _require(public["env"].get("LEGION_TEST_CLOSED_EGRESS") == "true", name + " does not ask with-tools.sh to join the closed cgroup")
        _require("LEGION_TEST_NET_CGROUP" in public["env_inherit"], "%s does not inherit LEGION_TEST_NET_CGROUP, so the cgroup it joins is in no key of it, got %r" % (name, public["env_inherit"]))
        _require(CLOSED_EGRESS in tags and "no-sandbox" in tags and "external" not in tags, "%s lost closed-egress or no-sandbox, or is external though cacheable, got %r" % (name, tags))
        _require(not [tag for tag in tags if tag.startswith(IMAGE_TAG)] and "LEGION_TEST_IMAGES" not in public["env"], name + " loads images it does not name")
    plain_bun = native.existing_rule("cacheable_bun_test")
    _require("external" not in plain_bun["tags"], "a no-sandbox bun_test with cacheable = True is external, got %r" % (plain_bun["tags"],))
    _require(str(plain_bun["srcs"][0]).endswith("//bazel/bun:runner.sh"), "a bun_test with no tools, images or closed-egress runs under %s" % plain_bun["srcs"][0])
    _require("LEGION_TEST_NET_CGROUP" not in plain_bun["env_inherit"], "a bun_test without closed-egress inherits LEGION_TEST_NET_CGROUP")

    # The Go tests take it too (bazel/go/defs.bzl): a go_test with no tools and no images, a part of
    # its own and a shared part, each run under with-tools.sh, inside the deadline wrapper, on a
    # case that reads only its env.
    closed_go_env = {
        "LEGION_TEST_NATS_URL": "private-fixture",
        "LEGION_TEST_NATS_MONITOR_URL": "",
    }
    go_test(
        name = "closed_egress_go_test",
        srcs = ["pipeline_test.go"],
        args = ["-test.run", "^TestFixedServiceVariables$$"],
        deadline = 65,
        env = closed_go_env,
        shared_inner = True,
        tags = ["no-sandbox", CLOSED_EGRESS],
        cacheable = True,
    )
    go_test_part(
        name = "closed_egress_go_part_test",
        of = "closed_egress_go_test",
        args = ["-test.run", "^TestFixedServiceVariables$$"],
        cacheable = True,
    )
    go_test_part(
        name = "closed_egress_go_shared_part_test",
        of = "closed_egress_go_test",
        args = ["-test.run", "^TestFixedServiceVariables$$"],
        cacheable = True,
        shared = True,
    )
    for name, inner in [
        ("closed_egress_go_test", "closed_egress_go_test_inner"),
        ("closed_egress_go_part_test", "closed_egress_go_part_test_inner"),
        ("closed_egress_go_shared_part_test", "closed_egress_go_test_inner"),
    ]:
        public = native.existing_rule(name)
        tags = public["tags"]
        _require(str(public["srcs"][0]).endswith("//bazel/sh:deadline.sh"), name + " lost its outer deadline")
        _require([label for label in public["data"] if str(label).endswith("//bazel/tools:with-tools.sh")], name + " does not run under with-tools.sh, which joins the closed cgroup")
        _require(public["env"].get("LEGION_WRAPPED_TEST") == "$(rlocationpath :%s)" % inner, "%s does not run %s under with-tools.sh, got %r" % (name, inner, public["env"].get("LEGION_WRAPPED_TEST")))
        _require(public["env"].get("LEGION_TEST_CLOSED_EGRESS") == "true", name + " does not ask with-tools.sh to join the closed cgroup")
        _require("LEGION_TEST_NET_CGROUP" in public["env_inherit"], "%s does not inherit LEGION_TEST_NET_CGROUP, so the cgroup it joins is in no key of it, got %r" % (name, public["env_inherit"]))
        _require(CLOSED_EGRESS in tags and "no-sandbox" in tags and "external" not in tags, "%s lost closed-egress or no-sandbox, or is external though cacheable, got %r" % (name, tags))
    _require(not native.existing_rule("closed_egress_go_shared_part_test_inner"), "closed_egress_go_shared_part_test compiled a binary of its own")

    # With no deadline, no tool and no image, closed-egress alone wraps a go_test: its public test is
    # with-tools.sh itself, never the bare Go test, which would join no cgroup.
    go_test(
        name = "closed_egress_go_plain_test",
        srcs = ["pipeline_test.go"],
        args = ["-test.run", "^TestFixedServiceVariables$$"],
        env = closed_go_env,
        tags = ["no-sandbox", CLOSED_EGRESS],
        cacheable = True,
    )
    plain_closed = native.existing_rule("closed_egress_go_plain_test")
    _require(plain_closed["kind"] == "sh_test" and str(plain_closed["srcs"][0]).endswith("//bazel/tools:with-tools.sh"), "a closed-egress go_test with no deadline, tool or image does not run under with-tools.sh, got a %s of %r" % (plain_closed["kind"], plain_closed.get("srcs")))
    _require(plain_closed["env"].get("LEGION_WRAPPED_TEST") == "$(rlocationpath :closed_egress_go_plain_test_inner)", "closed_egress_go_plain_test does not run its inner under with-tools.sh, got %r" % (plain_closed["env"].get("LEGION_WRAPPED_TEST"),))
    _require(plain_closed["env"].get("LEGION_TEST_CLOSED_EGRESS") == "true" and "LEGION_TEST_NET_CGROUP" in plain_closed["env_inherit"], "closed_egress_go_plain_test does not join the closed cgroup or does not key on it")

    for what, tags, cacheable, joins, refused in [
        ("a no-sandbox cacheable test whose runner joins", ["no-sandbox", CLOSED_EGRESS], True, True, ""),
        ("a test without closed-egress, whatever its runner", ["no-sandbox"], False, False, ""),
        ("closed-egress without cacheable", ["no-sandbox", CLOSED_EGRESS], False, True, "is for a cacheable test"),
        ("closed-egress in the sandbox", [CLOSED_EGRESS], True, True, "is for a no-sandbox test"),
        ("closed-egress on a harness_test, whose runner does not join", ["no-sandbox", CLOSED_EGRESS], True, False, "tool_harness_test"),
    ]:
        reason = closed_egress_refusal(tags, cacheable, joins)
        _require(refused in reason if refused else reason == "", "%s: closed_egress_refusal says %r, want %s" % (what, reason, repr(refused) if refused else "no refusal"))

def shared_contract():
    """go_test_part's shared: a part runs its base's one inner Go binary under a wrapper of its own,
    and takes the tools it names as every other part does. with-tools.sh puts each tool first on
    PATH and sets its variables before the binary runs; with services, with-tools.sh is the service
    owner's runner. Each base names no tools, so a tool reaches the binary only through its part."""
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

def inherited_tool_contract():
    """A part that names a tool whose variable its base inherits (daemon_test inherits
    LEGION_TEST_OMP) gets the tool's runfile in that variable, not the client's value: Bazel gives an
    inherited variable the client's value over env, and with-tools.sh resolves each tool variable as
    a runfile. A shared part and a part of its own both run under with_tools_test."""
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
