"""The size of CI: the limits on the workflow files past which GitHub refuses a file.

Each is a target of //.github/scripts: its BUILD.bazel calls ci_size_targets()."""

load("//bazel/sh:defs.bzl", "harness_test")

def ci_size_targets():
    """Declares the targets."""
    # Job test-arm64: workflow-limits over every workflow file, the glob //:github_workflows, so a
    # workflow added later is read too.
    harness_test(
        name = "workflow_limits_test",
        src = "workflow-limits.test.sh",
        data = [
            "//:github_workflows",
            "//tools/bazelci/cmd/workflow-limits",
        ],
        env = {"WORKFLOW_LIMITS_TEST_PROGRAM": "$(rootpath //tools/bazelci/cmd/workflow-limits)"},
    )
