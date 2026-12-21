"""The Dispatch browser lane's scripts: its run reads, identity, preparation, blobs, rows, samples
and shard records.

Each is a target of //.github/scripts: its BUILD.bazel calls browser_targets()."""

load("//bazel/sh:defs.bzl", "harness_test")

def browser_targets():
    """Declares the targets."""
    # Job test-arm64: the browser lane's run reads. Its negative control traces the read with strace
    # (ptrace), its stand-in gh kills the script's wrapper, its own grandparent, through
    # /proc/$PPID/stat, and it judges real-clock waits: no-sandbox, and exclusive, so Bazel runs it
    # alone.
    harness_test(
        name = "dispatch_browser_run_reads_test",
        timeout = "moderate",  # longest CI run: 47.0 s (earlier runs; 4.8 s in runs 50601219288 50613743207 50622632621 50656501393 50741612783)
        src = "dispatch-browser-run-reads.test.sh",
        data = [
            "dispatch-browser-run-reads.sh",
            "gh-read.sh",
            "test-lib.sh",
            "testdata/gh-read/api-404.stderr",
            "testdata/gh-read/pages-json-404-slurp.stderr",
        ],
        tags = [
            "exclusive",
            "no-sandbox",
        ],
    )

    # Run metadata reaches an executed browser target without changing its action key.
    harness_test(
        name = "dispatch_browser_run_identity_test",
        timeout = "short",  # longest CI run: 0.3 s (runs 50601219288 50613743207 50622632621 50656501393 50741612783)
        src = "dispatch-browser-run-identity.test.sh",
        data = [
            "dispatch-browser-run-identity.sh",
            "test-lib.sh",
        ],
    )

    # The browser preparation script prepares only the host inputs its selected targets need.
    harness_test(
        name = "dispatch_e2e_prepare_test",
        timeout = "short",  # longest CI run: 2.7 s (runs 50601219288 50613743207 50622632621 50656501393 50741612783)
        src = "dispatch-e2e-prepare.test.sh",
        data = [
            "dispatch-e2e-prepare.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: the browser lane's blob attempt selection.
    harness_test(
        name = "dispatch_browser_latest_blobs_test",
        timeout = "short",  # longest CI run: 7.0 s (runs 50601219288 50613743207 50622632621 50656501393 50741612783)
        src = "dispatch-browser-latest-blobs.test.sh",
        data = [
            "dispatch-browser-latest-blobs.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: the browser lane's reading of its rows. Cases read the browser lane's
    # workflow.
    harness_test(
        name = "dispatch_browser_reading_rows_test",
        timeout = "moderate",  # longest CI run: 101.0 s (earlier runs; 17.7 s in runs 50601219288 50613743207 50622632621 50656501393 50741612783)
        src = "dispatch-browser-reading-rows.test.sh",
        data = [
            "dispatch-browser-reading-leg-exits.sh",
            "dispatch-browser-reading-leg-exits.test.sh",
            "dispatch-browser-reading-rows.sh",
            "test-lib.sh",
            "//:.github/workflows/dispatch-browser.yaml",
        ],
    )

    # Job test-arm64: the browser lane's memory and CPU sampler.
    harness_test(
        name = "dispatch_browser_samples_test",
        timeout = "short",  # longest CI run: 13.7 s (runs 50601219288 50613743207 50622632621 50656501393 50741612783)
        src = "dispatch-browser-samples.test.sh",
        data = [
            "dispatch-browser-samples.sh",
            "test-lib.sh",
        ],
    )
