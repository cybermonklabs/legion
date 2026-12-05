"""The golden of the tool-row reader: //bazel/bun:tool_row_test.

repositories.bzl's _tool_row reads a row of .github/ci-tools.yaml line by line for the repository
rules, and tools/bazelci/pins's ParseRows reads the same rows for bazel-pins. Both are held to one
golden: this test reads tools/bazelci/pins/testdata/rows.yaml with _tool_row and checks each row
rows.golden.json names against the fields it lists there, which is what that package's
TestRowsGolden checks of ParseRows over the same two files (@tool_row_fixture, which MODULE.bazel
makes from them).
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

# The test rule; bazel/bun/BUILD.bazel declares its one target, tool_row_test.
tool_row_test = unittest.make(_golden_test_impl)
