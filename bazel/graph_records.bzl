"""Copies native graph answers into declared inputs without retaining the producer path."""

# A graph unit's step limit, or the job's when absent, covers preparation, the native test and
# the final gate; each graph_audit_test's native timeout is no shorter than that limit.

# Preparation reads this literal with Python ast; graph_audit_test uses the same argv.
# Keep each check's command here so recording and replay cannot select different cases.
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
    for checker in directory.readdir():
        if checker.basename.startswith("."):
            fail("unpublished record checker " + checker.basename)
        for entry in checker.readdir():
            if entry.basename.startswith("."):
                fail("unpublished record entry " + entry.basename)
            for part in entry.readdir():
                if part.basename.startswith("."):
                    fail("unpublished record part " + part.basename)
                rctx.file("records/%s/%s/%s" % (checker.basename, entry.basename, part.basename), rctx.read(part), executable = False, legacy_utf8 = False)
    rctx.file("BUILD.bazel", 'filegroup(name = "records", srcs = glob(["records/**"]), visibility = ["//visibility:public"])\nexports_files(["root"])\n')

graph_records = repository_rule(implementation = _graph_records_impl)
