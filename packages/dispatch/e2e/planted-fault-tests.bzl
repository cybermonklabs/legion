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
            # A fault can run the app, e2e and web test programs in sequence. Use the
            # largest reservation, from //packages/dispatch:typecheck_test.
            tags = ["resources:memory:4400"],
            tools = ["patch"],
        )
        tests.append(":" + target)
    native.test_suite(name = name, tests = tests)
