"""The control must refuse metadata that does not match its selected test."""

load("@bazel_skylib//lib:unittest.bzl", "analysistest", "asserts")

def _metadata_mismatch_impl(ctx):
    env = analysistest.begin(ctx)
    asserts.expect_failure(env, "env differs from")
    return analysistest.end(env)

metadata_mismatch_test = analysistest.make(_metadata_mismatch_impl, expect_failure = True)
