"""Go tests that a person runs by hand with `bazel run`, outside every test target."""

load("@rules_go//go:def.bzl", "go_test_binary")
load("@rules_shell//shell:sh_binary.bzl", "sh_binary")
load("//bazel/go:defs.bzl", "anchored")
load("//bazel/go:test_pipeline.bzl", "first_part")

def go_test_by_hand(name, of, tests, gotags = [], visibility = None):
    """Build of's package's tests into a binary that runs only tests, started with `bazel run`.

    It is for tests that read what no input of a test target declares: a database or a server that
    the shell's environment names, such as a seeded measurement database, or a machine of a kind
    that no test runner is, such as a container with a memory limit or a real sudo rule. No test
    target can give such a test what it reads. `of` can leave it out with `-test.skip` or omit a build
    tag the test needs. `of` can also keep it in its ordinary selection, where the test skips without
    the settings it reads. No test run selects the manual target. `bazel run` supplies the shell's
    environment and runs the selected tests. `<name>_binary` compiles the sources, dependencies,
    data, x_defs, gc_goopts and gotags of of's Go build: `<of>_inner` where of is a wrapper (an
    sh_test, service_test or timed_service_test) whose inner is tagged ci-inner, else of, the rule
    defs.bzl's _of picks. It repeats that rule rather than sharing it, because _of is private and
    editing bazel/go/defs.bzl makes CI select nearly all Go targets. `name` runs the binary through
    by-hand.sh, from its package's directory as `bazel test` would, with -test.v, so each test's log
    reaches the terminal. `gotags` adds build tags to of's, for tests in files that a tag
    constrains and of does not set.

    Args:
      name: the target a person runs.
      of: the go_test whose package's tests it compiles.
      tests: the top-level tests it runs, as anchored takes them.
      gotags: the build tags the binary adds to of's.
      visibility: the packages allowed to use the target.

    It declares no test target: `<name>_binary` is a `go_test_binary` built from the sources, dependencies, data, `x_defs`, `gc_goopts` and `gotags` of `of`, or of `<of>_inner` where `of` is an `sh_test`, `service_test` or `timed_service_test` whose inner is tagged `ci-inner`, with the build tags of `gotags` added, and `name` is an `sh_binary` that runs it with `-test.paniconexit0 -test.v -test.run` and `anchored(tests)`.
    The base test target `of` can leave those tests out with its `-test.skip`, as `refs_test` does with `anchored(MEASUREMENTS)`, or omit a build tag that `gotags` names, as `serversbuild_test` does with `natslive`.
    It can also keep them in its ordinary selection, as `legion_test` does with `SUDO_TESTS` and `LEAK_CHECK_TESTS`.
    Each test then skips without the settings it reads.
    The `name` target runs the selected tests with the shell's settings.
    `bazel/go/go_name_lists.py` reads `name` as the public owner of the tests it selects, so a base target's `-test.skip` of them names no test without an owner.
    The daemon Go Job prints `NOT RUN BY CI` with `name` for each such test that a step runs and that no CI target selects; a test that its base target keeps in its selection is not one of them.
    `bazel/go/BUILD.bazel` makes `by-hand.sh` visible to the packages under `packages/daemon` and `packages/envoy/internal/dispatch` and to `packages/envoy/cmd/dispatch` and `packages/envoy/infra/serversbuild`; a package elsewhere first widens it.
    """
    build = first_part(of)
    if not build:
        fail("%s: no go_test %s is written before it in this package" % (name, of))
    inner = native.existing_rule(of + "_inner")
    if build["kind"] in ["sh_test", "service_test", "timed_service_test"] and inner and "ci-inner" in (inner.get("tags") or []):
        build = inner
    binary = name + "_binary"
    tags = build.get("gotags", [])
    if gotags:
        # existing_rule gives a list attribute as a tuple, or a select as it is.
        tags = (tags if type(tags) == "select" else list(tags)) + gotags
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
        gotags = tags,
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
