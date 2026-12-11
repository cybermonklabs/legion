"""Copies native graph answers into declared inputs without retaining the producer path."""

# Source CI deadlines in .github/workflows/ci-job-lint.yaml: the image checker has no
# step timeout and shares the 30-minute job limit; the CI graph cases have a 10-minute
# step timeout; test-inventory has a 2-minute step timeout. A combined preparation/test
# caller must preserve those budgets across both phases, not grant each phase a new one.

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
    for entry in directory.readdir():
        if entry.basename.startswith("."):
            fail("unpublished record entry " + entry.basename)
        for part in entry.readdir():
            if part.basename.startswith("."):
                fail("unpublished record part " + part.basename)
            rctx.file("records/%s/%s" % (entry.basename, part.basename), rctx.read(part), executable = False, legacy_utf8 = False)
    rctx.file("BUILD.bazel", 'filegroup(name = "records", srcs = glob(["records/**"]), visibility = ["//visibility:public"])\nexports_files(["root"])\n')

graph_records = repository_rule(implementation = _graph_records_impl)
