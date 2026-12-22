"""Check each planted fault against one cached, type-checked clean app."""

load("//bazel/bun:defs.bzl", "API_GENERATED", "bun_script_test")

def planted_fault_tests(name, patches, command, directory, data):
    """Append each patch's root-relative path to the command listed in BUILD.bazel."""
    if not patches:
        fail("%s: no planted faults to check" % name)
    tests = []
    for patch in patches:
        case = patch.removeprefix("e2e/planted-faults/").removesuffix(".patch").replace("/", "_")
        target = "e2e_planted_fault_" + case
        bun_script_test(
            name = target,
            command = command + ["packages/dispatch/" + patch],
            data = data + [patch],
            directory = directory,
            overlay = API_GENERATED,
            # Keep the dependency realpaths relative to the workspace, as bun_build does.
            store_in_copy = True,
            # An e2e patch runs the e2e program as well as the app program. Reserve
            # the same memory as //packages/dispatch:typecheck_e2e.
            tags = ["resources:memory:3200"],
        )
        tests.append(":" + target)
    native.test_suite(name = name, tests = tests)
