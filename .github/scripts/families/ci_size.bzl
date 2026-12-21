"""The size of CI: R5's job count and R1's condition trace over the real tree's workflow files.

Each is a target of //.github/scripts: its BUILD.bazel calls ci_size_targets()."""

load("//bazel/sh:defs.bzl", "harness_test")

def ci_size_targets():
    """Declares the targets."""
    # Job test-arm64: ci-size's job count and condition trace over every workflow file, the glob
    # //:github_workflows, with the planning job's code that sets each class's largest leg count,
    # so a change to any of them reaches the test. Its runfiles hold no git tree, so ci-size reads
    # their plain files, in the sandbox.
    harness_test(
        name = "ci_size_real_tree_test",
        src = "ci-size-real-tree.test.sh",
        data = [
            "ci-targets/targets.py",
            ":ci_log_command",
            "//:github_workflows",
            "//tools/bazelci/cmd/ci-size",
        ],
        env = {"CI_SIZE_REAL_TREE_TEST_PROGRAM": "$(rootpath //tools/bazelci/cmd/ci-size)"},
    )
