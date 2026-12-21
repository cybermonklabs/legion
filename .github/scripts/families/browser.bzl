"""The Dispatch browser lane's scripts: its run reads, identity, preparation, blobs, rows, samples
and shard records.

Each is a target of //.github/scripts: its BUILD.bazel calls browser_targets()."""

load("//bazel/sh:defs.bzl", "harness_test")
load("//bazel/tools:defs.bzl", "tool_harness_test")

def browser_targets():
    """Declares the targets."""
    # Job test-arm64: the browser lane's run reads. Its negative control traces the read with the
    # declared strace, which traces only the drive it starts and that drive's children, and its
    # stand-in timeout kills the script's wrapper, its own parent, through $PPID: neither reaches
    # past the sandbox, and no case reaches the network. A rate-limit case reads the clock to set a
    # reset time and checks the wait the script asks for: exclusive, so Bazel runs it alone. The
    # reads and the stand-in gh read JSON with the declared jq.
    tool_harness_test(
        name = "dispatch_browser_run_reads_test",
        src = "dispatch-browser-run-reads.test.sh",
        data = [
            "dispatch-browser-run-reads.sh",
            "gh-read.sh",
            "test-lib.sh",
            "testdata/gh-read/api-404.stderr",
            "testdata/gh-read/pages-json-404-slurp.stderr",
        ],
        tags = ["exclusive"],
        tools = [
            "jq",
            "strace",
        ],
    )

    # Run metadata reaches an executed browser target without changing its action key.
    harness_test(
        name = "dispatch_browser_run_identity_test",
        src = "dispatch-browser-run-identity.test.sh",
        data = [
            "dispatch-browser-run-identity.sh",
            "test-lib.sh",
        ],
    )

    # A Playwright target reads the contracts bundle and generated documents it declares, put where
    # the checkout resolves them before its command runs.
    harness_test(
        name = "dispatch_browser_contracts_test",
        src = "dispatch-browser-contracts.test.sh",
        data = [
            "dispatch-browser-contracts.sh",
            "test-lib.sh",
        ],
    )

    # The browser preparation script prepares only the host inputs its selected targets need. It
    # reads the leg's entry of the manifest with the declared jq.
    tool_harness_test(
        name = "dispatch_e2e_prepare_test",
        src = "dispatch-e2e-prepare.test.sh",
        data = [
            "dispatch-e2e-prepare.sh",
            "test-lib.sh",
        ],
        tools = ["jq"],
    )

    # Job test-arm64: the browser lane's blob attempt selection.
    harness_test(
        name = "dispatch_browser_latest_blobs_test",
        src = "dispatch-browser-latest-blobs.test.sh",
        data = [
            "dispatch-browser-latest-blobs.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: the browser lane's reading of its rows. Cases read the browser lane's
    # workflow. The reading and its cases read JSON with the declared jq.
    tool_harness_test(
        name = "dispatch_browser_reading_rows_test",
        src = "dispatch-browser-reading-rows.test.sh",
        data = [
            "dispatch-browser-reading-leg-exits.sh",
            "dispatch-browser-reading-leg-exits.test.sh",
            "dispatch-browser-reading-rows.sh",
            "test-lib.sh",
            "//:.github/workflows/dispatch-browser.yaml",
        ],
        tools = ["jq"],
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

