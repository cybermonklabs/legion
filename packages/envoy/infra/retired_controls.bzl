load("//bazel/go:defs.bzl", "anchored", "go_test_part")

def retired_controls(of, cases):
    for name, case in cases.items():
        go_test_part(
            name = "retired_control_%s_test" % name,
            of = of,
            args = ["-test.run", anchored([case])],
            env = {"RETIRED_CONTROL": name},
            shared = True,
        )
