"""Check each planted fault against one cached, type-checked clean app."""

load("//bazel/bun:defs.bzl", "API_GENERATED", "bun_script_test")

_CHECK = "e2e/tools/check-planted-fault.sh"


def planted_fault_tests(name, checkpoint, patches, data):
    """Make one test per patch and group them under the existing suite label."""
    if not patches:
        fail("%s: no planted faults to check" % name)
    tests = []
    for patch in patches:
        case = patch.removeprefix("e2e/planted-faults/").removesuffix(".patch").replace("/", "_")
        target = "e2e_planted_fault_" + case
        bun_script_test(
            name = target,
            command = ["bash", "packages/dispatch/" + _CHECK, "packages/dispatch/" + patch],
            data = data + [checkpoint, _CHECK, patch],
            directory = ".",
            overlay = API_GENERATED,
            # Keep the dependency realpaths relative to the workspace, as bun_build does.
            store_in_copy = True,
            tags = ["resources:memory:2600"],
        )
        tests.append(":" + target)
    native.test_suite(name = name, tests = tests)
