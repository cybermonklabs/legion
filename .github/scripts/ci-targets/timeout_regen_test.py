"""Tests of timeout_regen.py over a scratch checkout, fixture build-event files of two CI runs and a
fixture answer of `bazel query 'tests(//...)'`. Run from its directory:
python3 -m unittest -v timeout_regen_test"""

import contextlib
import io
import json
import re
import shutil
import tempfile
import textwrap
import unittest
from pathlib import Path

import timeout_regen

BUILD = """\
sh_test(
    name = "cited_test",
    timeout = "long",  # longest run in CI 2026-12-13 to 18: 40.0 s
    srcs = ["c.sh"],
)

sh_test(
    name = "floor_test",
    timeout = "long",  # longest run in CI 2026-12-13 to 18: 300.0 s
    srcs = ["f.sh"],
)

sh_test(
    name = "bare_test",
    timeout = "eternal",
    srcs = ["b.sh"],
)

sh_test(
    name = "bare_slow_test",
    timeout = "short",
    srcs = ["s.sh"],
)

sh_test(
    name = "above_test",
    # It starts a cluster.
    timeout = "long",  # longest run in CI 2026-12-13 to 18: 10.0 s
    srcs = ["a.sh"],
)

sh_test(
    name = "keep_test",
    timeout = "short",  # keep
    srcs = ["k.sh"],
)

sh_test(
    name = "margin_test",
    timeout = "short",  # longest CI run: 1.0 s (runs 100)
    srcs = ["m.sh"],
)

sh_test(
    name = "new_test",
    srcs = ["n.sh"],
)

sh_test(
    name = "quick_test",
    srcs = ["q.sh"],
)

go_test(
    name = "wrapped_test",
    srcs = ["w_test.go"],
)

sh_test(
    name = "fraction_test",
    srcs = ["f.sh"],
)

[
    sh_test(
        name = "lane_%s_test" % lane,
        timeout = "eternal",  # longest CI run: 1.0 s (runs 100)
        srcs = ["l.sh"],
    )
    for lane in ["a", "b"]
]

[
    sh_test(
        name = "part_%s_test" % part,
        timeout = "long",  # longest CI run: 1.0 s (runs 100)
        srcs = ["p.sh"],
    )
    for part in ["a", "b"]
]

[
    sh_test(
        name = "slow_part_%s_test" % part,
        timeout = "short",  # longest CI run: 1.0 s (runs 100)
        srcs = ["p.sh"],
    )
    for part in ["a", "b"]
]

[
    sh_test(
        name = "alone_%s_test" % p,
        timeout = "long" if p == "x" else "moderate",
        srcs = ["e.sh"],
    )
    for p in ["x", "y"]
]

[
    sh_test(
        name = "tool_%s_test" % tool,
        size = "small",
        srcs = ["t.sh"],
    )
    for tool in ["a", "b"]
]
"""

# Each test's attempts, in seconds, in runs 111 and 222.
ATTEMPTS = {
    "111": {"cited_test": [100.0], "floor_test": [20.0], "bare_test": [10.0], "bare_slow_test": [40.0, 100.0],
            "above_test": [5.0], "keep_test": [100.0], "margin_test": [20.0], "new_test": [50.0], "quick_test": [5.0],
            "lane_a_test": [30.0],
            "part_a_test": [10.0], "slow_part_a_test": [100.0], "alone_x_test": [400.0], "wrapped_test": [50.0],
            "fraction_test": [15.004]},
    "222": {"cited_test": [60.0], "lane_b_test": [200.0], "alone_y_test": [100.0], "tool_a_test": [10.0],
            "tool_b_test": [40.0]},
}

