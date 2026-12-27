"""Checks that the operator CLI does not link the harness on any release platform.

Each test lists the CLI's dependencies with go_legion_release (bazel/tools/defs.bzl): the modules
the listing reads are @legion_release_modules//:modcache, which module_cache declares here and a
build action keeps once (bazel/go/module_cache.bzl), so a test's child lists and fetches nothing.
"""

load("//bazel/go:defs.bzl", "go_test")
load("//bazel/go:module_cache.bzl", "go_module_cache")
load("//bazel/go:module_proxy.bzl", "go_import_skeleton")

RELEASE_PLATFORMS = ["linux/amd64", "linux/arm64", "darwin/amd64", "darwin/arm64"]

def harness_boundary_tests():
    """Declare one dependency check per release platform, without linking the CLI test binary."""
    go_import_skeleton(
        name = "release_import_skeleton",
        srcs = ["//packages/daemon:legion_go_srcs"],
        visibility = ["@legion_release_modules//:__pkg__"],
    )
    for platform in RELEASE_PLATFORMS:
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
                "LEGION_TEST_DEPENDENCY_TARGETS": ",".join(RELEASE_PLATFORMS),
            },
            tools = ["go_legion_release", "source_tree"],
            deps = [
                "//packages/daemon/internal/testwait",
                "//packages/envoy/testcheckout",
                "//packages/envoy/testgo",
            ],
        )

def module_cache(name):
    """The module cache of `go list -deps` of cmd/legion and cmd/legiond in packages/daemon, for
    each release platform, over the skeleton harness_boundary_tests declares in this package.
    MODULE.bazel's @legion_release_modules declares it, outside the main repository
    (bazel/go/module_cache.bzl)."""
    go_module_cache(
        name = name,
        skeleton = Label(":release_import_skeleton"),
        module_files = [Label("//:go_work")],
        module = "packages/daemon",
        packages = ["./cmd/legion", "./cmd/legiond"],
        platforms = RELEASE_PLATFORMS,
        visibility = ["//visibility:public"],
    )
