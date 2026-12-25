"""The control runner refuses invocations that would not exercise the intended fault."""

load("@bazel_skylib//lib:unittest.bzl", "analysistest", "asserts")

def _metadata_mismatch_impl(ctx):
    env = analysistest.begin(ctx)
    asserts.expect_failure(env, "env differs from")
    return analysistest.end(env)

metadata_mismatch_test = analysistest.make(_metadata_mismatch_impl, expect_failure = True)

def _shadowed_override_impl(ctx):
    env = analysistest.begin(ctx)
    asserts.expect_failure(env, "which its service runner sets again")
    return analysistest.end(env)

shadowed_override_test = analysistest.make(_shadowed_override_impl, expect_failure = True)
