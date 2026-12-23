"""The Dispatch browser lane's scripts: its run reads, identity, preparation, blobs, rows, samples
and shard records.

Each is a target of //.github/scripts: its BUILD.bazel calls browser_targets()."""

load("//bazel/sh:defs.bzl", "harness_test")

def browser_targets():
    """Declares the targets."""
    harness_test(
        name = "dispatch_browser_run_reads_test",
        src = "dispatch-browser-run-reads.test.sh",
        data = [
            "dispatch-browser-run-reads.sh",
            "gh-read.sh",
            "test-lib.sh",
            "testdata/gh-read/api-404.stderr",
            "testdata/gh-read/pages-json-404-slurp.stderr",
        ],
        tags = [
            "cpu:16",
            "exclusive-if-local",
            "no-sandbox",
        ],
    )

    harness_test(
        name = "dispatch_browser_run_identity_test",
        src = "dispatch-browser-run-identity.test.sh",
        data = [
            "dispatch-browser-run-identity.sh",
            "test-lib.sh",
        ],
    )

    harness_test(
        name = "dispatch_e2e_prepare_test",
        src = "dispatch-e2e-prepare.test.sh",
        data = [
            "dispatch-e2e-prepare.sh",
            "test-lib.sh",
        ],
    )

    harness_test(
        name = "dispatch_browser_latest_blobs_test",
        src = "dispatch-browser-latest-blobs.test.sh",
        data = [
            "dispatch-browser-latest-blobs.sh",
            "test-lib.sh",
        ],
    )

    harness_test(
        name = "dispatch_browser_reading_rows_test",
        src = "dispatch-browser-reading-rows.test.sh",
        data = [
            "dispatch-browser-reading-leg-exits.sh",
            "dispatch-browser-reading-leg-exits.test.sh",
            "dispatch-browser-reading-rows.sh",
            "test-lib.sh",
            "//:.github/workflows/dispatch-browser.yaml",
        ],
    )

    harness_test(
        name = "dispatch_browser_samples_test",
        src = "dispatch-browser-samples.test.sh",
        data = [
            "dispatch-browser-samples.sh",
            "test-lib.sh",
        ],
    )
