"""all_files(), which bazel/go/defs.bzl re-exports and the Go rules call, with the helpers only it
calls.

It is apart from bazel/go/defs.bzl because bazel-diff hashes each target with the text, not the
loads, of each .bzl file on its instantiation stack. A target that all_files() declares, such as a
package's sleep_rule_files, sleep_rule_listed and sleep_rule, then does not have defs.bzl on its
stack, unless a macro that stays there, such as go_test, made the call that declares it.
"""

load("//bazel/go:gofmt.bzl", "daemon_source_checks")
load("//bazel/go:srcs.bzl", "go_srcs")
load("//bazel/go:vet.bzl", "vet_module", "vet_tag_files", "vet_targets")
load("//packages/envoy:source_checks.bzl", "envoy_source_checks")
<<<<<<< b53923a521d6c9d8d8dc287b1eeb5b54ace4350b
<<<<<<< refs/keep/prep35
load("//packages/envoy/internal/lint/testsleep:defs.bzl", SLEEP_LIST = "LIST")
=======
load("//packages/envoy/internal/lint/testsleep:defs.bzl", "go_sleep_test", SLEEP_LIST = "LIST")
>>>>>>> refs/keep/g13
=======
load("//packages/envoy/internal/lint/testsleep:defs.bzl", "go_sleep_test", SLEEP_LIST = "LIST")
>>>>>>> refs/keep/mainnow
load("//packages/test-fixtures/sleep-rule:sleep_rule.bzl", "sleep_rule_test")
load("//tools:source_checks.bzl", "tools_source_checks")

def all_files(include_sleep_rule = True, exclude = []):
    """Declare a package's local filegroups and source checks, excluding the given paths."""
    graph_only = ["test-case-exceptions.tsv"] if native.package_name() == "bazel" else []
    if not native.existing_rule("all_files"):
        native.filegroup(
            name = "all_files",
            srcs = native.glob(["**"], exclude = exclude + graph_only),
            visibility = ["//visibility:public"],
        )
    if not native.existing_rule("gazelle_files"):
        native.filegroup(
            name = "gazelle_files",
            srcs = native.glob(
                [
                    "**/*.MODULE.bazel",
                    "**/*.S",
                    "**/*.c",
                    "**/*.cc",
                    "**/*.cpp",
                    "**/*.cxx",
                    "**/*.go",
                    "**/*.h",
                    "**/*.hh",
                    "**/*.hpp",
                    "**/*.hxx",
                    "**/*.m",
                    "**/*.mm",
                    "**/*.proto",
                    "**/*.s",
                    "**/BUILD",
                    "**/BUILD.bazel",
                    "**/default.pgo",
                    "**/go.mod",
                ],
                exclude = ["**/testdata/**/*.go"] + exclude,
                allow_empty = True,
            ),
            visibility = ["//:__pkg__"],
        )
<<<<<<< b53923a521d6c9d8d8dc287b1eeb5b54ace4350b
<<<<<<< refs/keep/prep35
=======
    if not native.existing_rule("go_sleep_test"):
        go_sleep_test()
>>>>>>> refs/keep/g13
=======
    if not native.existing_rule("go_sleep_test"):
        go_sleep_test()
>>>>>>> refs/keep/mainnow
    if not native.existing_rule("go_files"):
        native.filegroup(
            name = "go_files",
            srcs = native.glob(["**/*.go"], exclude = ["**/*_test.go"] + exclude, allow_empty = True),
            visibility = ["//visibility:public"],
        )
    if not native.existing_rule("go_import_files"):
        native.filegroup(
            name = "go_import_files",
            srcs = native.glob(["**/*.go", "**/go.mod"], exclude = exclude, allow_empty = True),
            visibility = ["//visibility:public"],
        )
        _go_tree_srcs(
            name = "go_tree_srcs",
            visibility = ["//visibility:public"],
        )
        _vet_package_inputs()
    if not native.existing_rule("go_sleeps"):
        native.filegroup(
            name = "go_sleeps",
            srcs = native.glob([SLEEP_LIST], allow_empty = True),
            visibility = ["//visibility:public"],
        )
<<<<<<< refs/keep/prep35
    if not native.existing_rule("architecture_files"):
        native.filegroup(
            name = "architecture_files",
            srcs = native.glob(["**/ARCHITECTURE.md"], allow_empty = True),
            visibility = ["//:__pkg__"],
        )
=======
>>>>>>> refs/keep/g13
    if include_sleep_rule and not native.existing_rule("sleep_rule"):
        sleep_rule_test()
    daemon_source_checks()
    envoy_source_checks()
    if (native.package_name() == "tools" or native.package_name().startswith("tools/")) and not native.existing_rule("tools_gofmt_test"):
        tools_source_checks()

def _vet_package_inputs():
    package = native.package_name()
    module = vet_module(package)
    if not module:
        return
    vet_tag_files()
    nested = [path[:-len("go.mod")] for path in native.glob(["**/go.mod"], allow_empty = True) if path != "go.mod"]
    vet_targets(
        name = "vet_inputs",
        children = [
            "//" + package + "/" + sub + ":vet_inputs_tree"
            for sub in native.subpackages(include = ["**"], allow_empty = True)
            if vet_module(package + "/" + sub) == module and not any([sub.startswith(other) for other in nested])
        ],
        visibility = ["//" + module + ":__subpackages__"],
    )

def _go_tree_srcs_impl(name, visibility):
    rules = native.existing_rules().values()
    binaries = sorted([rule["name"] for rule in rules if rule["kind"] == "go_binary" and not rule.get("testonly")])
    libraries = sorted([rule["name"] for rule in rules if rule["kind"] == "go_library" and not rule.get("testonly")])
    targets = binaries or libraries
    if not targets:
        native.filegroup(name = name, visibility = visibility)
        return
    go_srcs(
        name = name,
        deps = [":" + target for target in targets],
        visibility = visibility,
    )

_go_tree_srcs = macro(
    implementation = _go_tree_srcs_impl,
    finalizer = True,
    doc = "The go_srcs over the package's go_binary targets, or its go_library targets without one.",
)
