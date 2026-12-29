"""link_variant and the rules on it refuse what a variant would silently lack."""

load("@bazel_skylib//lib:unittest.bzl", "analysistest", "asserts")
load("@rules_go//go:def.bzl", "GoInfo")
load("//bazel/go:variant.bzl", "go_variant_rule", "link_variant", "program_attr")

def _variant_impl(ctx):
    return [DefaultInfo(files = depset([link_variant(ctx, "variant", ctx.attr.program, ctx.attr.library)]))]

variant = go_variant_rule(
    _variant_impl,
    attrs = {
        "library": attr.label(mandatory = True, providers = [GoInfo], doc = "The package to compile again, unchanged."),
        "program": program_attr(doc = "The program to link again."),
    },
    doc = "A program linked again with one package compiled again.",
)

def _refused_impl(ctx):
    env = analysistest.begin(ctx)
    asserts.expect_failure(env, ctx.attr.message)
    return analysistest.end(env)

refused_test = analysistest.make(
    _refused_impl,
    attrs = {"message": attr.string(mandatory = True, doc = "What the refusal says.")},
    expect_failure = True,
)
