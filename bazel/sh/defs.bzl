"""harness_test: one shell harness (a *.test.sh) as a test target (dispatch://INFRA-6699's plan, D8).

The target is named after the harness's file, with each - and . as _ (check-workflow-files.test.sh
is check_workflow_files_test), in the BUILD.bazel of the harness's own directory. It holds
//:bazel_pins in its data, as every test target does (D14); data holds the scripts and fixtures
the harness reads.
"""

load("@rules_shell//shell:sh_test.bzl", "sh_test")

def harness_test(name, src, data = [], **kwargs):
    """The harness src.

    Args:
      name: the harness's file name, - and . as _, without its .sh.
      src: the harness.
      data: every file the harness reads or runs.
      **kwargs: passed to sh_test.
    """
    sh_test(
        name = name,
        srcs = [src],
        data = data + ["//:bazel_pins"],
        **kwargs
    )
