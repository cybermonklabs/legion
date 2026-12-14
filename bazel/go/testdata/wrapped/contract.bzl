"""Regression fixtures for the merged tools/deadline/check wrapper pipeline.

The real macros declare these tests. Load-time checks inspect what Bazel's selection and runner
consume; each public test also executes the declared pipeline. No fixture replaces a rule or runner.
"""

load("//bazel/go:defs.bzl", "go_test", "go_test_part")

def _require(value, message):
    if not value:
        fail("wrapper contract: " + message)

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
        tags = ["daily-compare", "no-sandbox", "requires-network"],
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
        name = "full_deadline_test",
        of = "pipeline_test",
        args = ["-test.run", "^TestFullDeadline$$"],
        deadline = 480,
        cacheable = True,
    )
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
