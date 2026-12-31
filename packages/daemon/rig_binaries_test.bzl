"""Analysis tests of the rig guard in rig_binaries.bzl, over fixture collectors and the rig's own."""

load("@bazel_skylib//lib:unittest.bzl", "analysistest", "asserts")
load("@rules_go//go:def.bzl", "go_test_binary")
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

    The rule takes no wrapper, as the rig passes Go-test flags directly to each executable. It takes
    a Go test binary, an executable and no test, built from a small library of the module, since the
    guard reads only the executable's runfiles. For each wrapper it refuses a real test of the
    wrapped contract (//bazel/go/testdata/wrapped) that the Go macros wrap with that script. So if
    the macros wrap with a script that the guard does not list, the refusal tests fail. The rule
    analyses these tests and runs none of them.

    Args:
      name: the suite's name.
      collector: the rig_binaries that the rig runs.
      untagged: the package of each of its untagged_binaries, by the name the rig gives it.
    """
    binary = name + "_binary"

    go_test_binary(
        name = binary,
        embed = ["//packages/daemon/internal/testwait"],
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
    for part, target, wrapper in [
        ("tools", "//bazel/go/testdata/wrapped:pipeline_test", "bazel/tools/with-tools.sh"),
        ("services", "//bazel/go/testdata/wrapped:service_pipeline_test", "bazel/go/service-test-run.sh"),
    ]:
        fixture = "%s_refuses_%s" % (name, part)
        rig_binaries(
            name = fixture,
            testonly = True,
            binaries = {target: part + ".test"},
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
