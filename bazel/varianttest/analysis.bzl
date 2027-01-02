"""link_variant and the rules on it refuse what a variant would silently lack."""

load("@bazel_skylib//lib:unittest.bzl", "analysistest", "asserts")
load("@rules_go//go:def.bzl", "GoInfo")
load("//bazel:case_rules.bzl", "analysis_case_rule", "case_end", "case_target_actions")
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
    return case_end(env)

refused_test = analysis_case_rule(
    _refused_impl,
    attrs = {"message": attr.string(mandatory = True, doc = "What the refusal says.")},
    expect_failure = True,
)

def _archive_debug_info_impl(ctx):
    env = analysistest.begin(ctx)
    compiles = [action for action in case_target_actions(env) if action.mnemonic == "GoCompilePkg"]
    asserts.equals(env, 1, len(compiles))
    for action in compiles:
        flags = action.argv[action.argv.index("-gcflags") + 1].split(" ")
        asserts.equals(env, ctx.attr.stripped and not ctx.configuration.coverage_enabled, "-dwarf=false" in flags, "Go archive flags: %s" % flags)
    return case_end(env)

def _archive_debug_info_test(stripped):
    return analysis_case_rule(
        _archive_debug_info_impl,
        attrs = {"stripped": attr.bool(default = stripped)},
        config_settings = {
            "//command_line_option:compilation_mode": "fastbuild",
            "//command_line_option:strip": "always" if stripped else "never",
            str(Label("@rules_go//go/config:race")): False,
            str(Label("@rules_go//go/config:debug")): False,
            str(Label("@rules_go//go/config:msan")): False,
            str(Label("@rules_go//go/config:linkmode")): "normal",
            str(Label("@rules_go//go/config:pgoprofile")): str(Label("@rules_go//go/config:empty")),
            str(Label("@rules_go//go/config:gc_goopts")): [],
        },
    )

stripped_archive_test = _archive_debug_info_test(True)
unstripped_archive_test = _archive_debug_info_test(False)
