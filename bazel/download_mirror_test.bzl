"""Tests of the URLs that bazel/dispatch_release_sources.bzl gives a download, with a mirror and without one."""

load("@bazel_skylib//lib:unittest.bzl", "analysistest", "asserts", "unittest")
load("//bazel/sh:command_result.bzl", "command_rule_test")
load(":download_mirror.bzl", "mirror_base", "mirrored_urls")

_NAME = "LEGION_DOWNLOAD_MIRROR_PREFIX"

_ORIGIN = "https://github.com/cybermonklabs/legion/releases/download/dispatch-ci-inputs-0/a.tar.zst"

def _mirrored_urls_test_impl(ctx):
    env = unittest.begin(ctx)
    asserts.equals(env, [_ORIGIN], mirrored_urls(mirror_base(_NAME, ""), _ORIGIN), "the URLs without a mirror")
    asserts.equals(
        env,
        ["http://pkg-cache.example/github.com/cybermonklabs/legion/releases/download/dispatch-ci-inputs-0/a.tar.zst", _ORIGIN],
        mirrored_urls(mirror_base(_NAME, "http://pkg-cache.example/"), _ORIGIN),
        "the URLs with a mirror",
    )
    for base in [
        "https://pkg-cache.example:8443/",
        "http://10.0.0.1/downloads/",
        "http://pkg-cache.pkg-cache.svc:65535/",
        "http://%s.example/a-b/c_d.e~f/" % ("a" * 63),
    ]:
        asserts.equals(env, base, mirror_base(_NAME, base), "the base %s" % base)
    return unittest.end(env)

mirrored_urls_test = unittest.make(_mirrored_urls_test_impl)

def _mirror_base_subject_impl(ctx):
    mirror_base(_NAME, ctx.attr.value)
    return []

_mirror_base_subject = rule(implementation = _mirror_base_subject_impl, attrs = {"value": attr.string()})

def _refusal_test_impl(ctx):
    env = analysistest.begin(ctx)
    asserts.expect_failure(env, "%s=%r: give a mirror's base URL" % (_NAME, ctx.attr.value))
    return analysistest.end(env)

_refusal_test = analysistest.make(_refusal_test_impl, expect_failure = True, attrs = {"value": attr.string()})

def mirror_base_refusal_tests(name, values, **kwargs):
    """For each case of `values`, a test `<name>_<case>_test` that mirror_base refuses its value."""

    # The analysis test's script writes no report, so command_rule_test runs it and writes a command report.
    for case, value in values.items():
        subject = "%s_%s_subject" % (name, case)
        _mirror_base_subject(name = subject, value = value, tags = ["manual"])
        command_rule_test(_refusal_test, name = "%s_%s_test" % (name, case), target_under_test = ":" + subject, value = value, **kwargs)
