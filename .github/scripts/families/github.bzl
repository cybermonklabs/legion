"""GitHub reads and posts: gh-read.sh, the pull request payloads, the merge queue's cancel
decisions, the check-run posts and the harness pool's quality report.

Each is a target of //.github/scripts: its BUILD.bazel calls github_targets()."""

load("//bazel/sh:defs.bzl", "harness_test")
load("//bazel/tools:defs.bzl", "tool_harness_test")

def github_targets():
    """Declares the targets."""
    harness_test(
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
            "cpu:16",
            "exclusive-if-local",
        ],
    )

    harness_test(
        name = "harness_pool_test",
        src = "harness-pool.test.sh",
        data = [
            "harness-pool.sh",
            "harness_line_times.py",
            "test-lib.sh",
        ],
    )

    harness_test(
        name = "harness_case_times_test",
        src = "harness_case_times.test.sh",
        data = [
            "harness_case_times.py",
            "test-lib.sh",
        ],
    )

    harness_test(
        name = "ci_ok_browser_rows_test",
        src = "ci-ok-browser-rows.test.sh",
        data = [
            "ci-ok-browser-rows.sh",
            "gh-read.sh",
            "test-lib.sh",
        ],
    )

    harness_test(
        name = "ci_ok_untouched_test",
        src = "ci-ok-untouched.test.sh",
        data = [
            "ci-ok-untouched.sh",
            "gh-read.sh",
            "test-lib.sh",
        ],
    )

    harness_test(
        name = "quality_report_post_test",
        src = "quality-report-post.test.sh",
        data = [
            "gh-read.sh",
            "post-check-run.sh",
            "quality-report-post.sh",
            "test-lib.sh",
        ],
    )

    harness_test(
        name = "post_check_run_test",
        src = "post-check-run.test.sh",
        data = [
            "gh-read.sh",
            "post-check-run.sh",
            "test-lib.sh",
            "testdata/gh-read/check-run-post.stderr",
        ],
    )

    harness_test(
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
    )

    harness_test(
        name = "merge_group_cancels_test",
        src = "merge-group-cancels.test.sh",
        data = [
            "merge-group-cancels.sh",
            "test-lib.sh",
            "//:.github/merge-group-cancels.cases.json",
        ],
    )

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

    harness_test(
        name = "main_bypass_check_test",
        src = "main-bypass-check.test.sh",
        data = native.glob(["testdata/main-bypass-check/**"]) + [
            "ci-route.sh",
            "gh-read.sh",
            "main-bypass-check.sh",
            "test-lib.sh",
            "//:.github/workflows/ci.yaml",
            "//:.github/workflows/main-bypass-check.yaml",
        ],
    )

    harness_test(
        name = "cache_superseded_test",
        src = "cache-superseded.test.sh",
        data = [
            "cache-superseded.sh",
            "gh-read.sh",
            "test-lib.sh",
        ],
    )
