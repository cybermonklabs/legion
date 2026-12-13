"""Copies native graph answers into declared inputs without retaining the producer path."""

# Preparation reads the same literal argv that graph_audit_test executes during replay.
GRAPH_AUDIT_COMMANDS = {
    "check_image_trigger_paths": ["bash", ".github/scripts/check-image-trigger-paths.sh"],
    "ci_bazel_jobs_graph": [
        "bash",
        ".github/scripts/ci-bazel-jobs.test.sh",
        "every-job-has-a-class",
        "every-step-file-declared",
        "step-directories-declared",
        "ignored-directories-untracked",
        "every-test-target-in-a-unit",
        "tree-aggregates-complete",
        "lock-inputs",
        "pin-inputs",
        "go-name-lists",
    ],
    "test_inventory": ["bash", "bazel/test-inventory.sh"],
}

def _graph_records_impl(rctx):
    rctx.file("root", "")
    source = rctx.getenv("GRAPH_AUDIT_RECORDS")
    if not source:
        rctx.file("BUILD.bazel", 'filegroup(name = "records", srcs = [], visibility = ["//visibility:public"])\nexports_files(["root"])\n')
        return
    directory = rctx.path(source)
    if not directory.exists:
        fail("GRAPH_AUDIT_RECORDS names no directory")
    rctx.watch_tree(directory)
    python = rctx.which("python3")
    if not python:
        fail("graph record validation requires python3 on the Bazel client's PATH")
    # The API forbids zero; the enclosing caller owns cancellation.
    max_execute_timeout = 2147483647
    validated = rctx.execute(
        [python, rctx.path(rctx.attr.validator), "validate-records", source],
        environment = {"PYTHONDONTWRITEBYTECODE": "1"},
        timeout = max_execute_timeout,
    )
    if validated.return_code:
        fail("invalid graph records before transport: " + validated.stderr)
    for checker in directory.readdir():
        # The shared validator checked source symlinks before rctx.read can flatten them.
        for entry in checker.readdir():
            for part in entry.readdir():
                rctx.file("records/%s/%s/%s" % (checker.basename, entry.basename, part.basename), rctx.read(part), executable = False, legacy_utf8 = False)
    rctx.file("BUILD.bazel", 'filegroup(name = "records", srcs = glob(["records/**"]), visibility = ["//visibility:public"])\nexports_files(["root"])\n')

graph_records = repository_rule(
    implementation = _graph_records_impl,
    attrs = {"validator": attr.label(default = Label("//bazel:bazel_patterns.py"), allow_single_file = True)},
)
