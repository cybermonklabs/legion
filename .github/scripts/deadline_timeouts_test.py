"""Tests of deadline_timeouts.py over fixture answers of `bazel query //...` (RuleGraph's
streamed_jsonproto) and a stand-in Bazel whose query fails.
Run from its directory: python3 -m unittest -v deadline_timeouts_test"""

import contextlib
import io
import json
import os
import tempfile
import unittest
from pathlib import Path
from unittest import mock

import deadline_timeouts


def rule(label, deadline=None, timeout=None, size=None, tags=(), kind="sh_test", default_timeout=None, wrapper=None):
    """One rule as the query prints it. default_timeout is a timeout Bazel prints that the rule does not set.
    wrapper is the first arg the test macros give deadline.sh, the seconds it runs the test under: the
    src of an sh_test, and the executable of a timed_service_test, which names it in no srcs."""
    tags = list(tags) + ([f"deadline:{deadline}"] if deadline is not None else [])
    attributes = [{"name": "tags", "stringListValue": tags}]
    if timeout is not None:
        attributes.append({"name": "timeout", "stringValue": timeout, "explicitlySpecified": True})
    elif default_timeout is not None:
        attributes.append({"name": "timeout", "stringValue": default_timeout, "explicitlySpecified": False})
    if size is not None:
        attributes.append({"name": "size", "stringValue": size, "explicitlySpecified": True})
    if wrapper is not None:
        if kind != "timed_service_test":
            attributes.append({"name": "srcs", "stringListValue": ["//bazel/sh:deadline.sh"]})
        attributes.append({"name": "args", "stringListValue": [str(wrapper), "$(rootpath :inner)", "-test.v"]})
    return {"type": "RULE", "rule": {"name": label, "ruleClass": kind, "attribute": attributes}}


