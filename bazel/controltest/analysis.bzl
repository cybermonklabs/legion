"""The control runner refuses invocations that would not exercise the intended fault, a build tag of
this repository makes no second build of a third-party package, and a control builds again only the
library that it patches, the libraries that import it, and those with an input that a build action
writes. The dependency fixture is a third-party package by its import path."""

load("@bazel_skylib//lib:unittest.bzl", "analysistest", "asserts", "unittest")
load("@rules_go//go:def.bzl", "GoArchive")
load("@rules_go//go/private/rules:transition.bzl", "same_mode_but_tags")

def _metadata_mismatch_impl(ctx):
    env = analysistest.begin(ctx)
    asserts.expect_failure(env, "env differs from")
    return analysistest.end(env)

metadata_mismatch_test = analysistest.make(_metadata_mismatch_impl, expect_failure = True)

def _shadowed_override_impl(ctx):
    env = analysistest.begin(ctx)
    asserts.expect_failure(env, "which its service runner sets again")
    return analysistest.end(env)

shadowed_override_test = analysistest.make(_shadowed_override_impl, expect_failure = True)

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
    return unittest.end(env)

third_party_builds_test = unittest.make(
    _third_party_builds_impl,
    attrs = {build: attr.label(mandatory = True, providers = [GoArchive]) for build in _BUILDS},
)

_COMMAND = "//bazel/controltest/fixture/cmd/answer:answer_lib"
_IMPORTER = "//bazel/controltest:importer"
_SOURCES = "//bazel/controltest:importer_srcs"

# Each control's library and patch, and the packages of _COMMAND and of _IMPORTER that it builds
# again. No archive is built here, so a library need not exist and a patch need not apply to it.
_CONTROLS = {
    "command": (_COMMAND, "change-answer.patch", ["answer_lib"], []),
    "same_command": (_COMMAND, "noop.patch", ["answer_lib"], []),
    "imported_library": ("//bazel/controltest/fixture:fixture", "change-answer.patch", ["answer_lib", "fixture"], ["fixture", "importer", "relay", "written"]),
    "embedded_library": ("//bazel/controltest:embedded", "change-answer.patch", [], ["embedding", "importer", "written"]),
    "test_source": ("//bazel/controltest/fixture:fixture_test", "change-test.patch", [], []),
    "missing_library": ("//bazel/controltest/fixture/cmd/answer/part:part", "change-answer.patch", [], ["importer", "written"]),
}

# The source that a control replaces with a patched copy, which a go_srcs leaves out.
_PATCHED_SOURCES = {
    "imported_library": "bazel/controltest/fixture/fixture.go",
    "embedded_library": "bazel/controltest/testdata/embedded/embedded.go",
}

def _controls_transition_impl(_settings, _attr):
    return {
        control: {
            "//bazel/control:library": library,
            "//bazel/control:patch": "//bazel/controltest:" + patch,
        }
        for control, (library, patch, _, _) in _CONTROLS.items()
    }

_controls_transition = transition(
    implementation = _controls_transition_impl,
    inputs = [],
    outputs = ["//bazel/control:library", "//bazel/control:patch"],
)

def _archives(env, target):
    """The archive of each package in target, or none where a control leaves target as it is."""
    if not hasattr(target[GoArchive], "transitive"):
        return {}
    packages = target[GoArchive].transitive.to_list()
    asserts.equals(
        env,
        len(packages),
        len({data.importpath: None for data in packages}),
        "%s has two builds of one package" % target.label,
    )
    return {data.name: data.file.path for data in packages}

def _control_builds_impl(ctx):
    env = unittest.begin(ctx)
    without_control = {target.label: _archives(env, target) for target in ctx.attr.without_control}
    controls = {
        control: {target.label: _archives(env, target) for target in targets}
        for control, targets in ctx.split_attr.controls.items()
    }
    for control, (_, _, in_command, in_importer) in _CONTROLS.items():
        for label, rebuilt in [(Label(_COMMAND), in_command), (Label(_IMPORTER), in_importer)]:
            # Bazel gives a build that several controls share under one of them only. Two controls
            # have different settings, so a shared build is the one without a control.
            packages = controls.get(control, {}).get(label, without_control[label])
            asserts.equals(
                env,
                rebuilt,
                sorted([name for name, path in packages.items() if path != without_control[label][name]]),
                "the packages of %s that the %s control builds again" % (label, control),
            )
    sources = sorted([file.short_path for file in ctx.files.sources])
    for control, target in ctx.split_attr.control_sources.items():
        asserts.equals(
            env,
            [path for path in sources if path != _PATCHED_SOURCES.get(control)],
            sorted([file.short_path for file in target[DefaultInfo].files.to_list()]),
            "the sources that a go_srcs of the %s control lists" % control,
        )
    command = Label(_COMMAND)
    asserts.false(
        env,
        controls["command"][command]["answer_lib"] == controls["same_command"][command]["answer_lib"],
        "two controls of one command share its archive",
    )
    return unittest.end(env)

control_builds_test = unittest.make(
    _control_builds_impl,
    attrs = {
        "without_control": attr.label_list(default = [_COMMAND, _IMPORTER], providers = [GoArchive]),
        "controls": attr.label_list(default = [_COMMAND, _IMPORTER], providers = [GoArchive], cfg = _controls_transition),
        "sources": attr.label(default = _SOURCES),
        "control_sources": attr.label(default = _SOURCES, cfg = _controls_transition),
        "_allowlist_function_transition": attr.label(default = "@bazel_tools//tools/allowlists/function_transition_allowlist"),
    },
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
    return unittest.end(env)

archive_mode_test = unittest.make(_archive_mode_impl)
