"""The formal models' check scripts: quint-check.sh, every Quint model's checker, and the helpers of
the plan-workflow model's deep parts, plan-workflow-equality.sh and plan-workflow-refusal.sh, each
with its harness.

Each is a target of //.github/scripts: its BUILD.bazel calls models_targets()."""

load("//bazel/sh:defs.bzl", "harness_test")
load("//bazel/tools:defs.bzl", "tool_harness_test")

def models_targets():
    """Declares the targets."""

    # Job test-arm64: quint-check.sh's compile and tlc-data kinds, the patched compile it runs for a
    # transpile alone, and the Apalache server each transpile starts, with a stand-in java, quint and
    # apalache-mc (a python3 that listens on the port it is given).
    harness_test(
        name = "quint_check_test",
        src = "quint-check.test.sh",
        data = [
            "quint-check.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: the equality check of the plan-workflow model's equality parts, on two saved
    # TLC logs and with a stand-in quint-check.sh.
    harness_test(
        name = "plan_workflow_equality_test",
        src = "plan-workflow-equality.test.sh",
        data = native.glob(["testdata/plan-workflow-equality/**"]) + [
            "plan-workflow-equality.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: the setups holds' and refusal probes' helper, with the real generator (the
    # pinned Bun runs gen/families.ts) and the real quint-check.sh, and a bounded stand-in for TLC.
    tool_harness_test(
        name = "plan_workflow_refusal_test",
        src = "plan-workflow-refusal.test.sh",
        data = [
            "plan-workflow-refusal.sh",
            "quint-check.sh",
            "test-lib.sh",
            "//tests/models/plan-workflow:all_files",
        ],
        tools = ["bun"],
    )
