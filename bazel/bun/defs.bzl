"""The Bun test macros (dispatch://INFRA-6699's plan, D5 and D6).

bun_test: the tests of one workspace package (or one test directory outside a workspace), named
  bun_test. Its srcs are the test files it runs; bazel/test-inventory.sh reads them there.
bun_script_test: one other step of a package that a job runs (typecheck, build, lint, ...), as
  `bun run <script>`, named after the step.

Both run bazel/bun/runner.sh, which copies the files the target declares into $TEST_TMPDIR and
runs Bun there, so a file the target does not declare is missing when it runs. Every target holds
the pinned Bun, the install, //:bun_install_inputs (bun.lock, the manifests, patches/ and
.bun-version, so a change to any of them reaches every Bun target) and //:bazel_pins.
"""

load("@rules_shell//shell:sh_test.bzl", "sh_test")

_INPUTS = [
    "@bun//:bun",
    "@bun_deps//:package.json",
    "//:bun_install_inputs",
    "//:bazel_pins",
]

def _bun_sh_test(name, bun_args, data, **kwargs):
    sh_test(
        name = name,
        srcs = ["//bazel/bun:runner.sh"],
        data = data + _INPUTS,
        args = [
            "$(rlocationpath @bun//:bun)",
            "$(rlocationpath @bun_deps//:package.json)",
            native.package_name(),
        ] + bun_args,
        **kwargs
    )

def bun_test(name, srcs, data = [], script = "test", bun_args = [], **kwargs):
    """The tests srcs of this package.

    Args:
      name: bun_test, by the naming of the plan.
      srcs: the test files the run reaches.
      data: every other file the tests read: the package's sources, the srcs filegroups of the
        workspace packages it imports, and the files of other packages its tests open.
      script: the package.json script that runs the tests, as its job runs them (`bun run test`);
        None runs `bun test` itself, for a test directory with no package.json.
      bun_args: arguments after `bun run <script>`, or after `bun test` when script is None.
      **kwargs: passed to sh_test.
    """
    command = ["run", script] if script else ["test"]
    _bun_sh_test(name, command + bun_args, srcs + data, **kwargs)

def bun_script_test(name, data = [], script = None, bun_args = [], **kwargs):
    """`bun run <script>` in this package: a step such as typecheck or build.

    Args:
      name: the step's name, which is also the script's unless script says another.
      data: every file the step reads.
      script: the package.json script; the target's name when None.
      bun_args: arguments after the script's name.
      **kwargs: passed to sh_test.
    """
    _bun_sh_test(name, ["run", script or name] + bun_args, data, **kwargs)
