"""The workflow file check (check-workflow-files.sh), its rules' harnesses, and actionlint.

Each is a target of //.github/scripts: its BUILD.bazel calls workflow_checks_targets()."""

load("@bazel_skylib//lib:shell.bzl", "shell")
load("//bazel/sh:defs.bzl", "harness_test")
load("//bazel/tools:defs.bzl", "tool_harness_test", "with_tools_test")

# What check-workflow-files.sh imports and runs from beside its own file (its `scripts`): rules 7,
# 10, 12 to 14 and 18 (postgres_service_steps.py, bun_test_steps.py and ci_workflow_rules.py),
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
    # Job test-arm64: the shared YAML loader.
    harness_test(
        name = "workflow_paths_test",
        timeout = "moderate",  # main's timeout kept: its package changed after the measurement, and no run has passed the current tree
        src = "workflow_paths.test.sh",
        data = [
            "test-lib.sh",
            "workflow_paths.py",
        ],
    )

    # Job test-arm64: the workflow boundary harness, with the size and call limits' boundary
    # controls, which reads the workflows with the declared PyYAML.
    tool_harness_test(
        name = "check_workflow_files_test",
        timeout = "moderate",
        src = "check-workflow-files.test.sh",
        data = _WORKFLOW_CHECK_MODULES + [
            "check-workflow-files.sh",
            "test-lib.sh",
        ],
        tools = ["pyyaml"],
    )

    # Job test-arm64: the workflow file check's rules 12 to 14 and 18, ci_workflow_rules.py's,
    # over fixtures of its own, through the real check-workflow-files.sh.
    harness_test(
        name = "ci_workflow_rules_test",
        timeout = "moderate",
        src = "ci-workflow-rules.test.sh",
        data = _WORKFLOW_CHECK_MODULES + [
            "check-workflow-files.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: the workflow file check's bun test reports rule. A case reads the upload
    # action.
    harness_test(
        name = "bun_test_steps_test",
        timeout = "moderate",  # main's timeout kept: its package changed after the measurement, and no run has passed the current tree
        src = "bun_test_steps.test.sh",
        data = _WORKFLOW_CHECK_MODULES + [
            "check-workflow-files.sh",
            "test-lib.sh",
            "//.github/actions/bun-test-reports-upload:action.yml",
        ],
    )

    # Job test-arm64: every workflow file GitHub can read and its size. It reads every workflow,
    # every action file and every non-test .github/scripts/*.sh (rule 6's helper_reachers search for
    # scripts reaching gh-read.sh), runs postgres-service-settings.sh --command for its rule 7 and
    # bazel/cache-fill.sh platforms for its rule 14, and imports the modules beside it, each
    # declared, so its copy of the runfiles holds every file it reads; a workflow added later is in
    # //:github_workflows' glob, an action in //.github/actions:tree and a script in :all_files.
    harness_test(
        name = "check_workflow_files",
        timeout = "moderate",  # main's timeout kept: its package changed after the measurement, and no run has passed the current tree
        src = "check-workflow-files.sh",
        data = _WORKFLOW_CHECK_MODULES + [
            ":all_files",
            "//.github/actions:tree",
        ],
    )

    # Job test-arm64: actionlint over every workflow file, with .github/actionlint.yaml: the
    # declared actionlint, ShellCheck and Pyflakes (bazel/tools/defs.bzl), the releases the
    # actionlint image of .github/ci-images.yaml carries, so its result is cached until one of them
    # or a declared file changes. actionlint lints the workflows of the git repository it runs in,
    # so it runs in source_tree_git's repository of the declared files (bazel/sh/checkout.sh).
    with_tools_test(
        name = "actionlint",
        timeout = "moderate",
        args = ["--"] + [shell.quote(word) for word in [
            "actionlint",
            "-verbose",
            "-format",
            "{{range $$err := .}}::error file={{$$err.Filepath}},line={{$$err.Line}},col={{$$err.Column}}::" +
            "{{$$err.Filepath}}:{{$$err.Line}}:{{$$err.Column}}: {{$$err.Message}} [{{$$err.Kind}}]\\n{{end}}",
        ]],
        data = [
            "//:.github/actionlint.yaml",
            "//:bazel_pins",
            "//:github_workflows",
            "//.github/actions:tree",
        ],
        env = {"SHELLCHECK_OPTS": "--severity=warning"},
        test = "//bazel/sh:checkout.sh",
        tools = [
            "actionlint",
            "pyflakes",
            "shellcheck",
            "source_tree_git",
        ],
    )
