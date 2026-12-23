"""Go formatting checks with the source inputs of one Bazel package."""

load("//bazel/tools:defs.bzl", "with_tools_test")

_ENVOY_GOFMT_TAG = "envoy-gofmt"
_OTHER_ROOTS = [
    "packages/daemon",
    "packages/pi-legion",
    "scripts/e2e/lib",
    "tools",
]

def _under(package, root):
    return package == root or package.startswith(root + "/")

def _gofmt_test(name, package, tags = []):
    # Unlike go_files, this glob includes _test.go. It stops at Bazel package boundaries.
    go_files = native.glob(["**/*.go"], allow_empty = True)
    if not go_files:
        return False
    with_tools_test(
        name = name,
        size = "small",
        args = [package],
        data = go_files + ["//:bazel_pins"],
        tags = tags,
        test = "//bazel/go:gofmt_command",
        tools = ["gofmt", "source_tree"],
    )
    return True

def package_gofmt():
    """Register the package's formatting check, if any, and keep Envoy's named suites."""
    package = native.package_name()
    if _under(package, "packages/envoy"):
        if not native.existing_rule("envoy_gofmt_subtree"):
            _envoy_gofmt(package)
    elif any([_under(package, root) for root in _OTHER_ROOTS]) and not native.existing_rule("gofmt_test"):
        _gofmt_test("gofmt_test", package)

def _envoy_gofmt(package):
    tags = [_ENVOY_GOFMT_TAG] + ([] if _under(package, "packages/envoy/infra") else ["x86_64"])
    checks = [":envoy_gofmt_test"] if _gofmt_test("envoy_gofmt_test", package, tags) else []

    native.test_suite(
        name = "envoy_gofmt_subtree",
        # With no own test or subpackage, Bazel's implicit test list must also be empty.
        tags = [_ENVOY_GOFMT_TAG],
        tests = checks + ["//" + package + "/" + sub + ":envoy_gofmt_subtree" for sub in native.subpackages(include = ["**"], allow_empty = True)],
        visibility = ["//packages/envoy:__subpackages__"],
    )
