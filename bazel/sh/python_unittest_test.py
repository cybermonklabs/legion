import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from xml.etree import ElementTree


HARNESS = Path(__file__).with_name("python-unittest.sh")


class JUnitTest(unittest.TestCase):
    def run_fixture(self, directory, source):
        runfiles = directory / "runfiles"
        module = runfiles / "_main" / "fixture.py"
        module.parent.mkdir(parents=True)
        module.write_text(source, encoding="utf-8")
        output = directory / "test.xml"
        output.write_text("<testsuite><testcase name='stale'/></testsuite>", encoding="utf-8")
        result = subprocess.run(
            ["bash", HARNESS, "--junit-xml", ".", "fixture"],
            env=dict(os.environ, TEST_SRCDIR=str(runfiles), TEST_TMPDIR=str(directory), XML_OUTPUT_FILE=str(output)),
            capture_output=True,
            text=True,
            timeout=10,
        )
        return result, output

    def test_reports_each_method_with_its_actual_outcome(self):
        with tempfile.TemporaryDirectory() as path:
            result, output = self.run_fixture(Path(path), """
import unittest

class Proof(unittest.TestCase):
    def test_pass(self):
        self.assertTrue(True)

    def test_fail(self):
        self.fail("the intended failure\\nsecond line")

    def test_error(self):
        raise RuntimeError("an error outside an assertion")

    @unittest.skip("not selected here")
    def test_skip(self):
        pass

    @unittest.expectedFailure
    def test_expected_failure(self):
        self.fail("an expected failure")

    def test_subtest(self):
        with self.subTest(part="wrong owner"):
            self.fail("the subtest assertion")

    def excluded(self):
        self.fail("a method unittest does not select")
""")
            self.assertEqual(result.returncode, 1, result.stderr)
            suite = ElementTree.parse(output).getroot()
            self.assertEqual(suite.attrib, {
                "name": "unittest", "tests": "6", "failures": "2", "errors": "1", "skipped": "2",
            })
            cases = {case.get("name"): case for case in suite.findall("testcase")}
            prefix = "fixture.Proof.test_"
            self.assertEqual(set(cases), {prefix + n for n in ("pass", "fail", "error", "skip", "expected_failure", "subtest")})
            self.assertEqual(list(cases[prefix + "pass"]), [])
            self.assertEqual(cases[prefix + "fail"].find("failure").get("message"), "AssertionError: the intended failure second line")
            self.assertEqual(cases[prefix + "error"].find("error").get("message"), "RuntimeError: an error outside an assertion")
            self.assertEqual(cases[prefix + "skip"].find("skipped").get("message"), "not selected here")
            self.assertEqual(cases[prefix + "expected_failure"].find("skipped").get("type"), "expected-failure")
            self.assertIn("the subtest assertion", cases[prefix + "subtest"].find("failure").get("message"))

    def test_crash_leaves_no_complete_report(self):
        with tempfile.TemporaryDirectory() as path:
            result, output = self.run_fixture(Path(path), """
import os
import unittest

class Proof(unittest.TestCase):
    def test_a_pass(self):
        self.assertTrue(True)

    def test_b_crash(self):
        os._exit(23)
""")
            self.assertEqual(result.returncode, 23, result.stderr)
            self.assertIn("test_a_pass", result.stderr)
            self.assertFalse(output.exists())


if __name__ == "__main__":
    unittest.main()
