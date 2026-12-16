"""The Dispatch browser lane's scripts: its run identity, preparation, samples and shard records.

Each is a target of //.github/scripts: its BUILD.bazel calls browser_targets()."""

load("//bazel/sh:defs.bzl", "harness_test")

def browser_targets():
    """Declares the targets."""

    # Run metadata reaches an executed browser target without changing its action key.
    harness_test(
        name = "dispatch_browser_run_identity_test",
        src = "dispatch-browser-run-identity.test.sh",
        data = [
            "dispatch-browser-run-identity.sh",
            "test-lib.sh",
        ],
    )

    # The browser preparation script prepares only the host inputs its selected targets need.
    harness_test(
        name = "dispatch_e2e_prepare_test",
        src = "dispatch-e2e-prepare.test.sh",
        data = [
            "dispatch-e2e-prepare.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: the browser lane's memory and CPU sampler.
    harness_test(
        name = "dispatch_browser_samples_test",
        src = "dispatch-browser-samples.test.sh",
        data = [
            "dispatch-browser-samples.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: the browser lane's shard record.
    harness_test(
        name = "dispatch_browser_shard_record_test",
        src = "dispatch-browser-shard-record.test.sh",
        data = [
            "dispatch-browser-run-identity.sh",
            "dispatch-browser-shard-record.sh",
            "dispatch-browser-shard-suite.sh",
            "dispatch-browser-shard-suite.test.sh",
            "dispatch-browser-store-prepare.sh",
            "test-lib.sh",
            "//bazel/sh:checkout.sh",
            "//bazel/tools:with-tools.sh",
            "//packages/envoy/internal/tests3:one-collection.sh",
            "//scripts/e2e/lib:process-tree.sh",
        ],
    )
