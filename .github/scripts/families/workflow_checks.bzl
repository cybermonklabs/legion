"""The workflow file check (check-workflow-files.sh), its rules' harnesses, and actionlint.

Each is a target of //.github/scripts: its BUILD.bazel calls workflow_checks_targets()."""

load("//bazel/sh:defs.bzl", "harness_test", "step_test")

# What check-workflow-files.sh imports and runs from beside its own file (its `scripts`): rules 7,
# 10, 12 to 14, 18 and 19 (postgres_service_steps.py, bun_test_steps.py and ci_workflow_rules.py),
# the modules they read, rule 7's command line (postgres-service-settings.sh), and the fill
# producer whose platforms verb rule 14 runs for ci-caches.yaml's dynamic matrix
# (bazel/cache-fill.sh). Every target that runs the check names this one list, so a module the
# check imports later is declared for all of them at once.
_WORKFLOW_CHECK_MODULES = [
    "bun_test_record.py",
    "bun_test_steps.py",
    "workflow_conditions.py",
    "workflow_expressions.py",
    "ci_workflow_rules.py",
    "postgres-service-settings.sh",
    "postgres_service_steps.py",
    "workflow_paths.py",
    "//:github_workflows",
    "//bazel:cache-fill.sh",
]

def workflow_checks_targets():
    """Declares the targets."""
    harness_test(
        name = "workflow_paths_test",
        src = "workflow_paths.test.sh",
        data = [
            "test-lib.sh",
            "workflow_paths.py",
        ],
    )

    harness_test(
        name = "check_workflow_files_test",
        src = "check-workflow-files.test.sh",
        data = _WORKFLOW_CHECK_MODULES + [
            "check-workflow-files.sh",
            "test-lib.sh",
        ],
    )

    harness_test(
        name = "ci_workflow_rules_test",
        src = "ci-workflow-rules.test.sh",
        data = _WORKFLOW_CHECK_MODULES + [
            "check-workflow-files.sh",
            "test-lib.sh",
        ],
    )

    harness_test(
        name = "bun_test_steps_test",
        src = "bun_test_steps.test.sh",
        data = _WORKFLOW_CHECK_MODULES + [
            "check-workflow-files.sh",
            "test-lib.sh",
            "//.github/actions/bun-test-reports-upload:action.yml",
        ],
    )

    harness_test(
        name = "check_workflow_files",
        src = "check-workflow-files.sh",
        data = _WORKFLOW_CHECK_MODULES + [
            ":all_files",
            "//:dispatch_spec",
            "//.github/actions:tree",
        ],
    )

    # Job test-arm64: actionlint over every workflow file, a docker run of the actionlint copy
    # .github/ci-images.yaml's actionlint row names, with .github/actionlint.yaml, over the
    # checkout. ACTIONLINT_IMAGE is that copy's digest reference: a change of that row's digest
    # changes this reference too.
    step_test(
        name = "actionlint",
        command = [
            "bash",
            "-c",
            "docker run --rm -e SHELLCHECK_OPTS=--severity=warning -v \"$$PWD:/repo\" -w /repo \"$$ACTIONLINT_IMAGE\" " +
            "-verbose -format '{{range $$err := .}}::error file={{$$err.Filepath}},line={{$$err.Line}},col={{$$err.Column}}::" +
            "{{$$err.Filepath}}:{{$$err.Line}}:{{$$err.Column}}: {{$$err.Message}} [{{$$err.Kind}}]\\n{{end}}'",
        ],
        data = [
            "//:.github/actionlint.yaml",
            "//:github_workflows",
            "//.github/actions:tree",
        ],
        env = {"ACTIONLINT_IMAGE": "ghcr.io/cybermonklabs/legion/ci@sha256:b1934ee5f1c509618f2508e6eb47ee0d3520686341fec936f3b79331f9315667"},
        tags = [
            "no-sandbox",
            "requires-network",
        ],
    )