class DeadlineTimeoutsTest(unittest.TestCase):
    def setUp(self):
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        self.root = Path(scratch.name)

    # A ci-leg.sh whose prepare step builds one image with its own --test_timeout, as the real one does.
    CI_LEG = ('SMOKE_IMAGE_TARGET=//a:image\n'
              '    build_image IMAGE "tag" "$readers" \\\n'
              '      --nocache_test_results --test_timeout=1200 --test_env=IMAGE "$SMOKE_IMAGE_TARGET"\n')

    def run_check(self, rules=None, argv=None, ci_leg=CI_LEG):
        leg = self.root / "ci-leg.sh"
        leg.write_text(ci_leg)
        if argv is None:
            answer = self.root / "rules.jsonl"
            answer.write_text("".join(json.dumps(r) + "\n" for r in rules))
            argv = ["--rules", str(answer), "--ci-leg", str(leg)]
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            status = deadline_timeouts.main(argv)
        return status, out.getvalue(), err.getvalue()

    def test_timeouts_that_hold_their_deadlines_pass(self):
        status, out, _ = self.run_check([
            rule("//a:long_test", deadline=900, timeout="long"),
            rule("//a:eternal_test", deadline=4200, timeout="eternal"),
            rule("//a:plain_test", timeout="short"),
        ])
        self.assertEqual(status, 0, out)
        self.assertIn("each of the 2 tests with a deadline runs under a timeout that holds it", out)

    def test_a_deadline_equal_to_its_timeouts_seconds_passes(self):
        status, out, _ = self.run_check([rule("//a:edge_test", deadline=300, timeout="moderate")])
        self.assertEqual(status, 0, out)

    def test_a_deadline_longer_than_its_timeout_fails_by_name(self):
        # The test macros give a test whose call gives no timeout the one it runs under: short.
        status, out, _ = self.run_check([
            rule("//a:held_test", deadline=900, timeout="long"),
            rule("//a:cut_test", deadline=900, timeout="short"),
            rule("//a:manual_test", deadline=120, timeout="short", tags=["manual"]),
        ])
        self.assertEqual(status, 1, out)
        self.assertIn('::error:://a:cut_test: its deadline of 900 s is longer than its timeout short (60 s), so '
                      'Bazel ends it before its deadline: give it timeout = "long"', out)
        self.assertIn('::error:://a:manual_test: its deadline of 120 s is longer than its timeout short (60 s)', out)
        self.assertNotIn("//a:held_test", out)
        self.assertIn("2 of the 3 tests with a deadline run under a timeout shorter than it", out)

    def test_a_size_gives_the_timeout_where_no_timeout_is_set(self):
        status, out, _ = self.run_check([
            rule("//a:large_test", deadline=900, size="large"),
            rule("//a:small_test", deadline=120, size="small"),
        ])
        self.assertEqual(status, 1, out)
        self.assertIn('//a:small_test: its deadline of 120 s is longer than its timeout short (60 s), so Bazel ends '
                      'it before its deadline: give it timeout = "moderate"', out)
        self.assertNotIn("//a:large_test", out)

    def test_a_rule_that_sets_neither_runs_under_bazels_moderate(self):
        # Bazel prints a timeout the rule does not set; the check reads the one Bazel applies.
        status, out, _ = self.run_check([
            rule("//a:fits_test", deadline=300, default_timeout="short"),
            rule("//a:over_test", deadline=301),
        ])
        self.assertEqual(status, 1, out)
        self.assertIn('//a:over_test: its deadline of 301 s is longer than its timeout moderate (300 s), so Bazel '
                      'ends it before its deadline: give it timeout = "long"', out)
        self.assertNotIn("//a:fits_test", out)

    def test_a_deadline_no_category_holds_fails_naming_the_longest(self):
        status, out, _ = self.run_check([rule("//a:endless_test", deadline=5000, timeout="eternal")])
        self.assertEqual(status, 1, out)
        self.assertIn("//a:endless_test: its deadline of 5000 s is longer than its timeout eternal (4200 s), so Bazel "
                      "ends it before its deadline: no category holds it: give it a deadline of at most 4200 s", out)

    def test_rules_that_are_no_test_or_carry_no_deadline_are_not_read(self):
        status, out, _ = self.run_check([
            rule("//a:files", deadline=900, timeout="short", kind="filegroup"),
            rule("//a:undated_test", timeout="short"),
            rule("//a:dated_test", deadline=60, timeout="short"),
        ])
        self.assertEqual(status, 0, out)
        self.assertIn("each of the 1 tests with a deadline", out)

    def test_only_the_named_cut_fixture_is_not_read(self):
        fixture = "//bazel/go/testdata/wrapped:cut_deadline_test"
        status, out, _ = self.run_check([
            rule(fixture, deadline=120, timeout="short"),
            rule("//a:held_test", deadline=120, timeout="moderate"),
        ])
        self.assertEqual(status, 0, out)
        self.assertIn("each of the 1 tests with a deadline runs under a timeout that holds it; 1 cut fixture(s) "
                      "not read", out)
        # A tag claims nothing: another target with a deadline its timeout cuts still fails.
        status, out, _ = self.run_check([rule("//a:claims_test", deadline=120, timeout="short",
                                              tags=["deadline-cut"])])
        self.assertEqual(status, 1, out)
        self.assertIn("//a:claims_test: its deadline of 120 s is longer than its timeout short (60 s)", out)
        status, _, err = self.run_check([rule(fixture, deadline=120, timeout="short")])
        self.assertEqual(status, 2)
        self.assertIn("UNKNOWN", err)

    def test_an_image_step_target_is_held_to_its_steps_test_timeout(self):
        # Its eternal holds 1500 s, but the image step runs it under --test_timeout=1200.
        status, out, _ = self.run_check([rule("//a:image", deadline=1500, timeout="eternal", wrapper=1500)])
        self.assertEqual(status, 1, out)
        self.assertIn("//a:image: its deadline of 1500 s is longer than the --test_timeout=1200 its image step in "
                      "ci-leg.sh runs it under", out)
        status, out, _ = self.run_check([rule("//a:image", deadline=1200, timeout="eternal", wrapper=1200)])
        self.assertEqual(status, 0, out)
        status, out, _ = self.run_check([rule("//a:image", deadline=1500, timeout="eternal", wrapper=1500)],
                                        ci_leg=self.CI_LEG.replace("--test_timeout=1200", '--test_"timeout" 1200'))
        self.assertEqual(status, 1, out)
        self.assertIn("//a:image: its deadline of 1500 s is longer than the --test_timeout=1200", out)

    def test_an_image_step_target_is_held_to_the_seconds_deadline_sh_runs_it_under(self):
        # The step's --test_timeout=1200 bounds Bazel, not deadline.sh: a macro that cuts a deadline to
        # its timeout's seconds gives deadline.sh 60 for a short image, which the step does not raise.
        status, out, _ = self.run_check([rule("//a:image", deadline=900, timeout="short", wrapper=60)])
        self.assertEqual(status, 1, out)
        self.assertIn('::error:://a:image: its deadline of 900 s is longer than the 60 s deadline.sh runs it under '
                      '(its first arg), so deadline.sh ends it before its deadline: give it timeout = "long" with the '
                      'reason on that line, or a shorter deadline', out)
        self.assertIn("1 of the 1 tests with a deadline run under a timeout shorter than it", out)

    def test_a_deadline_longer_than_deadline_sh_is_given_fails_by_name(self):
        # Each timeout holds 900 s; deadline.sh, an sh_test's src or a timed_service_test's executable,
        # is given 600 by two of them.
        status, out, _ = self.run_check([
            rule("//a:given_test", deadline=900, timeout="long", wrapper=900),
            rule("//a:cut_run_test", deadline=900, timeout="long", wrapper=600),
            rule("//a:timed_test", deadline=900, timeout="long", wrapper=600, kind="timed_service_test"),
        ])
        self.assertEqual(status, 1, out)
        for name in ("//a:cut_run_test", "//a:timed_test"):
            self.assertIn(f"::error::{name}: its deadline of 900 s is longer than the 600 s deadline.sh runs it "
                          "under (its first arg), so deadline.sh ends it before its deadline: give deadline.sh the "
                          "deadline as its first arg, or a shorter deadline", out)
        self.assertNotIn("//a:given_test", out)
        self.assertIn("2 of the 3 tests with a deadline run under a timeout shorter than it", out)

    def test_an_unreadable_deadline_sh_argument_fails_as_unreadable(self):
        status, _, err = self.run_check([rule("//a:odd_test", deadline=60, timeout="short", wrapper="$(SECONDS)")])
        self.assertEqual(status, 2)
        self.assertIn("//a:odd_test runs under //bazel/sh:deadline.sh, whose first arg '$(SECONDS)' is no deadline "
                      "of whole seconds above 0", err)

    def test_a_ci_leg_with_no_image_step_bound_is_unreadable(self):
        status, _, err = self.run_check([rule("//a:held_test", deadline=60, timeout="short")],
                                        ci_leg="SMOKE_IMAGE_TARGET=//a:image\n")
        self.assertEqual(status, 2)
        self.assertIn("builds no image with one --test_timeout value", err)
        status, _, err = self.run_check([rule("//a:held_test", deadline=60, timeout="short")],
                                        ci_leg=self.CI_LEG + "t=--test_timeout=3600\n")
        self.assertEqual(status, 2)
        self.assertIn("'t=--test_timeout=3600' is a --test_timeout form this check does not read", err)

    def test_without_ci_leg_the_workflow_pin_bounds_deadlines(self):
        workflow = self.root / ".github/workflows/ci.yaml"
        workflow.parent.mkdir(parents=True)
        workflow.write_text(
            "steps:\n  - run: |\n    bazel test //a:all \\\n"
            "      --test_timeout=60,300,600,4200\n"
        )
        answer = self.root / "rules.jsonl"
        with mock.patch.multiple(deadline_timeouts, REPO=self.root, CI_LEG=self.root / "missing.sh"):
            for seconds, expected in ((601, 1), (600, 0)):
                with self.subTest(seconds=seconds):
                    answer.write_text(json.dumps(rule("//a:long_test", deadline=seconds, timeout="long")) + "\n")
                    status, out, err = self.run_check(argv=["--rules", str(answer)])
                    self.assertEqual(status, expected, out + err)
                    if expected:
                        self.assertIn("//a:long_test: its deadline of 601 s is longer than its timeout long (600 s)", out)

    def test_an_unreadable_deadline_fails_as_unreadable(self):
        for tags in (["deadline:900", "deadline:60"], ["deadline:soon"], ["deadline:0"]):
            with self.subTest(tags=tags):
                status, _, err = self.run_check([rule("//a:odd_test", timeout="long", tags=tags)])
                self.assertEqual(status, 2)
                self.assertIn("//a:odd_test carries the deadline tags", err)

    def test_an_answer_with_no_deadline_is_unknown_not_a_pass(self):
        status, out, err = self.run_check([rule("//a:undated_test", timeout="short")])
        self.assertEqual(status, 2, out)
        self.assertIn("UNKNOWN: no test of the 1 rules in the answer carries a deadline:<seconds> tag", err)

    def test_a_failed_query_fails(self):
        bazel = self.root / "bazel"
        bazel.write_text("#!/bin/sh\necho 'ERROR: no workspace here' >&2\nexit 7\n")
        bazel.chmod(0o755)
        with mock.patch.dict(os.environ, {"BAZEL": str(bazel)}):
            status, _, err = self.run_check(argv=["--rules", str(self.root / "absent.jsonl")])
        self.assertEqual(status, 2)
        self.assertIn("bazel query //... failed, so no test's timeout was compared with its deadline: "
                      "ERROR: no workspace here", err)

    def test_usage(self):
        status, _, err = self.run_check(argv=["--bogus"])
        self.assertEqual(status, 2)
        self.assertIn("usage: deadline_timeouts.py [--rules FILE] [--ci-leg FILE]", err)


if __name__ == "__main__":
    unittest.main()
