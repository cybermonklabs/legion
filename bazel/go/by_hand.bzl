"""Go tests that a person runs by hand with `bazel run`, outside every test target."""

load("@rules_go//go:def.bzl", "go_test_binary")
load("@rules_shell//shell:sh_binary.bzl", "sh_binary")
load("//bazel/go:defs.bzl", "anchored")

def go_test_by_hand(name, of, tests, visibility = None):
    """Build of's package's tests into a binary that runs only tests, started with `bazel run`.

    It is for tests that read a database or a server that the shell's environment names, such as
    a seeded measurement database: no test target can hold such a test, since its result reads
    what no input declares. The target is no test, so no test run selects it, and `bazel run`
    gives it the shell's environment. `<name>_binary` compiles the sources, dependencies and data
    of of's Go build (of's ci-inner binary where a wrapper runs of), as go_tagged_inner does, and
    `name` runs it through by-hand.sh, from its package's directory as `bazel test` would, with
    -test.v, so each test's log reaches the terminal.

    Args:
      name: the target a person runs.
      of: the go_test whose package's tests it compiles.
      tests: the top-level tests it runs, as anchored takes them.
      visibility: the packages allowed to use the target.
    """
    build = native.existing_rule(of)
    if not build:
        fail("%s: no go_test %s is written before it in this package" % (name, of))
    inner = native.existing_rule(of + "_inner")
    if inner and "ci-inner" in (inner.get("tags") or []):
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
    sh_binary(
        name = name,
        srcs = ["//bazel/go:by-hand.sh"],
        data = [":" + binary],
        args = ["$(rootpath :%s)" % binary] + args,
        testonly = True,
        visibility = visibility,
    )
