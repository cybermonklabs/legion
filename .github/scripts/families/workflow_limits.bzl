"""workflow-limits over the workflow files: the size and call limits past which GitHub starts no run.

Each is a target of //.github/scripts: its BUILD.bazel calls workflow_limits_targets()."""

load("//bazel/sh:defs.bzl", "harness_test")

def workflow_limits_targets():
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
