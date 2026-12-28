"""The server's tests of the request role: its refusal to start, and the build before it beside the issue policy."""

load("//bazel/go:defs.bzl", "anchored", "go_tagged_inner", "go_test_part")
load("//packages/envoy/scripts:defs.bzl", "dispatch_build_test")

REQUEST_ROLE_TESTS = [
    "TestTheServerRefusesToServeRequestsOnTheOwnersStore",
    "TestTheServerRefusesToStartWhereTheRequestRoleHoldsAnOwnersPrivileges",
]

def request_role_tests(binary, data, declare, env):
    """Declares both targets.

    Args:
      binary: the entry of ENVOY_TEST_BINARIES that names the server of this build.
      data: what a scenario of this build beside another reads.
      declare: the variables that name its files.
      env: its environment.
    """
    go_test_part(
        name = "dispatch_request_role_boot_test",
        size = "small",
        timeout = "short",
        of = "dispatch_openapi_document_test",
        args = [
            "-test.run",
            anchored(REQUEST_ROLE_TESTS),
        ],
        data = [":dispatch_test_plain"],
        deadline = 60,
        env = {
            "DISPATCH_TEST_LAZY_TEMPLATES": "1",
            "ENVOY_TEST_BINARIES": json.encode([binary]),
        },
        services = ["postgres"],
        shared = True,
    )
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
            "release-comparison",
            "x86_64",
        ],
        tools = ["bun"],
    )
