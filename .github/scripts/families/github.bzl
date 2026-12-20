"""GitHub reads and posts: gh-read.sh, the pull request payloads, the merge queue's cancel
decisions, the check-run posts and the harness pool's quality report.

Each is a target of //.github/scripts: its BUILD.bazel calls github_targets()."""

load("//bazel/sh:defs.bzl", "harness_test")
load("//bazel/tools:defs.bzl", "tool_harness_test")

def github_targets():
    """Declares the targets."""
    # Job test-arm64: the wait for a spent API budget and the retry ladder (a stand-in GitHub). It
    # judges real-clock waits against 5 to 10 s windows, which a busy machine breaks: exclusive, so
    # Bazel runs it alone. Its real Runner.Worker case passes over under Bazel, whose server is no
    # child of the step: ci-leg.sh prepare runs that case on its step's shell in the leg that holds
    # this target. The post-check-run.sh and check-pr-text.sh cases read JSON with the declared jq.
    tool_harness_test(
        name = "gh_read_test",
        src = "gh-read.test.sh",
        data = native.glob(["testdata/gh-read/**"]) + [
            "check-pr-text.sh",
            "gh-read-pages-stand-in.py",
            "gh-read-rate-cases.sh",
            "gh-read-response-cases.sh",
            "gh-read-stand-in.py",
            "gh-read.sh",
            "post-check-run.sh",
            "test-lib.sh",
        ],
        tags = [
            "exclusive",
        ],
        tools = ["jq"],
    )

    # Job test-arm64: the harness pool ci.yaml's pr-title job queues its quality report through, and
    # its line stamper.
    harness_test(
        name = "harness_pool_test",
        src = "harness-pool.test.sh",
        data = [
            "harness-pool.sh",
            "harness_line_times.py",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: the reader of the record the harness pool stamps.
    harness_test(
        name = "harness_case_times_test",
        src = "harness_case_times.test.sh",
        data = [
            "harness_case_times.py",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: ci-ok's browser row accounting step (a stand-in gh and a stand-in reader):
    # what it downloads and hands the reader, and the refusals before the reader runs. The step and
    # its test read JSON with the declared jq.
    tool_harness_test(
        name = "ci_ok_browser_rows_test",
        src = "ci-ok-browser-rows.test.sh",
        data = [
            "ci-ok-browser-rows.sh",
            "gh-read.sh",
            "test-lib.sh",
        ],
        tools = ["jq"],
    )

    # Job test-arm64: ci-ok's reading of its own run before its verdict (a stand-in gh and a
    # stand-in merge-bot-check).
    harness_test(
        name = "ci_ok_untouched_test",
        src = "ci-ok-untouched.test.sh",
        data = [
            "ci-ok-untouched.sh",
            "gh-read.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: the quality-report check run's post from a pull request run's artifact (a
    # stand-in gh), and the refusal of an artifact whose provenance names another run, attempt or
    # head. The post reads JSON with the declared jq.
    tool_harness_test(
        name = "quality_report_post_test",
        src = "quality-report-post.test.sh",
        data = [
            "gh-read.sh",
            "post-check-run.sh",
            "quality-report-post.sh",
            "test-lib.sh",
        ],
        tools = ["jq"],
    )

    # Job test-arm64: the one check-run post (a stand-in gh): the refused missing marker and unknown
    # conclusion, the marker and conclusion it posts, and the permanent and transient refusals. The
    # post writes its request with the declared jq.
    tool_harness_test(
        name = "post_check_run_test",
        src = "post-check-run.test.sh",
        data = [
            "gh-read.sh",
            "post-check-run.sh",
            "test-lib.sh",
            "testdata/gh-read/check-run-post.stderr",
        ],
        tools = ["jq"],
    )

    # Job test-arm64: the pull request payload both pr-title checks read (a stand-in gh), and
    # merge-group-entries.sh, the reader of a merge group's range that find-pr-payload.sh runs, on
    # its own; that script runs edited-migrations-base.sh, in a checkout the history step
    # (fetch-main-history.sh) made whole. The payload is read with the declared jq.
    tool_harness_test(
        name = "find_pr_payload_test",
        src = "find-pr-payload.test.sh",
        data = [
            "edited-migrations-base.sh",
            "fetch-main-history.sh",
            "find-pr-payload.sh",
            "gh-read.sh",
            "merge-group-entries.sh",
            "test-lib.sh",
        ],
        tools = ["jq"],
    )

    # Job test-arm64: the merge-group cancel decision, the reference Dispatch's merge-group cancel
    # (packages/envoy/mergegroupcancel) answers alike over the shared table. The decision and its
    # test read their JSON with the declared jq.
    tool_harness_test(
        name = "merge_group_cancels_test",
        src = "merge-group-cancels.test.sh",
        data = [
            "merge-group-cancels.sh",
            "test-lib.sh",
            "//:.github/merge-group-cancels.cases.json",
        ],
        tools = ["jq"],
    )

    # Job test-arm64: the check that the merge queue still holds a run's group (a bare repository
    # served through file://, a stand-in gh), and the steps of ci.yaml that run it, which it reads
    # with the declared PyYAML.
    tool_harness_test(
        name = "group_held_test",
        src = "group-held.test.sh",
        data = [
            "group-held.sh",
            "test-lib.sh",
            "//:github_workflows",
        ],
        tools = ["pyyaml"],
    )

    # Job test-arm64: the main bypass check's decision. Cases read the workflow and recorded
    # histories, and read JSON with the declared jq; they read the workflows with the runner's yq,
    # which no tool declares.
    tool_harness_test(
        name = "main_bypass_check_test",
        src = "main-bypass-check.test.sh",
        data = native.glob(["testdata/main-bypass-check/**"]) + [
            "gh-read.sh",
            "main-bypass-check.sh",
            "test-lib.sh",
            "//:.github/workflows/ci.yaml",
            "//:.github/workflows/main-bypass-check.yaml",
        ],
        tools = ["jq"],
    )

    # Job test-arm64: cache-superseded.sh's commit mode over shared per-platform repository caches,
    # and its build mode over the Dispatch builds' keys, using a stand-in gh on PATH and a bare
    # repository served through file:// for build mode's git reads. It reads the caches' lists with
    # the declared jq.
    tool_harness_test(
        name = "cache_superseded_test",
        src = "cache-superseded.test.sh",
        data = [
            "cache-superseded.sh",
            "gh-read.sh",
            "test-lib.sh",
        ],
        tools = ["jq"],
    )
