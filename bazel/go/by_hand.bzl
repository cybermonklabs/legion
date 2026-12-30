"""Go tests that a person runs by hand with `bazel run`, outside every test target."""

load("@rules_go//go:def.bzl", "go_test_binary")
load("@rules_shell//shell:sh_binary.bzl", "sh_binary")
load("//bazel/go:defs.bzl", "anchored")
load("//bazel/tools:defs.bzl", "tool_attributes")

def go_test_by_hand(name, of, tests, tools = [], visibility = None):
    """Build of's package's tests into a binary that runs only tests, started with `bazel run`.

    It is for tests that read a database or a server that the shell's environment names, such as
    a seeded measurement database: no test target can hold such a test, since its result reads
    what no input declares. The target is no test, so no test run selects it, and `bazel run`
    gives it the shell's environment. `<name>_binary` compiles the sources, dependencies, data,
    x_defs, gc_goopts and gotags of of's Go build: `<of>_inner` where of is a wrapper (an sh_test,
    service_test or timed_service_test) whose inner is tagged ci-inner, else of, the rule defs.bzl's
    _of picks. It repeats that rule rather than sharing it, because _of is private and editing
    bazel/go/defs.bzl makes CI select nearly all Go targets. `name` runs the binary through
    by-hand.sh, from its package's directory as `bazel test` would, with -test.v, so each test's
    log reaches the terminal. With tools, `name` names the binary in LEGION_WRAPPED_TEST, and
    by-hand.sh runs it through with-tools.sh, which puts each tool in its environment as it does
    for a test target that names them.

    Args:
      name: the target a person runs.
      of: the go_test whose package's tests it compiles.
      tests: the top-level tests it runs, as anchored takes them.
      tools: the tools of bazel/tools/defs.bzl's TOOLS that the tests run.
      visibility: the packages allowed to use the target.
    """
    build = native.existing_rule(of)
    if not build:
        fail("%s: no go_test %s is written before it in this package" % (name, of))
    inner = native.existing_rule(of + "_inner")
    if build["kind"] in ["sh_test", "service_test", "timed_service_test"] and inner and "ci-inner" in (inner.get("tags") or []):
        build = inner
    binary = name + "_binary"
    args = ["-test.paniconexit0", "-test.v", "-test.run", anchored(tests)]
    go_test_binary(
        name = binary,
        args = args,
        srcs = build["srcs"],
        embed = build.get("embed", []),
        embedsrcs = build.get("embedsrcs", []),
        deps = build.get("deps", []),
        data = build.get("data", []),
        x_defs = build.get("x_defs", {}),
        gc_goopts = build.get("gc_goopts", []),
        gotags = build.get("gotags", []),
        target_compatible_with = build.get("target_compatible_with", []),
        testonly = True,
    )
    if not tools:
        sh_binary(
            name = name,
            srcs = ["//bazel/go:by-hand.sh"],
            data = [":" + binary],
            args = ["$(rootpath :%s)" % binary] + args,
            testonly = True,
            visibility = visibility,
        )
        return
    declared = tool_attributes(tools)
    sh_binary(
        name = name,
        srcs = ["//bazel/go:by-hand.sh"],
        data = [":" + binary, "//bazel/tools:with-tools.sh"] + declared.data,
        args = args,
        env = dict(declared.env, LEGION_WRAPPED_TEST = "$(rlocationpath :%s)" % binary),
        testonly = True,
        visibility = visibility,
    )
