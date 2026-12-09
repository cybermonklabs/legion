"""The golden of the tool-row reader: //bazel/bun:tool_row_test.

repositories.bzl's _tool_row reads .github/ci-tools.yaml line by line for the repository rules.
tools/bazelci/pins's ParseRows reads the same rows for bazel-pins.
Both readers use tools/bazelci/pins/testdata/rows.yaml and rows.golden.json:
this test checks _tool_row against each named row's fields, as TestRowsGolden checks ParseRows.
MODULE.bazel exposes the two fixtures through @tool_row_fixture.
"""

load("@bazel_skylib//lib:unittest.bzl", "asserts", "unittest")
load("@tool_row_fixture//:rows.bzl", "GOLDEN", "ROWS")
load(":repositories.bzl", "tool_row")

def _golden_test_impl(ctx):
    env = unittest.begin(ctx)
    golden = json.decode(GOLDEN)
    asserts.true(env, len(golden) > 0, "rows.golden.json names no row")
    for name in sorted(golden):
        asserts.equals(env, golden[name], tool_row(ROWS, name), "the row %s of tools/bazelci/pins/testdata/rows.yaml" % name)
    return unittest.end(env)

# The test rule; bazel/bun/BUILD.bazel declares its one target, tool_row_test. Its data holds
# //:bazel_pins, the .bazelversion and .bazelrc every test target depends on, so CI's change
# selection reaches it when either changes; the test reads neither, since its asserts run when
# Bazel analyzes it.
tool_row_test = unittest.make(
    _golden_test_impl,
    attrs = {"data": attr.label_list(allow_files = True, doc = "Files the target depends on.")},
)
