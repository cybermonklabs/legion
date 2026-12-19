"""The Dispatch browser lane's scripts: its run reads, identity, preparation and samples.

Each is a target of //.github/scripts: its BUILD.bazel calls browser_targets()."""

load("//bazel/sh:defs.bzl", "harness_test")

def browser_targets():
    """Declares the targets."""
    # Job test-arm64: the browser lane's run reads. strace traces the immediate-answer control:
    # no-sandbox, so ptrace can observe it.
    harness_test(
        name = "dispatch_browser_run_reads_test",
        timeout = "moderate",  # longest passing run in CI 2026-12-13 to 18: 47.0 s
        src = "dispatch-browser-run-reads.test.sh",
        data = [
            "dispatch-browser-run-reads.sh",
            "gh-read.sh",
            "test-lib.sh",
            "testdata/gh-read/api-404.stderr",
            "testdata/gh-read/pages-json-404-slurp.stderr",
        ],
        tags = ["no-sandbox"],
    )

    # Run metadata reaches an executed browser target without changing its action key.
    harness_test(
        name = "dispatch_browser_run_identity_test",
        timeout = "moderate",  # main's timeout kept: its package changed after the measurement, and no run has passed the current tree
        src = "dispatch-browser-run-identity.test.sh",
        data = [
            "dispatch-browser-run-identity.sh",
            "test-lib.sh",
        ],
    )

    # The browser preparation script prepares only the host inputs its selected targets need.
    harness_test(
        name = "dispatch_e2e_prepare_test",
        timeout = "moderate",  # main's timeout kept: its package changed after the measurement, and no run has passed the current tree
        src = "dispatch-e2e-prepare.test.sh",
        data = [
            "dispatch-e2e-prepare.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: the browser lane's memory and CPU sampler.
    harness_test(
        name = "dispatch_browser_samples_test",
        timeout = "moderate",  # main's timeout kept: its package changed after the measurement, and no run has passed the current tree
        src = "dispatch-browser-samples.test.sh",
        data = [
            "dispatch-browser-samples.sh",
            "test-lib.sh",
        ],
    )
