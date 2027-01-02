"""The check of the tests that the run of main leaves out, on rule graphs without Bazel."""

import contextlib
import json
import tempfile
import unittest
from pathlib import Path

import main_run
from bazel_patterns import RuleGraph


def graph(**tests):
    """//pkg:<name> for each test, from its tags and its target_compatible_with."""
    return RuleGraph(json.dumps({"type": "RULE", "rule": {"name": f"//pkg:{name}", "ruleClass": "sh_test", "attribute": [
        {"name": "tags", "stringListValue": tags}, {"name": "target_compatible_with", "stringListValue": needs}]}})
        for name, (tags, needs) in tests.items())


class MainRunTest(unittest.TestCase):
    def setUp(self):
        self.enterContext(contextlib.chdir(self.enterContext(tempfile.TemporaryDirectory())))

    def check(self, rows="", **tests):
        main_run.EXCEPTIONS.parent.mkdir(exist_ok=True)
        main_run.EXCEPTIONS.write_text(rows)
        return main_run.check(graph(**tests))

    def test_a_test_that_main_runs_needs_no_row(self):
        main = ["@@platforms//os:linux", "@@platforms//cpu:x86_64"]
        self.assertEqual([], self.check(plain=(["cpu:4"], []), native=(["browser"], main), other=(["not-manual"], [])))

    def test_a_test_that_main_leaves_out_needs_a_row(self):
        tests = {"by_hand": (["manual"], []), "arm": ([], ["@platforms//os:linux", "@platforms//cpu:arm64"])}
        by_hand, arm = ("//pkg:by_hand", "it has the tag manual"), ("//pkg:arm", "it needs @platforms//cpu:arm64")
        for rows, want in (("", [arm, by_hand]), ("//pkg:arm\tno Arm machine\n", [by_hand]),
                           ("# a comment\n\n//pkg:arm\tno Arm machine\n//pkg:by_hand\ta credential\n", [])):
            with self.subTest(rows=rows):
                found = self.check(rows, **tests)
                self.assertEqual(len(want), len(found), found)
                for (name, why), problem in zip(want, found):
                    self.assertTrue(problem.startswith(f"{name}: the run of main leaves this test out: {why}."), problem)

    def test_a_test_that_another_test_runs_needs_no_row(self):
        self.assertEqual([], self.check(inner=(["ci-inner", "manual"], []), service=(["ci-service-inner", "manual"], [])))

    def test_a_row_of_a_test_that_main_runs_or_that_is_gone_is_refused(self):
        found = self.check("//pkg:plain\tslow\n//pkg:gone\tslow\n", plain=([], []))
        self.assertEqual([f"bazel/main-run-exceptions.tsv: //pkg:{name} is no test that the run of main leaves out: "
                          "remove its row" for name in ("gone", "plain")], found)

    def test_a_row_of_numbered_shares_stands_for_each_of_them_and_for_nothing_else(self):
        row = "//pkg:orders_<n>\ttoo long\n"
        shares = {f"orders_{share}": (["manual"], []) for share in (1, 20)}
        self.assertEqual([], self.check(row, **shares))
        found = self.check(row, **shares, orders=(["manual"], []), orders_x=(["manual"], []), other_1=(["manual"], []))
        self.assertEqual(["//pkg:orders", "//pkg:orders_x", "//pkg:other_1"], [problem.split(": ")[0] for problem in found])
        self.assertIn("//pkg:orders_<n> is no test that the run of main leaves out", self.check(row, orders_1=([], []))[0])

    def test_a_line_that_is_no_row_is_refused(self):
        for line, problem in (("//pkg:by_hand\n", "a row is a label, a tab and the reason"),
                              ("//pkg:by_hand\t \n", "a row is a label, a tab and the reason"),
                              ("by_hand\twhy\n", "a row is a label, a tab and the reason"),
                              ("//pkg:by_hand\twhy\n//pkg:by_hand\twhy\n", "//pkg:by_hand has two rows")):
            with self.subTest(line=line):
                number = line.count("\n")
                self.assertIn(f"bazel/main-run-exceptions.tsv:{number}: {problem}", self.check(line, by_hand=(["manual"], [])))

    def test_a_tree_without_the_list_has_no_rows(self):
        found = main_run.check(graph(by_hand=(["manual"], []), plain=([], [])))
        self.assertEqual(1, len(found), found)
        self.assertIn("//pkg:by_hand", found[0])


if __name__ == "__main__":
    unittest.main()