# label: (timeout at the head, the needle that names its call)
HEAD = {
    "cited_test": ("long", 'name = "cited_test"'),
    "floor_test": ("long", 'name = "floor_test"'),
    "bare_test": ("eternal", 'name = "bare_test"'),
    "bare_slow_test": ("short", 'name = "bare_slow_test"'),
    "above_test": ("long", 'name = "above_test"'),
    "keep_test": ("short", 'name = "keep_test"'),
    "margin_test": ("short", 'name = "margin_test"'),
    "new_test": ("short", 'name = "new_test"'),
    "quick_test": ("short", 'name = "quick_test"'),
    "wrapped_test": ("short", 'name = "wrapped_test"'),
    "wrapped_test_inner": ("short", 'name = "wrapped_test"', "manual"),
    "fraction_test": ("short", 'name = "fraction_test"'),
    "lane_a_test": ("eternal", 'name = "lane_%s_test"'),
    "lane_b_test": ("eternal", 'name = "lane_%s_test"'),
    "part_a_test": ("long", 'name = "part_%s_test"'),
    "part_b_test": ("long", 'name = "part_%s_test"'),
    "slow_part_a_test": ("short", 'name = "slow_part_%s_test"'),
    "slow_part_b_test": ("short", 'name = "slow_part_%s_test"'),
    "alone_x_test": ("long", 'name = "alone_%s_test"'),
    "alone_y_test": ("moderate", 'name = "alone_%s_test"'),
    "tool_a_test": ("short", 'name = "tool_%s_test"'),
    "tool_b_test": ("short", 'name = "tool_%s_test"'),
}


def rule(label, timeout, location, manual=False):
    attrs = [{"name": "tags", "type": "STRING_LIST", "stringListValue": ["manual"] if manual else []},
             {"name": "timeout", "type": "STRING", "stringValue": timeout, "explicitlySpecified": True}]
    return json.dumps({"type": "RULE", "rule": {"name": label, "ruleClass": "sh_test", "attribute": attrs,
                                                "location": location}})


