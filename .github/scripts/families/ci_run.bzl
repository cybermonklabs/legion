"""The machinery of a ci.yaml run: its routes, the targets job's selection, the legs and their
evidence, the graph checks, the change base and fetches, and the Go and Bun records a leg keeps.

Also the log guard for a step's network commands, the writer of a step's own workflow commands and
the helper that writes its file commands.

Each is a target of //.github/scripts: its BUILD.bazel calls ci_run_targets()."""

load("//bazel/sh:defs.bzl", "harness_test")
load("//bazel/tools:defs.bzl", "tool_harness_test")

CI_LEG_TEST_DATA = [
    "base-tool.sh",
    "ci-leg.sh",
    "dispatch-browser-runtime-inputs.sh",
    "leg-evidence.sh",
    "leg-failed-targets.sh",
    "test-lib.sh",
    "//packages/dispatch:browser_target_rows_reader",
    "//tools:bazelci_testdata_leg",
    "//tools/bazelci/cmd/bazel-cache",
]

CI_LEG_TEST_ENV = {"CI_LEG_TEST_BAZEL_CACHE": "$(rootpath //tools/bazelci/cmd/bazel-cache)"}

def ci_run_targets():
    """Declares the targets."""

    tool_harness_test(
        name = "ci_leg_test",
        src = "ci-leg.test.sh",
        data = CI_LEG_TEST_DATA + [
            "fetch-main-history.sh",
            "//:.github/workflows/ci.yaml",
        ],
        tools = ["bun", "pyyaml"],
        env = CI_LEG_TEST_ENV,
    )

    harness_test(
        name = "ci_graph_test",
        src = "ci-graph.test.sh",
        data = [
            "ci-graph.sh",
            "test-lib.sh",
            "//bazel:bazel_patterns.py",
        ],
    )

    harness_test(
        name = "leg_evidence_test",
        src = "leg-evidence.test.sh",
        data = [
            "leg-evidence.sh",
            "test-lib.sh",
            "//bazel/go:test2json",
            "//tools:bazelci_testdata_leg",
        ],
        env = {"LEG_EVIDENCE_TEST_TEST2JSON": "$(rootpath //bazel/go:test2json)"},
    )

    harness_test(
        name = "daily_report_test",
        src = "daily-report.test.sh",
        data = [
            "daily-report.sh",
            "test-lib.sh",
            "//tools:bazelci_testdata_leg",
            "//tools/bazelci/cmd/bazel-cache",
        ],
        env = {"DAILY_REPORT_TEST_BAZEL_CACHE": "$(rootpath //tools/bazelci/cmd/bazel-cache)"},
    )

    harness_test(
        name = "ci_run_reading_test",
        src = "//bazel/sh:python-unittest.sh",
        args = [
            ".github/scripts",
            "ci_run_reading_test",
        ],
        data = [
            "ci_run_reading.py",
            "ci_run_reading_test.py",
            "//tools/bazelci/cmd/ci-test-results:pinned/ci-reading-v23.py",
        ],
    )

    harness_test(
        name = "leg_selection_test",
        src = "leg_selection.test.sh",
        data = ["leg_selection.py"],
    )

    harness_test(
        name = "postgres_service_settings_test",
        src = "postgres-service-settings.test.sh",
        data = [
            "fetch-main-history.sh",
            "postgres-service-settings.sh",
            "test-lib.sh",
        ],
    )

    harness_test(
        name = "pg_connection_ceiling_test",
        src = "pg-connection-ceiling.test.sh",
        data = [
            "pg-connection-ceiling.sh",
            "test-lib.sh",
        ],
    )

    harness_test(
        name = "select_e2e_proofs_test",
        src = "select-e2e-proofs.test.sh",
        data = [
            "select-e2e-proofs.sh",
            "test-lib.sh",
            "//:.github/e2e-scripts.json",
            "//scripts:e2e_proofs",
        ],
    )

    tool_harness_test(
        name = "named_go_test_test",
        src = "named-go-test.test.sh",
        data = [
            "named-go-test.sh",
            "go_build_tags.py",
            "go_name_lists.py",
            "test-lib.sh",
            "workflow_expressions.py",
            "//:.github/workflows/e2e.yaml",
            "//bazel:bazel_patterns.py",
            "//packages/envoy/scripts:database-skips.sh",
            "//scripts/e2e/lib:daemon-go-events.jq",
            "//scripts/e2e/lib:daemon-go-job-envoy.py",
            "//scripts/e2e/lib:daemon-go-job-run.sh",
            "//scripts/e2e/lib:daemon-go-skip-report.jq",
        ],
        tools = [
            "jq",
            "pyyaml",
        ],
    )

    tool_harness_test(
        name = "go_build_tags_test",
        src = "go-build-tags.test.sh",
        data = [
            "go-vet-tool.sh",
            "go_build_tags.py",
            "test-lib.sh",
            "//bazel/go:defs.bzl",
            "//packages/envoy/scripts:code-rules-vet.sh",
        ],
        tools = ["go_sdk", "jq"],
    )

    tool_harness_test(
        name = "go_name_lists_test",
        src = "go-name-lists.test.sh",
        data = [
            "go_build_tags.py",
            "go_name_lists.py",
            "test-lib.sh",
            "//bazel:bazel_patterns.py",
        ],
        tools = ["go_sdk"],
    )

    harness_test(
        name = "deadline_timeouts_test",
        size = "small",
        src = "//bazel/sh:python-unittest.sh",
        args = [
            ".github/scripts",
            "deadline_timeouts_test",
        ],
        data = [
            "deadline_timeouts.py",
            "deadline_timeouts_test.py",
            "//bazel:bazel_patterns.py",
        ],
    )

    harness_test(
        name = "edited_migrations_base_test",
        src = "edited-migrations-base.test.sh",
        data = [
            "edited-migrations-base.sh",
            "fetch-main-history.sh",
            "test-lib.sh",
        ],
    )

    harness_test(
        name = "with_legion_base_test",
        src = "with-legion-base.test.sh",
        data = [
            "test-lib.sh",
            "with-legion-base.sh",
        ],
    )

    harness_test(
        name = "fetch_main_history_test",
        src = "fetch-main-history.test.sh",
        data = [
            "fetch-main-history.sh",
            "test-lib.sh",
        ],
    )

    tool_harness_test(
        name = "bun_test_reports_test",
        src = "bun_test_reports.test.sh",
        data = [
            "bun_test_record.py",
            "bun_test_reports.py",
            "bun_test_run.py",
            "test-lib.sh",
            "//:.bun-version",
            "//bazel/bun:case-timeout.sh",
            "//bazel/casecap:check",
        ],
        tools = ["bun"],
        env = {"LEGION_WORKFLOW_CASE_CHECKER_RUNFILE": "$(rlocationpath //bazel/casecap:check)"},
    )

    harness_test(
        name = "disk_watch_test",
        src = "disk_watch.test.sh",
        data = [
            "disk_watch.py",
            "test-lib.sh",
        ],
        cacheable = True,
        tags = [
            "no-sandbox",
            "requires-userns",
        ],
    )

    tool_harness_test(
        name = "go_cache_working_set_test",
        src = "go-cache-working-set.test.sh",
        data = [
            "go-cache-working-set.sh",
            "test-lib.sh",
            "//packages/daemon:go.mod",
            "//packages/envoy:go.mod",
        ],
        tools = ["go_sdk"],
    )

    tool_harness_test(
        name = "workflow_expressions_test",
        src = "workflow-expressions.test.sh",
        data = [
            "edited-migrations-base.sh",
            "fetch-main-history.sh",
            "workflow_expressions.py",
            "//:.github/workflows/ci.yaml",
            "//packages/envoy/cmd/dispatch:testdata/merge-bot-runtime/jobs.json",
            "//packages/envoy/internal/contracts:ci_ok.go",
            "//packages/envoy/internal/dispatch/mergebot:ready.go",
            "//packages/envoy/internal/dispatch/mergebot/runner:testdata/native/50944622511/ci.yaml",
        ],
        tools = ["pyyaml"],
    )

    tool_harness_test(
        name = "ci_route_test",
        src = "ci-route.test.sh",
        data = [
            "ci-ok-judge.sh",
            "ci-route.sh",
            "ci-targets/cancel-runs.sh",
            "ci-targets/fake-gh.py",
            "ci-targets/gate.py",
            "ci-targets/gate.sh",
            "ci-targets/pr-state.sh",
            "ci-targets/select.sh",
            "ci-targets/targets.py",
            "gh-read.sh",
            "leg_selection.py",
            "workflow_expressions.py",
            "//.github/actions:tree",
            "//:github_workflows",
            "//packages/envoy/internal/dispatch/mergebot:staging_recovery.go",
            "//packages/envoy/internal/dispatch/mergebot/runner:testdata/native/50944622511/ci.yaml",
        ],
        tools = ["pyyaml"],
    )

    tool_harness_test(
        name = "ci_log_guard_test",
        src = "ci-log-guard.test.sh",
        data = [
            "ci-log-parse.py",
            "test-lib.sh",
            ":ci_log_command",
            "//:github_workflows",
            "//.github/actions:tree",
        ],
        tools = ["pyyaml"],
    )

    harness_test(
        name = "ci_log_command_test",
        src = "ci-log-command.test.sh",
        data = [
            "ci-log-command.test.py",
            "ci-log-parse.py",
            "ci-log-templates.txt",
            "test-lib.sh",
            ":ci_log_command",
        ],
    )

    harness_test(
        name = "ci_log_command_python_test",
        src = "//bazel/sh:python-unittest.sh",
        args = [
            ".github/scripts",
            "ci_log_command_test",
        ],
        data = [
            "ci_log_command_test.py",
            ":ci_log_command",
        ],
    )

    tool_harness_test(
        name = "ci_file_command_test",
        src = "ci-file-command.test.sh",
        data = [
            "ci-file-command.sh",
            "ci-file-command.test.py",
            "ci-log-templates.txt",
            ":ci_log_command",
            "//:github_workflows",
            "//.github/actions:tree",
        ],
        tools = ["pyyaml"],
    )

    harness_test(
        name = "ci_targets_test",
        src = "ci-targets/targets.test.sh",
        data = [
            "ci-targets/impacted.sh",
            "ci-targets/targets.py",
            "//:.bazelrc",
            "//.github/actions/setup-bazel:home_rc",
        ],
    )

    harness_test(
        name = "ci_gate_test",
        src = "ci-targets/gate.test.sh",
        data = [
            "ci-targets/cancel-runs.sh",
            "ci-targets/fake-gh.py",
            "ci-targets/gate.py",
            "ci-targets/gate.sh",
            "ci-targets/pr-state.sh",
            "gh-read.sh",
        ],
    )

    harness_test(
        name = "ci_live_times_test",
        src = "ci-targets/live-times.test.sh",
        data = [
            "ci-targets/live-times.sh",
            "test-lib.sh",
        ],
    )

    harness_test(
        name = "graph_checks_test",
        src = "graph-checks.test.sh",
        data = [
            "graph-checks.sh",
            "test-lib.sh",
        ],
    )

    harness_test(
        name = "check_planted_modes_test",
        src = "check-planted-modes.test.sh",
        data = [
            "check-planted-modes.sh",
            "test-lib.sh",
        ],
    )

    tool_harness_test(
        name = "stamped_binaries_test",
        size = "small",
        src = "stamped-binaries.test.sh",
        data = [
            "stamped_binaries.py",
            "test-lib.sh",
            "//bazel:bazel_patterns.py",
        ],
        tools = ["go_sdk"],
    )

    harness_test(
        name = "graph_inputs_test",
        src = "graph-inputs.test.sh",
        data = [
            "ci-targets/targets.py",
            "graph_inputs.py",
            "test-lib.sh",
            "//bazel:bazel_patterns.py",
        ],
    )
