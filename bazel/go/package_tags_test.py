import tempfile
import unittest
from pathlib import Path

import package_tags

FILES = {
    "m/low/BUILD.bazel": """
# gazelle:build_tags feature,slow
go_library(name = "low", srcs = ["low.go", "on.go"])
go_test(name = "low_test", srcs = ["low_test.go"], embed = [":low"])
""",
    "m/low/low.go": "package low\n",
    "m/low/on.go": "//go:build feature\n\npackage low\n",
    "m/low/low_test.go": "//go:build slow\n\npackage low\n",
    "m/off/BUILD.bazel": """
# reads_build_tags no_off
go_library(name = "off", srcs = ["off.go"])
""",
    "m/off/off.go": "//go:build !no_off\n\npackage off\n",
    "m/named/BUILD.bazel": 'alias(name = "named", actual = "//m/low")\n',
    "m/top/BUILD.bazel": """
DEPS = ["//m/named"]
go_library(name = "top", srcs = ["top.go"], deps = DEPS + select({"//conditions:default": ["@@//m/off"]}))
""",
    "m/plain/BUILD.bazel": """
go_library(name = "plain", srcs = ["plain.go"], deps = ["@example//:example"])
go_test(name = "plain_test", srcs = ["plain_test.go"], embed = [":plain"], deps = ["//m/low"])
""",
    "m/odd/BUILD.bazel": 'other_library(name = "odd")\n',
    "m/over/BUILD.bazel": 'go_library(name = "over", srcs = ["over.go"], deps = ["//m/odd"])\n',
    "m/higher/BUILD.bazel": """
go_library(name = "higher", srcs = ["higher.go"], deps = ["//m/over"])
go_test(name = "higher_test", srcs = ["higher_test.go"], embed = [":higher"])
""",
}


class PackageTagsTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        for name, text in FILES.items():
            path = self.root / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(text)

    def tags(self):
        return package_tags.tags(self.root, sorted({str(Path(name).parent) for name in FILES}))

    def test_a_library_has_its_files_tags_and_those_of_what_it_imports(self):
        library = self.tags()["library"]
        self.assertEqual(library["m/low"], ["feature"])
        self.assertEqual(library["m/off"], ["no_off"])
        self.assertEqual(library["m/top"], ["feature", "no_off"])
        self.assertEqual(library["m/plain"], [])

    def test_a_test_also_has_every_tag_its_package_declares(self):
        test = self.tags()["test"]
        self.assertEqual(test["m/low"], ["feature", "slow"])
        self.assertEqual(test["m/plain"], ["feature"])

    def test_a_package_over_one_that_cannot_be_read_has_no_list(self):
        found = self.tags()
        for name in ("m/odd", "m/over", "m/higher"):
            self.assertNotIn(name, found["library"])
            self.assertNotIn(name, found["test"])

    def test_a_library_with_a_generated_file_has_every_declared_tag(self):
        (self.root / "m/low/low.go").unlink()
        self.assertEqual(self.tags()["library"]["m/low"], ["feature", "slow"])

    def test_the_files_that_decided_a_list_are_named(self):
        read = self.tags()["read"]
        self.assertIn(str(self.root / "m/low/on.go"), read)
        self.assertIn(str(self.root / "m/plain/BUILD.bazel"), read)
        self.assertNotIn(str(self.root / "m/plain/plain.go"), read)


if __name__ == "__main__":
    unittest.main()
