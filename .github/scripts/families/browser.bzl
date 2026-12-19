"""The Dispatch browser lane's scripts: its run reads, identity, preparation, blobs, rows, samples
and shard records.

Each is a target of //.github/scripts: its BUILD.bazel calls browser_targets()."""

load("//bazel/sh:defs.bzl", "harness_test")
load("//bazel/tools:defs.bzl", "tool_harness_test")

def browser_targets():
    """Declares the targets."""
    # Job test-arm64: the browser lane's run reads. Its negative control traces the read with strace
    # (ptrace), its stand-in gh kills the script's wrapper, its own grandparent, through
    # /proc/$PPID/stat, and it judges real-clock waits: no-sandbox, and exclusive, so Bazel runs it
    # alone. The calls the trace sees, and whether strace may trace at all, are the kernel's (its
    # release and Yama ptrace scope), which its key holds as LEGION_ID_KERNEL. It runs the declared
    # jq, and the runner's strace, python3 and timeout, which LEGION_PLATFORM keys; with-tools.sh
    # runs it in the cgroup whose egress CI closes (closed-egress), so it reaches no address outside
    # its inputs and its result is cached.
    tool_harness_test(
        name = "dispatch_browser_run_reads_test",
        src = "dispatch-browser-run-reads.test.sh",
        cacheable = True,
        data = [
            "dispatch-browser-run-reads.sh",
            "gh-read.sh",
            "test-lib.sh",
            "testdata/gh-read/api-404.stderr",
            "testdata/gh-read/pages-json-404-slurp.stderr",
        ],
        env_inherit = ["LEGION_ID_KERNEL"],
        tags = [
            "closed-egress",
            "exclusive",
            "no-sandbox",
        ],
        tools = ["jq"],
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

    # The browser preparation script prepares only the host inputs its selected targets need.
    harness_test(
        name = "dispatch_e2e_prepare_test",
        src = "dispatch-e2e-prepare.test.sh",
        data = [
            "dispatch-e2e-prepare.sh",
            "test-lib.sh",
        ],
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
    # workflow.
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
            "dispatch-browser-shard-outputs.sh",
            "dispatch-browser-shard-suite.sh",
            "dispatch-browser-shard-suite.test.sh",
            "dispatch-browser-wait-for-store.sh",
            "test-lib.sh",
            "//bazel/sh:checkout.sh",
            "//bazel/tools:with-tools.sh",
            "//packages/envoy/internal/tests3:one-collection.sh",
            "//scripts/e2e/lib:process-tree.sh",
        ],
    )
