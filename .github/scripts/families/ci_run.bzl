"""The machinery of a ci.yaml run: its routes, the targets job's selection, the legs and their
evidence, the graph checks, the change base and fetches, and the Go and Bun records a leg keeps.

Each is a target of //.github/scripts: its BUILD.bazel calls ci_run_targets()."""

load("//bazel/sh:defs.bzl", "harness_test")

def ci_run_targets():
    """Declares the targets."""
    harness_test(
        name = "ci_leg_test",
        src = "ci-leg.test.sh",
        data = [
            "ci-leg.sh",
            "edited-migrations-base.sh",
            "fetch-depth-if-shallow.sh",
            "leg-evidence.sh",
            "test-lib.sh",
            "//tools:bazelci_testdata_leg",
            "//tools/bazelci/cmd/bazel-cache",
        ],
        env = {"CI_LEG_TEST_BAZEL_CACHE": "$(rootpath //tools/bazelci/cmd/bazel-cache)"},
    )

    harness_test(
        name = "leg_evidence_test",
        src = "leg-evidence.test.sh",
        data = [
            "leg-evidence.sh",
            "test-lib.sh",
            "//tools:bazelci_testdata_leg",
        ],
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
            "fetch-depth-if-shallow.sh",
            "postgres-service-settings.sh",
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

    harness_test(
        name = "go_build_tags_test",
        src = "go-build-tags.test.sh",
        data = [
            "go-vet-tool.sh",
            "go_build_tags.py",
            "test-lib.sh",
            "//bazel/go:defs.bzl",
        ],
    )

    harness_test(
        name = "go_name_lists_test",
        src = "go-name-lists.test.sh",
        data = [
            "go_build_tags.py",
            "go_name_lists.py",
            "test-lib.sh",
            "//bazel:bazel_patterns.py",
        ],
    )

    harness_test(
        name = "edited_migrations_base_test",
        src = "edited-migrations-base.test.sh",
        data = [
            "edited-migrations-base.sh",
            "fetch-depth-if-shallow.sh",
            "test-lib.sh",
        ],
    )

    harness_test(
        name = "fetch_depth_if_shallow_test",
        src = "fetch-depth-if-shallow.test.sh",
        data = [
            "fetch-depth-if-shallow.sh",
            "test-lib.sh",
        ],
    )

    harness_test(
        name = "with_legion_base_test",
        src = "with-legion-base.test.sh",
        data = [
            "fetch-depth-if-shallow.sh",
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

    harness_test(
        name = "bun_test_reports_test",
        src = "bun_test_reports.test.sh",
        data = [
            "bun_test_record.py",
            "bun_test_reports.py",
            "bun_test_run.py",
            "test-lib.sh",
            "//:.bun-version",
        ],
    )

    # Job test-arm64: the machine watch. It starts the watch in a user, mount and PID namespace of
    # its own (unshare, setpriv) and mounts tmpfs there, which the sandbox's own namespaces refuse;
    # the job lets unprivileged user namespaces first (sudo sysctl). Under GITHUB_ACTIONS a refused
    # namespace fails the harness rather than skipping it: no-sandbox. It reads only its data, from
    # harness.sh's copy, the kernel's own readings and host programs whose bytes CI keys
    # (LEGION_RUNNER_TOOLS), and no network, so its result is cached (cacheable).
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

    harness_test(
        name = "go_cache_working_set_test",
        src = "go-cache-working-set.test.sh",
        data = [
            "go-cache-working-set.sh",
            "test-lib.sh",
            "//packages/daemon:go.mod",
            "//packages/envoy:go.mod",
        ],
    )

    harness_test(
        name = "workflow_expressions_test",
        src = "workflow-expressions.test.sh",
        data = [
            "edited-migrations-base.sh",
            "fetch-depth-if-shallow.sh",
            "workflow_expression_unit_cases.py",
            "workflow_expressions.py",
            "//:.github/workflows/ci.yaml",
        ],
    )

    harness_test(
        name = "ci_route_test",
        src = "ci-route.test.sh",
        data = [
            "ci-route.sh",
            "ci-targets/targets.py",
            "workflow_expressions.py",
            "//:github_workflows",
        ],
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
        name = "graph_checks_test",
        src = "graph-checks.test.sh",
        data = [
            "graph-checks.sh",
            "test-lib.sh",
        ],
    )

    harness_test(
        name = "graph_inputs_test",
        src = "graph-inputs.test.sh",
        data = [
            "graph_inputs.py",
            "test-lib.sh",
            "//bazel:bazel_patterns.py",
            "//bazel:tree_aggregates.py",
        ],
    )
