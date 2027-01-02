"""Formatting checks for the Go files of each daemon Bazel package."""

load("//bazel/tools:defs.bzl", "with_tools_test")

_GOFMT_TAG = "daemon-gofmt"

def daemon_source_checks():
    """Register formatting for this daemon package."""
    package = native.package_name()
    if (package != "packages/daemon" and not package.startswith("packages/daemon/")) or native.existing_rule("daemon_gofmt_test"):
        return

    sources = native.glob(["**/*.go"], exclude = ["**/.*.go"], allow_empty = True)
    if sources:
        with_tools_test(
            name = "daemon_gofmt_test",
            size = "small",
            args = [package],
            data = sources,
            tags = [_GOFMT_TAG],
            test = "//packages/daemon:gofmt_command",
            command_case = True,
            tools = ["gofmt", "source_tree"],
        )
