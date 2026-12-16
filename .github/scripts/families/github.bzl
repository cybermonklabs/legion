"""GitHub reads and posts: gh-read.sh, the pull request payloads, the merge queue's conflict and
cancel decisions, the check-run posts and the harness pool's quality report.

Each is a target of //.github/scripts: its BUILD.bazel calls github_targets()."""

load("//bazel/sh:defs.bzl", "harness_test")

def github_targets():
    """Declares the targets."""
    # Job test-arm64: the wait for a spent API budget and the retry ladder (a stand-in GitHub). It
    # judges real-clock waits against 5 to 10 s windows, which a busy machine breaks: exclusive, so
    # Bazel runs it alone. Its real Runner.Worker case passes over under Bazel, whose server is no
    # child of the step: ci-leg.sh prepare runs that case on its step's shell in the leg that holds
    # this target.
    harness_test(
        name = "gh_read_test",
        src = "gh-read.test.sh",
        data = native.glob(["testdata/gh-read/**"]) + [
            "gh-read-pages-stand-in.py",
            "gh-read-response-cases.sh",
            "gh-read-stand-in.py",
            "gh-read.sh",
            "test-lib.sh",
        ],
        tags = [
            "exclusive",
            "no-sandbox",
        ],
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
    # what it downloads and hands the reader, and the refusals before the reader runs.
    harness_test(
        name = "ci_ok_browser_rows_test",
        src = "ci-ok-browser-rows.test.sh",
        data = [
            "ci-ok-browser-rows.sh",
            "gh-read.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: the quality-report check run's post from a pull request run's artifact (a
    # stand-in gh), and the refusal of an artifact whose provenance names another run, attempt or
    # head.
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

    # Job test-arm64: the one check-run post (a stand-in gh): the refused missing marker and unknown
    # conclusion, the marker and conclusion it posts, and the permanent and transient refusals.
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

    # Job test-arm64: the pull request payload both pr-title checks read (a stand-in gh), and
    # merge-group-entries.sh, the reader of a merge group's range that find-pr-payload.sh runs, on
    # its own; that script runs edited-migrations-base.sh, which fetches through
    # fetch-depth-if-shallow.sh.
    harness_test(
        name = "find_pr_payload_test",
        src = "find-pr-payload.test.sh",
        data = [
            "edited-migrations-base.sh",
            "fetch-depth-if-shallow.sh",
            "find-pr-payload.sh",
            "gh-read.sh",
            "merge-group-entries.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: the priority pull request conflict check (a fixture git origin; a stand-in
    # gh). On a merge group the check runs merge-group-entries.sh for the group's pull requests,
    # which runs edited-migrations-base.sh, which fetches through fetch-depth-if-shallow.sh.
    harness_test(
        name = "priority_conflicts_test",
        src = "priority-conflicts.test.sh",
        data = [
            "edited-migrations-base.sh",
            "fetch-depth-if-shallow.sh",
            "gh-read.sh",
            "merge-group-entries.sh",
            "priority-conflicts.sh",
            "test-lib.sh",
            "testdata/gh-read/graphql-not-found-remaining-zero.stderr",
        ],
    )

    # Job test-arm64: the merge-group cancel decision.
    harness_test(
        name = "merge_group_cancels_test",
        src = "merge-group-cancels.test.sh",
        data = [
            "merge-group-cancels.sh",
            "test-lib.sh",
            "//:.github/merge-group-cancels.cases.json",
        ],
    )

    # Job test-arm64: the merge queue's cancel acts and their report (a stand-in gh). The harness
    # does not read the shared table. The table is an input so that a change to the shared decision
    # contract also runs these act-level compatibility checks.
    harness_test(
        name = "cancel_started_act_test",
        src = "cancel-started-act.test.sh",
        data = [
            "cancel-started-act.sh",
            "cancel-started-act-workflow-test-lib.sh",
            "gh-read.sh",
            "merge-group-cancels.sh",
            "test-lib.sh",
            "testdata/gh-read/run-list-runs-403.stderr",
            "testdata/gh-read/run-list-runs-404.stderr",
            "testdata/gh-read/run-list-lookup-404.stderr",
            "testdata/gh-read/logs-empty302-404.stderr",
            "//:.github/merge-group-cancels.cases.json",
            "//:.github/workflows/ci.yaml",
            "//:.github/workflows/merge-group-removed.yaml",
        ],
    )

    # Job test-arm64: the act that cancels a pull request's runs of its older heads (a stand-in gh):
    # the runs it cancels and the two heads it spares, with broken copies as controls, its
    # refusals, and the ci.yaml step that runs it.
    harness_test(
        name = "cancel_older_heads_test",
        src = "cancel-older-heads.test.sh",
        data = [
            "cancel-older-heads.sh",
            "cancel-started-act-workflow-test-lib.sh",
            "gh-read.sh",
            "test-lib.sh",
            "//:.github/workflows/ci.yaml",
        ],
    )

    # Job test-arm64: the check and the masks of the CI results secret (placeholder values).
    harness_test(
        name = "ci_results_private_forms_test",
        src = "ci-results-private-forms.test.sh",
        data = [
            "ci-results-private-forms.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: the main bypass check's decision. Cases read the workflow and recorded
    # histories.
    harness_test(
        name = "main_bypass_check_test",
        src = "main-bypass-check.test.sh",
        data = native.glob(["testdata/main-bypass-check/**"]) + [
            "main-bypass-check.sh",
            "test-lib.sh",
            "//:.github/workflows/ci.yaml",
            "//:.github/workflows/main-bypass-check.yaml",
        ],
    )

    # Job test-arm64: cache-superseded.sh's commit mode over shared per-platform repository caches,
    # and its build mode over the Dispatch builds' keys, using a stand-in gh on PATH.
    harness_test(
        name = "cache_superseded_test",
        src = "cache-superseded.test.sh",
        data = [
            "cache-superseded.sh",
            "gh-read.sh",
            "test-lib.sh",
        ],
    )
