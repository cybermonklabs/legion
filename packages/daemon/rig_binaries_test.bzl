"""Analysis tests of the rig guard in rig_binaries.bzl, over fixture collectors and the rig's own."""

load("@bazel_skylib//lib:unittest.bzl", "analysistest", "asserts")
load("@rules_go//go:def.bzl", "go_test_binary")
load("@rules_shell//shell:sh_binary.bzl", "sh_binary")
load(":rig_binaries.bzl", "rig_binaries")

def _refused_test_impl(ctx):
    env = analysistest.begin(ctx)
    asserts.expect_failure(env, "is a wrapper")
    asserts.expect_failure(env, ctx.attr.wrapper)
    return analysistest.end(env)

_refused_test = analysistest.make(
    _refused_test_impl,
    expect_failure = True,
    attrs = {"wrapper": attr.string(mandatory = True)},
)

def _taken_test_impl(ctx):
    env = analysistest.begin(ctx)
    target = analysistest.target_under_test(env)
    asserts.equals(env, [(target.label.name, True)], [(f.basename, f.is_directory) for f in target[DefaultInfo].files.to_list()])
    return analysistest.end(env)

_taken_test = analysistest.make(_taken_test_impl)

def _checked_sources_test_impl(ctx):
    env = analysistest.begin(ctx)
    checked = {}
    for action in analysistest.target_actions(env):
        if action.mnemonic == "RigUntaggedSources":
            [output] = action.outputs.to_list()
            checked[output.basename] = [f.short_path for f in action.inputs.to_list() if f.extension == "go"]
    label = analysistest.target_under_test(env).label.name
    asserts.equals(env, sorted(["%s.%s.untagged" % (label, name) for name in ctx.attr.packages]), sorted(checked))
    for name, package in ctx.attr.packages.items():
        sources = checked.get("%s.%s.untagged" % (label, name), [])
        own = [path for path in sources if path.startswith(package + "/")]
        tests = [path for path in own if path.endswith("_test.go")]
        for kind, count in [("test file", len(tests)), ("library file", len(own) - len(tests)), ("file of another package", len(sources) - len(own))]:
            asserts.true(env, count > 0, "%s: its check for the e2e tag reads no %s of %s" % (name, kind, package))
    return analysistest.end(env)

_checked_sources_test = analysistest.make(
    _checked_sources_test_impl,
    attrs = {"packages": attr.string_dict(doc = "The package of each untagged binary, by the name the rig gives it.", mandatory = True)},
)

def rig_binaries_guard_test(name, collector, untagged):
    """Hold the rig's rule to what it refuses, and collector to what it checks.

    The rule takes no wrapper, as the rig passes Go-test flags directly to each executable. Its
    fixtures are executables, not tests, so no test run starts them: a Go test binary it takes, and
    for each wrapper it refuses an sh_binary whose script is that wrapper and whose data holds the
    binary, as the wrapper a go_test_part writes holds its inner.

    Args:
      name: the suite's name.
      collector: the rig_binaries that the rig runs.
      untagged: the package of each of its untagged_binaries, by the name the rig gives it.
    """
    binary = name + "_binary"

    # The guard reads only the executable's runfiles, so any small library of the module gives it
    # sources.
    go_test_binary(
        name = binary,
        embed = ["//packages/daemon/internal/testwait"],
        testonly = True,
    )
    for part, wrapper in [
        ("tools", "//bazel/tools:with-tools.sh"),
        ("services", "//bazel/go:service-test-run.sh"),
    ]:
        sh_binary(
            name = "%s_%s_part" % (name, part),
            srcs = [wrapper],
            data = [":" + binary],
            testonly = True,
        )

    rig_binaries(
        name = name + "_takes_binary",
        testonly = True,
        binaries = {":" + binary: "binary.test"},
        tags = ["manual"],
    )
    _taken_test(
        name = name + "_takes_binary_test",
        size = "small",
        target_under_test = ":" + name + "_takes_binary",
    )
    _checked_sources_test(
        name = name + "_checks_sources_test",
        size = "small",
        packages = untagged,
        target_under_test = collector,
    )
    tests = [":" + name + "_takes_binary_test", ":" + name + "_checks_sources_test"]
    for part, wrapper in [
        ("tools", "bazel/tools/with-tools.sh"),
        ("services", "bazel/go/service-test-run.sh"),
    ]:
        fixture = "%s_refuses_%s" % (name, part)
        rig_binaries(
            name = fixture,
            testonly = True,
            binaries = {":%s_%s_part" % (name, part): part + ".test"},
            tags = ["manual"],
        )
        _refused_test(
            name = fixture + "_test",
            size = "small",
            target_under_test = ":" + fixture,
            wrapper = wrapper,
        )
        tests.append(":" + fixture + "_test")
    native.test_suite(
        name = name,
        tests = tests,
    )
