"""The tests that a public Go test leaves out, because a stored pass of each still holds.

The repository @stored_passes holds lists.tsv, a line for each test that a target leaves out: its label, the test's
name and why, with a tab between them. Here the file is empty, so every test runs. The step before Bazel
(tools/incremental/leaveout/before-bazel.sh) gives its own with --override_repository=stored_passes=<dir>.

stored_passes takes the lines of one target into `<name>.tsv`, the test's name and why, which wrapper.sh reads.
Only that file is an input of the test, so the key of a test changes only where its own list changes, and a list
that is not empty gives another key than the full run.
"""

def _stored_passes_repository_impl(rctx):
    rctx.file("BUILD.bazel", 'exports_files(["lists.tsv"])\n')
    rctx.file("lists.tsv", "")

stored_passes_repository = repository_rule(
    implementation = _stored_passes_repository_impl,
    doc = "The repository @stored_passes with no stored pass in it.",
)

def _stored_passes_impl(ctx):
    out = ctx.actions.declare_file(ctx.label.name + ".tsv")
    ctx.actions.run_shell(
        inputs = [ctx.file._lists],
        outputs = [out],
        arguments = [ctx.attr.target, ctx.file._lists.path, out.path],
        command = "LC_ALL=C awk -F '\\t' -v OFS='\\t' -v target=\"$1\" '$1 == target {print $2, $3}' \"$2\" | LC_ALL=C sort > \"$3\"",
        mnemonic = "StoredPasses",
        progress_message = "Listing the stored passes of %{label}",
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles(files = [out]))]

stored_passes = rule(
    implementation = _stored_passes_impl,
    doc = "The tests that the public Go test `target` leaves out: `<name>.tsv`, a line for each, its name and why.",
    attrs = {
        "target": attr.string(mandatory = True, doc = "The label of the public test, as //<package>:<name>."),
        "_lists": attr.label(default = "@stored_passes//:lists.tsv", allow_single_file = True),
    },
)
