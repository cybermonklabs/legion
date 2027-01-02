"""The control runner refuses invocations that would not exercise the intended fault, a build tag of
this repository makes no second build of a third-party package, and a control of a command or a test
builds no other library again. The dependency fixture is a third-party package by its import path."""

load("@bazel_skylib//lib:unittest.bzl", "analysistest", "asserts", "unittest")
load("@rules_go//go:def.bzl", "GoArchive")
load("@rules_go//go/private/rules:transition.bzl", "same_mode_but_tags")
load("//bazel:case_rules.bzl", "analysis_case_rule", "case_end")
load("//bazel/sh:command_result.bzl", "COMMAND_RESULT_ATTRS")

def _metadata_mismatch_impl(ctx):
    env = analysistest.begin(ctx)
    asserts.expect_failure(env, "env differs from")
    return case_end(env)

metadata_mismatch_test = analysis_case_rule(_metadata_mismatch_impl, expect_failure = True)

def _shadowed_override_impl(ctx):
    env = analysistest.begin(ctx)
    asserts.expect_failure(env, "which its service runner sets again")
    return case_end(env)

shadowed_override_test = analysis_case_rule(_shadowed_override_impl, expect_failure = True)

_BUILDS = ["untagged", "testhooks", "pgquery_cgo", "race", "race_testhooks"]

def _third_party_builds_impl(ctx):
    env = unittest.begin(ctx)
    archives = {}
    for build in _BUILDS:
        paths = [
            data.file.path
            for data in getattr(ctx.attr, build)[GoArchive].transitive.to_list()
            if data.importpath == "example.com/dependency"
        ]
        asserts.equals(env, 1, len(paths), "the %s test's archives of the dependency" % build)
        archives[build] = paths[0]
    asserts.equals(env, archives["untagged"], archives["testhooks"])
    asserts.equals(env, archives["race"], archives["race_testhooks"])
    asserts.false(env, archives["untagged"] == archives["pgquery_cgo"], "pgquery_cgo reaches the dependency")
    asserts.false(env, archives["untagged"] == archives["race"], "race reaches the dependency")
    return case_end(env)

third_party_builds_test = unittest.make(
    _third_party_builds_impl,
    attrs = {build: attr.label(mandatory = True, providers = [GoArchive]) for build in _BUILDS} | COMMAND_RESULT_ATTRS,
)

_COMMAND = "//bazel/controltest/fixture/cmd/answer:answer_lib"

# Each control's library and patch, and the packages of _COMMAND that it builds again. No archive is
# built here, so a library need not exist and a patch need not apply to it.
_CONTROLS = {
    "command": (_COMMAND, "change-answer.patch", ["answer_lib"]),
    "same_command": (_COMMAND, "noop.patch", ["answer_lib"]),
    "imported_library": ("//bazel/controltest/fixture:fixture", "change-answer.patch", ["answer_lib", "fixture"]),
    "test_source": ("//bazel/controltest/fixture:fixture_test", "change-test.patch", []),
    "below_command": ("//bazel/controltest/fixture/cmd/answer/part:part", "change-answer.patch", ["answer_lib", "fixture"]),
}

def _controls_transition_impl(_settings, _attr):
    return {
        control: {
            "//bazel/control:library": library,
            "//bazel/control:patch": "//bazel/controltest:" + patch,
        }
        for control, (library, patch, _) in _CONTROLS.items()
    }

_controls_transition = transition(
    implementation = _controls_transition_impl,
    inputs = [],
    outputs = ["//bazel/control:library", "//bazel/control:patch"],
)

def _archives(target):
    return {data.name: data.file.path for data in target[GoArchive].transitive.to_list()}

def _control_builds_impl(ctx):
    env = unittest.begin(ctx)
    without_control = _archives(ctx.attr.without_control)
    controls = {control: _archives(target) for control, target in ctx.split_attr.controls.items()}
    for control, (_, _, rebuilt) in _CONTROLS.items():
        asserts.equals(
            env,
            rebuilt,
            sorted([name for name, path in controls[control].items() if path != without_control[name]]),
            "the packages that the %s control builds again" % control,
        )
    asserts.false(
        env,
        controls["command"]["answer_lib"] == controls["same_command"]["answer_lib"],
        "two controls of one command share its archive",
    )
    return case_end(env)

control_builds_test = unittest.make(
    _control_builds_impl,
    attrs = {
        "without_control": attr.label(default = _COMMAND, providers = [GoArchive]),
        "controls": attr.label(default = _COMMAND, providers = [GoArchive], cfg = _controls_transition),
        "_allowlist_function_transition": attr.label(default = "@bazel_tools//tools/allowlists/function_transition_allowlist"),
    } | COMMAND_RESULT_ATTRS,
)

def _archive_mode_impl(ctx):
    env = unittest.begin(ctx)
    mode = {"tags": ["testhooks", "race"], "race": True, "pure": False}
    for change, accepted in [
        ({"tags": ["race"]}, True),
        ({"tags": []}, False),
        ({"tags": ["race"], "pure": True}, False),
    ]:
        asserts.equals(env, accepted, same_mode_but_tags(struct(**(mode | change)), struct(**mode)), str(change))
    return case_end(env)

archive_mode_test = unittest.make(_archive_mode_impl, attrs = COMMAND_RESULT_ATTRS)
