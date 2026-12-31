"""A test that a target keeps a tag after its macro and test_tags set its tags."""

load("@bazel_skylib//lib:unittest.bzl", "analysistest", "asserts")

_TagsInfo = provider(doc = "The tags of a target as Bazel holds them.", fields = ["tags"])

def _tags_aspect_impl(_target, ctx):
    return [_TagsInfo(tags = ctx.rule.attr.tags)]

_tags_aspect = aspect(implementation = _tags_aspect_impl)

def _keeps_tag_test_impl(ctx):
    env = analysistest.begin(ctx)
    target = analysistest.target_under_test(env)
    tags = target[_TagsInfo].tags
    asserts.true(env, ctx.attr.tag in tags, "%s has the tags %s, which lack %s" % (target.label, tags, ctx.attr.tag))
    return analysistest.end(env)

keeps_tag_test = analysistest.make(
    _keeps_tag_test_impl,
    attrs = {"tag": attr.string(mandatory = True, doc = "The tag the target must hold.")},
    doc = "Fails when the target under test does not hold the tag. test_tags drops a caller's no-remote-exec, and a macro can drop others, so the test reads the tags Bazel holds, not the ones the BUILD file lists.",
    extra_target_under_test_aspects = [_tags_aspect],
)
