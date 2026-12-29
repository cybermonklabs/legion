load("@@//bazel/go:module_cache.bzl", "go_module_cache")
load(":platforms.bzl", "PLATFORMS")

go_module_cache(
    name = "modcache",
    module = "packages/daemon",
    module_files = ["@@//:go_work"],
    packages = [
        "./cmd/legion",
        "./cmd/legiond",
    ],
    platforms = PLATFORMS,
    skeleton = "@@//packages/daemon/cmd/legion:release_import_skeleton",
    visibility = ["//visibility:public"],
)
