"""The default data of the Go test macros (//bazel/go:defs.bzl), held at load time.

Each macro form (a plain go_test, a wrapped one, a part with data of its own, a shared part, a
tagged test) holds its package's test_files, not its all_files: no BUILD file and no top-level
document. A test that reads one declares it, here :all_files, and keeps it. The tests these
declare check the runfiles when they run (reader_test.go).
"""

load("//bazel/go:defs.bzl", "go_tagged_test", "go_test", "go_test_part")

_READER = "^(TestReadsItsFixture|TestHoldsItsTestFiles|TestHoldsNoBuildFileNorDocument)$$"

def _require(value, message):
    if not value:
        fail("narrow contract: " + message)

def _names(labels):
    return [str(label).rsplit(":", 1)[-1] for label in labels]

def narrow_contract_tests():
    go_test(
        name = "reader_test",
        srcs = [
            "reader_test.go",
            "tagged_test.go",
        ],
        args = ["-test.run", _READER],
    )
    go_test(
        name = "wrapped_reader_test",
        timeout = "moderate",  # holds its 120 s deadline (.github/scripts/deadline_timeouts.py)
        srcs = ["reader_test.go"],
        args = ["-test.run", _READER],
        deadline = 120,
    )
    go_test_part(
        name = "part_reader_test",
        timeout = "moderate",  # holds its 120 s deadline (.github/scripts/deadline_timeouts.py)
        of = "wrapped_reader_test",
        args = ["-test.run", _READER],
        data = ["testdata/fixture.txt"],
    )
    go_test_part(
        name = "inherited_part_test",
        timeout = "moderate",  # holds its 120 s deadline (.github/scripts/deadline_timeouts.py)
        of = "wrapped_reader_test",
        args = ["-test.run", _READER],
    )
    go_tagged_test(
        name = "tagged_reader_test",
        of = "reader_test",
        tag = "narrowtag",
    )
    go_tagged_test(
        name = "tagged_data_test",
        of = "reader_test",
        tag = "narrowtag",
        data = ["testdata/fixture.txt"],
    )
    go_test(
        name = "declared_reader_test",
        srcs = ["reader_test.go"],
        args = ["-test.run", "^TestDeclaredBuildFileAndDocument$$"],
        data = [":all_files"],
    )
    go_test_part(
        name = "declared_part_test",
        timeout = "moderate",  # holds its 120 s deadline (.github/scripts/deadline_timeouts.py)
        of = "wrapped_reader_test",
        args = ["-test.run", "^TestDeclaredBuildFileAndDocument$$"],
        data = [":all_files"],
    )
    go_test(
        name = "shared_reader_test",
        timeout = "moderate",  # holds its 120 s deadline (.github/scripts/deadline_timeouts.py)
        srcs = ["reader_test.go"],
        args = ["-test.run", _READER],
        deadline = 120,
        shared_inner = True,
    )
    go_test_part(
        name = "shared_part_test",
        timeout = "moderate",  # holds its 120 s deadline (.github/scripts/deadline_timeouts.py)
        of = "shared_reader_test",
        args = ["-test.run", _READER],
        shared = True,
    )

    test_files = native.existing_rule("test_files")
    _require(test_files, "the macros declared no test_files in this package")
    held = _names(test_files["srcs"])
    for name in ["BUILD.bazel", "README.md"]:
        _require(name not in held, "test_files holds %s, which no Go test reads by default" % name)
    for name in ["reader_test.go", "tagged_test.go", "testdata/fixture.txt", "testdata/kept.md"]:
        _require(name in held, "test_files lost %s, a file of the package a test may read" % name)
    _require("BUILD.bazel" in _names(native.existing_rule("all_files")["srcs"]), "all_files lost the BUILD file")

    for name in [
        "reader_test",
        "wrapped_reader_test",
        "wrapped_reader_test_inner",
        "part_reader_test",
        "part_reader_test_inner",
        "inherited_part_test",
        "inherited_part_test_inner",
        "tagged_reader_test",
        "tagged_reader_test_inner",
        "tagged_data_test",
        "tagged_data_test_inner",
        "declared_reader_test",
        "declared_part_test",
        "declared_part_test_inner",
        "shared_reader_test",
        "shared_reader_test_inner",
        "shared_part_test",
    ]:
        rule = native.existing_rule(name)
        _require(rule, "no target %s" % name)
        data = _names(rule["data"])
        _require("test_files" in data, "%s does not hold its package's test_files, got %r" % (name, data))
        _require("bazel_pins" in data, "%s lost //:bazel_pins, got %r" % (name, data))
        if name.startswith("declared_"):
            _require("all_files" in data, "%s lost the all_files it declares, got %r" % (name, data))
        else:
            _require("all_files" not in data, "%s holds all_files, which it does not declare, got %r" % (name, data))
