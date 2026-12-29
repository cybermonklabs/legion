"""Checks that the operator CLI does not link the harness on any release platform.

Each test lists the CLI's dependencies through go_legion_release, using the module cache and
platforms declared by @legion_release_modules.
"""

load("@legion_release_modules//:platforms.bzl", "PLATFORMS")
load("//bazel/go:defs.bzl", "go_test")
load("//bazel/go:module_proxy.bzl", "go_import_skeleton")

def harness_boundary_tests():
    """Declare one dependency check per release platform, without linking the CLI test binary."""
    go_import_skeleton(
        name = "release_import_skeleton",
        srcs = ["//packages/daemon:legion_go_srcs"],
        visibility = ["@legion_release_modules//:__pkg__"],
    )
    for platform in PLATFORMS:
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
            env = {"LEGION_TEST_DEPENDENCY_TARGET": platform},
            tools = ["go_legion_release", "source_tree"],
            deps = [
                "//packages/daemon/internal/testwait",
                "//packages/envoy/testcheckout",
                "//packages/envoy/testgo",
            ],
        )
