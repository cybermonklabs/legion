"""The workflow file check (check-workflow-files.sh), its rules' harnesses, and actionlint.

Each is a target of //.github/scripts: its BUILD.bazel calls workflow_checks_targets()."""

load("//bazel/tools:defs.bzl", "tool_harness_test", "tool_step_test")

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
    # Job test-arm64: the shared YAML loader, with the declared PyYAML.
    tool_harness_test(
        name = "workflow_paths_test",
        src = "workflow_paths.test.sh",
        data = [
            "test-lib.sh",
            "workflow_paths.py",
        ],
        tools = ["pyyaml"],
    )

    # Job test-arm64: the workflow boundary harness, with the size and call limits' boundary
    # controls, which reads the workflows with the declared PyYAML.
    tool_harness_test(
        name = "check_workflow_files_test",
        src = "check-workflow-files.test.sh",
        data = _WORKFLOW_CHECK_MODULES + [
            "check-workflow-files.sh",
            "test-lib.sh",
        ],
        tools = ["pyyaml"],
    )

    # Job test-arm64: the workflow file check's rules 12 to 14 and 18, ci_workflow_rules.py's,
    # over fixtures of its own, through the real check-workflow-files.sh, which reads them with the
    # declared PyYAML.
    tool_harness_test(
        name = "ci_workflow_rules_test",
        src = "ci-workflow-rules.test.sh",
        data = _WORKFLOW_CHECK_MODULES + [
            "check-workflow-files.sh",
            "test-lib.sh",
        ],
        tools = ["pyyaml"],
    )

    # Job test-arm64: the workflow file check's bun test reports rule. A case reads the upload
    # action. The check reads the workflows with the declared PyYAML.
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

    # Job test-arm64: every workflow file GitHub can read and its size. It reads every workflow,
    # every action file and every non-test .github/scripts/*.sh (rule 6's helper_reachers search for
    # scripts reaching gh-read.sh), runs postgres-service-settings.sh --command for its rule 7 and
    # bazel/cache-fill.sh platforms for its rule 14, and imports the modules beside it, each
    # declared, so its copy of the runfiles holds every file it reads; a workflow added later is in
    # //:github_workflows' glob, an action in //.github/actions:tree and a script in :all_files. It
    # reads them with the declared PyYAML.
    tool_harness_test(
        name = "check_workflow_files",
        src = "check-workflow-files.sh",
        data = _WORKFLOW_CHECK_MODULES + [
            ":all_files",
            "//.github/actions:tree",
        ],
        tools = ["pyyaml"],
    )

    # Job test-arm64: actionlint over every workflow file, with .github/actionlint.yaml: the declared
    # actionlint and the ShellCheck it hands each `run:` body, each the release
    # .github/ci-tools.yaml's row pins (1.7.12 and 0.11.0, the releases the actionlint image of
    # .github/ci-images.yaml carries), first on PATH, run by the runner's bash, whose bytes CI keys
    # (LEGION_RUNNER_TOOLS). It runs in the sandbox, from the tree of its declared files made a git
    # repository (source_tree_git; actionlint finds its project by .git), so a file it does not
    # declare is absent there and Bazel reuses its result on its declared inputs alone. A local
    # reusable workflow it cannot read fails it; a local action it cannot read it skips, as it does
    # in a checkout without that action, and ShellCheck skips a sourced file it cannot read
    # (actionlint excludes SC1091). actionlint skips a linter it cannot find without a word, so the
    # step names the ShellCheck it found and fails where it found none, and turns pyflakes off,
    # which no tool declares and which no `shell: python` step of a workflow needs (the image runs
    # pyflakes, so .github/workflows/workflow-files.yaml's run of it would read a `shell: python`
    # step this one does not). actionlint runs ShellCheck with -x, which reads each file a `run:`
    # body sources (.github/scripts/gh-read.sh, ci-tools.sh), so the scripts of this package are
    # data too.
    tool_step_test(
        name = "actionlint",
        command = [
            "bash",
            "-c",
            "shellcheck=$$(command -v shellcheck) || { echo '::error::actionlint: no shellcheck on PATH, and actionlint would skip it without a word' >&2; exit 1; }; " +
            "SHELLCHECK_OPTS=--severity=warning exec actionlint -shellcheck=\"$$shellcheck\" -pyflakes= " +
            "-verbose -format '{{range $$err := .}}::error file={{$$err.Filepath}},line={{$$err.Line}},col={{$$err.Column}}::" +
            "{{$$err.Filepath}}:{{$$err.Line}}:{{$$err.Column}}: {{$$err.Message}} [{{$$err.Kind}}]\\n{{end}}'",
        ],
        data = [
            ":all_files",
            "//:.github/actionlint.yaml",
            "//:github_workflows",
            "//.github/actions:tree",
        ],
        tools = [
            "actionlint",
            "shellcheck",
            "source_tree_git",
        ],
    )
