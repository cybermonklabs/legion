"""The server's test of the build before it beside the issue policy."""

load("//bazel/go:defs.bzl", "go_tagged_inner")
load("//bazel/go:test_pipeline.bzl", "part_of")
load("//packages/envoy/scripts:defs.bzl", "dispatch_build_test")

def request_role_tests(data, declare, env):
    """Declares the target and its inner test.

    Args:
      data: what a scenario of this build beside another reads.
      declare: the variables that name its files.
      env: its environment.
    """
    go_tagged_inner(
        name = "dispatch_issue_rls_previous_inner",
        of = "dispatch_test",
        data = [
            "//packages/envoy/internal/dispatch/pmdoc:files_testdata_corpus_any_md",
            "//packages/envoy/internal/dispatch/pmdoc:schema/blocks.json",
            "//packages/envoy/internal/dispatch/store:files_migrations_any",
            "//packages/envoy/internal/dispatch/text:testdata/dispatch-href-references.json",
            "//packages/envoy/internal/dispatch/text:testdata/dispatch-text-references.json",
        ],
        tag = "issuerls_previous",
    )
    dispatch_build_test(
        name = "dispatch_issue_rls_previous_test",
        size = "small",
        timeout = "short",
        builds = {"DISPATCH_PREVIOUS_BUILD": "//packages/envoy/scripts:dispatch_previous_release"},
        data = data,
        deadline = 60,
        declare = declare,
        env = dict(
            env,
            DISPATCH_TEST_LAZY_TEMPLATES = "1",
        ),
        inner = ":dispatch_issue_rls_previous_inner",
        services = ["postgres"],
        tag = "issuerls_previous",
        tags = [
            "cpu:4",
            "release-comparison",
            "x86_64",
        ] + part_of("dispatch_test"),
        tools = ["bun"],
    )