class Regen(unittest.TestCase):
    def setUp(self):
        self.root = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.root)
        self.build = self.root / "a/BUILD.bazel"
        self.build.parent.mkdir(parents=True)
        self.build.write_text(BUILD)
        self.runs = []
        for run, tests in ATTEMPTS.items():
            events = self.root / "runs" / run / "bazel-bep-test-arm64-1/ordinary/bep.json"
            events.parent.mkdir(parents=True)
            lines = [json.dumps({"id": {"started": {}}, "started": {}}), "{cut short mid-wr"]
            for name, seconds in tests.items():
                for attempt, value in enumerate(seconds, 1):
                    lines.append(json.dumps({
                        "id": {"testResult": {"label": f"//a:{name}", "run": 1, "shard": 1, "attempt": attempt}},
                        "testResult": {"testAttemptDurationMillis": str(int(value * 1000)),
                                       "status": "FAILED" if attempt < len(seconds) else "PASSED"}}))
            events.write_text("\n".join(lines) + "\n")
            # A leg's go-test-events directory holds a copy of its bep.json, byte for byte.
            copy = events.parent / "go-test-events/bazel/test-arm64-1/bep.json"
            copy.parent.mkdir(parents=True)
            copy.write_bytes(events.read_bytes())
            self.runs.append(str(events.parents[2]))

    def head(self, omit=()):
        """The head's answer, each call located where the BUILD file holds it now."""
        lines = self.build.read_text().splitlines()
        records = []
        for name, (timeout, needle, *manual) in HEAD.items():
            if name in omit:
                continue
            call = next(number for number, line in enumerate(lines, 1) if needle in line) - 1
            records.append(rule(f"//a:{name}", timeout, f"{self.root}/a/BUILD.bazel:{call}:5", bool(manual)))
        path = self.root / "head.jsonl"
        path.write_text("\n".join(records) + "\n")
        return path

    def regen(self, *extra, head=None):
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            status = timeout_regen.main(["--runs", *self.runs, "--head", str(head or self.head()),
                                         "--root", str(self.root), *extra])
        return status, out.getvalue(), err.getvalue()

    def line_of(self, needle):
        lines = self.build.read_text().splitlines()
        at = next(index for index, line in enumerate(lines) if needle in line)
        return lines[at + 1]

    def test_without_write_it_changes_no_file(self):
        status, out, _ = self.regen()
        self.assertEqual(status, 0, out)
        self.assertEqual(self.build.read_text(), BUILD)
        self.assertIn("//a:cited_test\t100.0\t60.0\t100.0\tlong\tmoderate\tset", out)

    def test_a_cited_line_takes_the_shortest_category_that_holds_twice_its_longest_attempt(self):
        status, out, _ = self.regen("--write")
        self.assertEqual(status, 0, out)
        self.assertEqual(self.line_of('name = "cited_test"'),
                         '    timeout = "moderate",  # longest CI run: 100.0 s (runs 111 222)')

    def test_a_longer_time_the_line_cites_stays_the_floor(self):
        self.regen("--write")
        self.assertEqual(self.line_of('name = "floor_test"'),
                         '    timeout = "long",  # longest CI run: 300.0 s (earlier runs; 20.0 s in runs 111 222)')

    def test_a_line_with_no_cited_time_or_a_comment_above_is_only_raised(self):
        status, out, _ = self.regen("--write")
        self.assertEqual(self.line_of('name = "bare_test"'), '    timeout = "eternal",')
        self.assertIn("//a:bare_test\t10.0\t\t10.0\teternal\teternal\tkept: no cited time", out)
        self.assertEqual(self.line_of('name = "bare_slow_test"'),
                         '    timeout = "moderate",  # longest CI run: 100.0 s (runs 111 222)')
        lines = self.build.read_text().splitlines()
        at = lines.index('    name = "above_test",')
        self.assertEqual(lines[at + 1:at + 3], ["    # It starts a cluster.",
                                                '    timeout = "long",  # longest run in CI 2026-12-13 to 18: 10.0 s'])

    def test_the_margin_is_the_one_each_testwait_keeps_before_the_binarys_deadline(self):
        root = Path(__file__).parent / "../../.."
        for path, constant in [("packages/daemon/internal/testwait/testwait.go", "Margin"),
                               ("packages/envoy/internal/testwait/testwait.go", "margin")]:
            text = (root / path).read_text()
            found = re.search(rf"^const {constant} = ([0-9]+) \* time\.Second$", text, re.M)
            self.assertIsNotNone(found, f"{path} declares no `const {constant} = <n> * time.Second`")
            self.assertEqual(int(found[1]), timeout_regen.MARGIN, f"{path}'s {constant} is not timeout_regen.MARGIN")

    def test_twice_the_longest_attempt_must_fit_inside_testwaits_margin(self):
        self.regen("--write")
        self.assertEqual(self.line_of('name = "margin_test"'),
                         '    timeout = "moderate",  # longest CI run: 20.0 s (runs 111 222)')

    def test_a_raised_line_keeps_its_own_reason_first_and_stays_raise_only(self):
        self.regen("--write")
        self.assertEqual(self.line_of('name = "keep_test"'),
                         '    timeout = "moderate",  # keep; longest CI run: 100.0 s (runs 111 222)')
        status, out, _ = self.regen("--write", head=self.head())
        self.assertIn("//a:keep_test\t100.0\t\t100.0\tmoderate\tmoderate\tkept: no cited time", out)

    def test_a_fractional_attempt_is_rounded_up_before_the_rule(self):
        self.regen("--write")
        self.assertEqual(self.line_of('name = "fraction_test"'),
                         '    timeout = "moderate",  # longest CI run: 15.1 s (runs 111 222)')

    def test_a_call_whose_other_test_is_its_manual_inner_is_not_shared(self):
        self.regen("--write")
        self.assertEqual(self.line_of('name = "wrapped_test"'),
                         '    timeout = "moderate",  # longest CI run: 50.0 s (runs 111 222)')

    def test_a_call_that_gives_no_timeout_gets_one_after_its_name_where_short_falls_short(self):
        self.regen("--write")
        self.assertEqual(self.line_of('name = "new_test"'),
                         '    timeout = "moderate",  # longest CI run: 50.0 s (runs 111 222)')
        self.assertEqual(self.line_of('name = "quick_test"'), '    srcs = ["q.sh"],')

    def test_a_line_a_loop_shares_takes_its_slowest_member(self):
        self.regen("--write")
        self.assertEqual(self.line_of('name = "lane_%s_test"'),
                         '        timeout = "long",  # longest CI run: 200.0 s (runs 111 222, lane_b_test)')

    def test_a_shared_line_with_a_member_no_run_measured_is_raised_with_a_new_cite(self):
        self.regen("--write")
        self.assertEqual(self.line_of('name = "slow_part_%s_test"'),
                         '        timeout = "moderate",  # longest CI run: 100.0 s (runs 111 222, slow_part_a_test)')

    def test_a_shared_line_with_a_member_no_run_measured_is_not_lowered(self):
        status, out, _ = self.regen("--write")
        self.assertEqual(self.line_of('name = "part_%s_test"'),
                         '        timeout = "long",  # longest CI run: 1.0 s (runs 100)')
        self.assertIn("//a:part_a_test\t10.0\t\t10.0\tlong\tlong\tkept: //a:part_b_test shares its line and no "
                      "run measured it", out)

    def test_a_timeout_that_is_an_expression_is_reported_with_whether_it_holds(self):
        status, out, _ = self.regen("--write")
        self.assertEqual(status, 0, out)
        self.assertEqual(self.line_of('name = "alone_%s_test"'),
                         '        timeout = "long" if p == "x" else "moderate",')
        self.assertIn("//a:alone_y_test\t\t100.0\t100.0\tmoderate\tmoderate\tunreachable: its timeout is no "
                      "literal category (a/BUILD.bazel:", out)
        self.assertIn("timeout_regen.py: //a:alone_y_test: moderate (300 s) holds 30 s plus twice 100.0 s", out)
        self.assertIn("timeout_regen.py: //a:alone_x_test: long (900 s) holds 30 s plus twice 400.0 s", out)

    def test_a_call_a_loop_shares_with_no_timeout_line_is_reported_not_given_one(self):
        status, out, _ = self.regen("--write")
        self.assertEqual(status, 0, out)
        self.assertEqual(self.line_of('name = "tool_%s_test"'), '        size = "small",')
        self.assertIn("//a:tool_b_test\t\t40.0\t40.0\tshort\tshort\tunreachable: a call that 2 tests share gives "
                      "no timeout (a/BUILD.bazel:", out)
        self.assertIn("timeout_regen.py: //a:tool_b_test: short (60 s) does not hold 30 s plus twice 40.0 s", out)

    def test_a_second_run_over_the_written_tree_changes_nothing(self):
        self.regen("--write")
        first = self.build.read_text()
        status, out, _ = self.regen("--write", head=self.head())
        self.assertEqual(status, 0, out)
        self.assertEqual(self.build.read_text(), first)

    def test_the_summary_counts_each_decision_and_the_skipped_lines(self):
        _, out, err = self.regen()
        self.assertIn("timeout_regen.py: 2 runs, 21 attempts of 19 tests (2 lines that are no JSON skipped, "
                      "2 files that copy another skipped)", err)
        self.assertIn("timeout_regen.py: 19 measured tests at the head: 5 set, 3 raised, 3 inserted, 4 kept, "
                      "4 unreachable", err)

    def test_a_run_with_no_build_event_file_is_unknown(self):
        empty = self.root / "runs" / "333"
        empty.mkdir(parents=True)
        self.runs.append(str(empty))
        status, _, err = self.regen()
        self.assertEqual(status, 2)
        self.assertIn(f"UNKNOWN: {empty} holds no bazel-bep-*/**/bep.json", err)

    def test_a_run_directory_not_named_for_its_run_is_refused(self):
        self.runs.append(str(self.root / "runs" / "latest"))
        status, _, err = self.regen()
        self.assertEqual(status, 2)
        self.assertIn("is not named for its run id", err)

    def test_a_head_answer_that_holds_no_measured_test_is_unknown(self):
        status, _, err = self.regen(head=self.head(omit=HEAD))
        self.assertEqual(status, 2)
        self.assertIn("UNKNOWN: the head's answer holds no test the runs measured", err)


if __name__ == "__main__":
    unittest.main()
