"""Tests of the log guard, workflow-command writer and file-command helpers."""

load("//bazel/sh:defs.bzl", "harness_test")
load("//bazel/tools:defs.bzl", "tool_harness_test")

def ci_step_targets():
    # Job test-arm64: ci-log-guard.sh under bash and dash, over a stand-in client that plants each
    # workflow command form on both streams, read in the runner's four stream orders; and each
    # inline copy of the guard that a step of any workflow or action file defines, found with the
    # declared PyYAML, driven the same way, each npm publish step whole, its own workflow commands
    # through the writer beside the guard (ci-log-command). The data holds every workflow and action
    # file.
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

    # Job test-arm64: the step writer, ci-log-command, run alone and through ci-log-command.sh: its
    # frame and escaping, the cut at the one write's limit, the plain command with no token file,
    # and its refusal of a bad token, sink or writer; and each run-step template of
    # ci-log-templates.txt: the writer it embeds is ci-log-command, a planted workflow command on
    # either stream stays inert in each of the runner's read orders (ci-log-parse.py), and each
    # failure of its prelude stops the step before its script runs.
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

    # Job test-arm64: ci_log_command.py's emit: the plain command on standard error with no token
    # file, the framed command on the sink with one, and its refusal of a missing or failed writer.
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

    # Job test-arm64: ci-file-command.sh under bash and dash, its records read with the runner's
    # env and PATH file rules, each refusal beside a control that writes; the real file-command step
    # bodies the test's rows name, with planted values and helper-removed controls; and each write
    # in a step of a workflow or action file in its list of converted files, found with the
    # declared PyYAML. The data names the files the rows and the list read, and no other workflow
    # or action file, so an edit of another does not rerun the test: harness.sh runs it in a copy
    # of its runfiles, where a row or a list entry whose file the data lacks fails.
    tool_harness_test(
        name = "ci_file_command_test",
        src = "ci-file-command.test.sh",
        data = [
            "ci-file-command.sh",
            "ci-file-command.test.py",
            "ci-log-templates.txt",
            "ci-tools-proof.sh",
            ":ci_log_command",
            "//:.github/workflows/tool-fallback.yaml",
        ],
        tools = ["pyyaml"],
    )
