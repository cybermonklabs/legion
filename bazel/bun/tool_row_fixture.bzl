"""tool_row_fixture: the golden rows of //bazel/bun:tool_row_test, as a file a test can load.

A Skylib unittest runs while Bazel analyses its target, which reads no file, so this repository
rule reads the two fixture files tools/bazelci/pins's TestRowsGolden reads, testdata/rows.yaml and
testdata/rows.golden.json, and writes their text into @<name>//:rows.bzl as ROWS and GOLDEN. The
test then holds repositories.bzl's _tool_row to the very bytes the Go reader is held to, and an
edit of either file re-runs this rule, since it reads both.
"""

def _tool_row_fixture_impl(rctx):
    rows = rctx.read(rctx.attr.rows)
    golden = rctx.read(rctx.attr.golden)
    rctx.file("rows.bzl", "ROWS = %r\nGOLDEN = %r\n" % (rows, golden))
    rctx.file("BUILD.bazel", "")

tool_row_fixture = repository_rule(
    implementation = _tool_row_fixture_impl,
    attrs = {
        "golden": attr.label(allow_single_file = True, mandatory = True, doc = "The fields each row of rows reads as: tools/bazelci/pins/testdata/rows.golden.json."),
        "rows": attr.label(allow_single_file = True, mandatory = True, doc = "The fixture rows: tools/bazelci/pins/testdata/rows.yaml."),
    },
    doc = "The text of the tool-row golden's two files, as the strings ROWS and GOLDEN of rows.bzl.",
)
