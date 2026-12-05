"""The analysis test of dispatch_release_source's answer to a pin whose sha256 is not the archive's.

source_mismatch_test: the analysis of target_under_test, the one target of a repository of the
rule, fails with a message holding each string of `expected`.
"""

load("@bazel_skylib//lib:unittest.bzl", "analysistest", "asserts")

def _source_mismatch_test_impl(ctx):
    env = analysistest.begin(ctx)
    for expected in ctx.attr.expected:
        asserts.expect_failure(env, expected)
    return analysistest.end(env)

source_mismatch_test = analysistest.make(
    _source_mismatch_test_impl,
    expect_failure = True,
    attrs = {
        "expected": attr.string_list(
            mandatory = True,
            doc = "Each a part of the message the analysis of target_under_test fails with.",
        ),
    },
)
