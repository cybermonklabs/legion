"""Checks that the operator CLI does not link the harness on any release platform."""

load("//bazel/go:defs.bzl", "go_test")

_RELEASE_PLATFORMS = ["linux/amd64", "linux/arm64", "darwin/amd64", "darwin/arm64"]

def harness_boundary_tests():
    """Declare one dependency check per release platform, without linking the CLI test binary."""
    for platform in _RELEASE_PLATFORMS:
        go_test(
            name = "legion_dependencies_" + platform.replace("/", "_") + "_test",
            size = "small",
            timeout = "short",
            srcs = ["legion_dependencies_test.go"],
            data = [
                "//:.github/go-release-targets.json",
                "//packages/daemon:legion_go_srcs",
            ],
            deadline = 55,
            env = {
                "LEGION_TEST_DEPENDENCY_TARGET": platform,
                "LEGION_TEST_DEPENDENCY_TARGETS": ",".join(_RELEASE_PLATFORMS),
            },
            tools = ["go", "source_tree"],
            deps = [
                "//packages/daemon/internal/testwait",
                "//packages/envoy/testcheckout",
                "//packages/envoy/testgo",
            ],
        )
