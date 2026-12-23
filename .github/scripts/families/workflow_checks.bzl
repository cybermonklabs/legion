"""The workflow file check (check-workflow-files.sh), its rules' harnesses, and actionlint.

Each is a target of //.github/scripts: its BUILD.bazel calls workflow_checks_targets()."""

load("//bazel/sh:defs.bzl", "step_test")
load("//bazel/tools:defs.bzl", "tool_harness_test")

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
    tool_harness_test(
        name = "workflow_paths_test",
        src = "workflow_paths.test.sh",
        data = [
            "test-lib.sh",
            "workflow_paths.py",
        ],
        tools = ["pyyaml"],
    )

    tool_harness_test(
        name = "check_workflow_files_test",
        src = "check-workflow-files.test.sh",
        data = _WORKFLOW_CHECK_MODULES + [
            "check-workflow-files.sh",
            "test-lib.sh",
        ],
        tools = ["pyyaml"],
    )

    tool_harness_test(
        name = "ci_workflow_rules_test",
        src = "ci-workflow-rules.test.sh",
        data = _WORKFLOW_CHECK_MODULES + [
            "check-workflow-files.sh",
            "test-lib.sh",
        ],
        tools = ["pyyaml"],
    )

    tool_harness_test(
        name = "bun_test_steps_test",
        src = "bun_test_steps.test.sh",
        data = _WORKFLOW_CHECK_MODULES + [
            "check-workflow-files.sh",
            "test-lib.sh",
            "//.github/actions/bun-test-reports-upload:action.yml",
        ],
        tools = ["pyyaml"],
    )

    tool_harness_test(
        name = "check_workflow_files",
        src = "check-workflow-files.sh",
        data = _WORKFLOW_CHECK_MODULES + [
            ":all_files",
            "//.github/actions:tree",
        ],
        tools = ["pyyaml"],
    )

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
