"""Analysis tests of the rig guard in rig_binaries.bzl, over fixture collectors."""

load("@bazel_skylib//lib:unittest.bzl", "analysistest", "asserts")
load("//bazel/go:defs.bzl", "go_test", "go_test_part")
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

def rig_binaries_guard_test(name):
    """The test_suite name: the guard takes a Go test binary and refuses each part it wraps.

    Each refused part has the rig's own shape (deadline = 0) but for one wrapper, which the
    refusal must name. Every fixture is manual, and a collector holds each Go test fixture, so no
    route of CI runs one (.github/scripts/ci-targets/targets.py).
    """
    binary = name + "_binary"

    # The guard reads only the executable's runfiles, and no test runs this binary, so any small
    # library of the module gives it sources.
    go_test(
        name = binary,
        embed = ["//packages/daemon/internal/testwait"],
        tags = ["manual"],
    )
    go_test_part(
        name = name + "_tools_part",
        of = binary,
        args = [],
        deadline = 0,
        services = [],
        tags = ["manual"],
        tools = ["gofmt"],
    )
    go_test_part(
        name = name + "_services_part",
        of = binary,
        args = [],
        deadline = 0,
        services = ["nats"],
        tags = ["manual"],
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
    tests = [":" + name + "_takes_binary_test"]
    for part, wrapper in [
        ("tools", "bazel/tools/with-tools.sh"),
        ("services", "bazel/go/service-test-run.sh"),
    ]:
        collector = "%s_refuses_%s" % (name, part)
        rig_binaries(
            name = collector,
            testonly = True,
            binaries = {":%s_%s_part" % (name, part): part + ".test"},
            tags = ["manual"],
        )
        _refused_test(
            name = collector + "_test",
            size = "small",
            target_under_test = ":" + collector,
            wrapper = wrapper,
        )
        tests.append(":" + collector + "_test")
    native.test_suite(
        name = name,
        tests = tests,
    )
