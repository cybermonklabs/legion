"""Exercise the test budget check without starting Bazel."""

import contextlib
import io
import json
import os
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import size_ratchet
from bazel_patterns import RuleGraph
from size_ratchet import base_ci_timeout_pins

RC = "test:ci --test_timeout=60,300,900,4200\n"
LABEL = "//pkg:budget_test"
MOVED = "//pkg:moved_test"
SHORT = "//pkg:short_deadline"
SHARDED = "//pkg:sharded_test"
BASE = "a" * 40


def row(
    label=LABEL,
    size="medium",
    timeout="moderate",
    deadline: int | None = 180,
    moved_from=None,
):
    fields = [label, size, timeout, str(deadline) if deadline is not None else "-"]
    if moved_from:
        fields.append(moved_from)
    return "\t".join(fields) + "\n"


def rule(
    label=LABEL,
    *,
    size=None,
    timeout=None,
    deadline=None,
    tags=(),
    shards=1,
):
    attrs = [
        {"name": name, "stringValue": value}
        for name, value in (("size", size), ("timeout", timeout))
        if value is not None
    ]
    if deadline is not None:
        tags = (*tags, f"deadline:{deadline}")
    attrs.extend(
        (
            {"name": "tags", "stringListValue": list(tags)},
            {"name": "shard_count", "intValue": shards},
        )
    )
    return json.dumps(
        {
            "type": "RULE",
            "rule": {"name": label, "ruleClass": "sh_test", "attribute": attrs},
        }
    )


BASE_RULES = (rule(deadline=180), rule(SHORT, size="small", deadline=30))


class SizeRatchetTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        temporary = tempfile.TemporaryDirectory()
        cls.addClassCleanup(temporary.cleanup)
        cls.work = Path(temporary.name)
        cls.base_files = cls.work / "base"
        cls.base_list = cls.base_files / size_ratchet.EXCEPTIONS
        cls.base_list.parent.mkdir(parents=True)
        cls.base_list.write_text(row() + row(SHORT, deadline=30))
        (cls.base_files / size_ratchet.RC).write_text(RC)
        cls.head_list = cls.work / size_ratchet.EXCEPTIONS
        cls.head_list.parent.mkdir()

    def setUp(self):
        self.enterContext(contextlib.chdir(self.work))
        size_ratchet.RC.write_text(RC)
        self.enterContext(patch.dict(os.environ, {"LEGION_BASE_SHA": BASE}))
        os.environ.pop("CI_COMPARISON_KIND", None)
        os.environ.pop("GITHUB_ACTIONS", None)
        self.enterContext(
            patch.object(size_ratchet, "files_at", return_value=self.base_files)
        )
        self.enterContext(patch.object(
            size_ratchet,
            "base_ci_timeout_pins",
            side_effect=lambda _: size_ratchet.ci_timeout_pins(self.base_files),
        ))
        self.earlier = self.enterContext(patch.object(size_ratchet, "base_graph"))

    def check(self, rules, rows="", *, errors=(), summary=None, base=BASE_RULES):
        self.head_list.write_text(rows)
        self.earlier.return_value = (RuleGraph(base), "the test's base graph")
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            size_ratchet.check(RuleGraph(rules), self.work)
        actual = (self.work / "test-size-problems").read_text().splitlines()
        self.assertEqual(len(actual), len(errors), actual)
        for error in errors:
            self.assertTrue(any(error in line for line in actual), (error, actual))
        if summary:
            self.assertIn(summary, output.getvalue())

    def test_existing_budgets_may_stay_or_shrink(self):
        self.check([rule(deadline=180)], row(), summary="compared 1 exception")
        self.check(
            [rule(deadline=120)], row(deadline=120), summary="compared 1 exception"
        )
        self.check([rule(size="small")], summary="compared 0 exceptions")

    def test_increases_fail_even_with_matching_rows(self):
        for field, graph, entries, diagnostic in (
            (
                "size",
                rule(size="large", timeout="moderate", deadline=180),
                row(size="large"),
                "size rose from medium to large",
            ),
            (
                "timeout",
                rule(timeout="long", deadline=180),
                row(timeout="long"),
                "timeout rose from moderate to long",
            ),
            (
                "deadline",
                rule(deadline=181),
                row(deadline=181),
                "deadline rose from 180 to 181",
            ),
            (
                "deleted deadline",
                rule(),
                row(deadline=None),
                "removing deadline 180 raises the cap to 300",
            ),
            (
                "deleted row",
                rule(SHORT, size="small", deadline=50),
                "",
                "deadline rose from 30 to 50",
            ),
        ):
            with self.subTest(field=field):
                self.check([graph], entries, errors=(diagnostic,))

    def test_rows_must_match_head(self):
        self.check(
            [rule(deadline=180)],
            row(deadline=120),
            errors=("exception disagrees with target",),
        )
        self.check([rule(size="small")], row(), errors=("stale exception",))
        self.check([], errors=("the rule graph contains no runnable tests",))

    def test_new_targets_must_be_small_short_and_unsharded(self):
        for field, graph, diagnostic in (
            (
                "manual with default size",
                rule(MOVED, tags=("manual",)),
                "unlisted test budget (medium, moderate, -)",
            ),
            (
                "timeout",
                rule(MOVED, size="small", timeout="long"),
                "unlisted test budget (small, long, -)",
            ),
            (
                "deadline",
                rule(MOVED, size="small", deadline=61),
                "Set the deadline to at most 60 s.",
            ),
            ("shards", rule(MOVED, size="small", shards=2), "unlisted shard_count 2"),
        ):
            with self.subTest(field=field):
                self.check([graph], errors=(diagnostic,))
        self.check(
            [rule(MOVED)],
            row(MOVED, deadline=None),
            errors=("exception added after the change base",),
        )

    def test_a_finding_the_base_already_has_is_the_bases(self):
        inherited = [
            rule(deadline=120),
            rule(MOVED),
            rule(SHORT, size="small", deadline=30),
            rule(SHARDED, size="small", shards=2),
        ]
        rows = row() + row(SHORT, deadline=30)
        self.check(
            inherited,
            rows,
            base=inherited,
            summary="each test's budget with the test's base graph",
        )
        self.check(
            inherited,
            rows,
            base=(),
            errors=(
                "exception disagrees with target",
                f"{MOVED}: unlisted test budget (medium, moderate, -)",
                f"{SHORT}: stale exception",
                f"{SHARDED}: unlisted shard_count 2",
                f"{LABEL}: the change base has no runnable {LABEL} whose budget this exception keeps",
            ),
        )

    def test_an_inherited_finding_fails_nothing_and_is_listed_for_a_warning(self):
        inherited = self.work / "test-size-inherited"
        base = [rule(deadline=180), rule(MOVED)]
        unlisted = f"{MOVED}: unlisted test budget (medium, moderate, -)"
        self.check(base, row(), base=base)
        self.assertEqual(len(inherited.read_text().splitlines()), 1)
        self.assertIn(unlisted, inherited.read_text())
        self.check(
            [*base, rule("//pkg:new_test")],
            row(),
            base=base,
            errors=("//pkg:new_test: unlisted test budget (medium, moderate, -)",),
        )
        self.assertEqual(len(inherited.read_text().splitlines()), 1)
        self.assertIn(unlisted, inherited.read_text())

    def test_a_change_still_fails_where_it_is_worse_than_its_base(self):
        base = [
            rule(deadline=120),
            rule(MOVED),
            rule(SHORT, size="small", deadline=30),
            rule(SHARDED, size="small", shards=2),
        ]
        rows = row() + row(SHORT, deadline=30)

        def head(label, replacement):
            return [
                replacement if json.loads(line)["rule"]["name"] == label else line
                for line in base
            ]

        for field, graph, entries, errors in (
            (
                "unlisted budget rises",
                head(MOVED, rule(MOVED, timeout="long")),
                rows,
                (f"{MOVED}: unlisted test budget (medium, long, -)",),
            ),
            (
                "unlisted budget falls",
                head(MOVED, rule(MOVED, size="small", timeout="moderate")),
                rows,
                (),
            ),
            (
                "more shards",
                head(SHARDED, rule(SHARDED, size="small", shards=3)),
                rows,
                (f"{SHARDED}: unlisted shard_count 3",),
            ),
            (
                "new target",
                [*base, rule("//pkg:new_test")],
                rows,
                ("//pkg:new_test: unlisted test budget",),
            ),
            (
                "disagreeing row edited",
                base,
                row(deadline=150) + row(SHORT, deadline=30),
                ("exception disagrees with target (medium, moderate, 150 in list",),
            ),
            (
                "disagreeing target edited",
                head(LABEL, rule(deadline=100)),
                rows,
                (
                    "exception disagrees with target (medium, moderate, 180 in list, medium, moderate, 100 in graph)",
                ),
            ),
            (
                "row removed",
                base,
                row(SHORT, deadline=30),
                (f"{LABEL}: unlisted test budget (medium, moderate, 120)",),
            ),
            (
                "stale row edited",
                base,
                row() + row(SHORT, deadline=40),
                (f"{SHORT}: stale exception",),
            ),
            (
                "row added",
                base,
                rows + row(MOVED, deadline=None),
                ("exception added after the change base",),
            ),
        ):
            with self.subTest(field=field):
                self.check(graph, entries, base=base, errors=errors)

    def test_rose_is_judged_against_the_base_graph(self):
        base = [rule(timeout="eternal", deadline=180)]
        self.check([rule(timeout="eternal", deadline=180)], row(), base=base)
        self.check(
            [rule(timeout="eternal", deadline=200)],
            row(),
            base=base,
            errors=("deadline rose from 180 to 200", "exception disagrees with target"),
        )
        self.check(
            [rule(timeout="eternal", deadline=180)],
            row(),
            errors=(
                "timeout rose from moderate to eternal",
                "exception disagrees with target",
            ),
        )

    def test_a_row_keeps_no_budget_above_its_base_row_or_without_a_base_test(self):
        above_row = [rule(timeout="eternal", deadline=180), rule(SHORT, size="small", deadline=30)]
        stale_row = [rule(SHORT, size="small", deadline=30)]
        rows = row() + row(SHORT, deadline=30)
        for case, base, graph, entries, errors in (
            (
                "a row raised to the base graph's budget above it",
                above_row,
                above_row,
                row(timeout="eternal") + row(SHORT, deadline=30),
                (f"{LABEL}: timeout rose from moderate to eternal",),
            ),
            (
                "a move from a row the base graph's budget is above",
                above_row,
                [rule(MOVED, timeout="eternal", deadline=180), stale_row[0]],
                row(MOVED, timeout="eternal", moved_from=LABEL) + row(SHORT, deadline=30),
                (f"{MOVED}: timeout rose from moderate to eternal",),
            ),
            (
                "a new test that fills a row the base held for no test",
                stale_row,
                [rule(deadline=180), *stale_row],
                rows,
                (f"{LABEL}: the change base has no runnable {LABEL} whose budget",),
            ),
            (
                "the same, with the base's other row dropped",
                stale_row,
                [rule(deadline=180), *stale_row],
                row(),
                (f"{LABEL}: the change base has no runnable {LABEL} whose budget",),
            ),
            (
                "a move from a row the base held for no test",
                stale_row,
                [rule(MOVED, deadline=180), *stale_row],
                row(MOVED, moved_from=LABEL) + row(SHORT, deadline=30),
                (f"{MOVED}: the change base has no runnable {LABEL} whose budget",),
            ),
            ("an unchanged row the base held for no test", stale_row, stale_row, rows, ()),
        ):
            with self.subTest(case=case):
                self.check(graph, entries, base=base, errors=errors)

    def test_an_unread_base_graph_is_unknown_and_excuses_nothing(self):
        self.earlier.side_effect = ValueError(
            "cannot read the rule graph at change base x: bazel failed"
        )
        self.check(
            [rule(deadline=180), rule(MOVED)],
            row(),
            errors=(
                f"{MOVED}: unlisted test budget",
                "comparison UNKNOWN: cannot read the rule graph at change base x",
            ),
        )

    def test_ci_leg_timeouts_never_rise_appear_or_go(self):
        leg = self.work / size_ratchet.CI_LEG
        base_leg = self.base_files / size_ratchet.CI_LEG
        for path in (leg, base_leg):
            path.parent.mkdir(parents=True, exist_ok=True)
            self.addCleanup(path.unlink, missing_ok=True)
        targets = "SMOKE_IMAGE_TARGET=//p:smoke\nHELD_PORT_IMAGE_TARGET=//p:held\nOTHER_IMAGE_TARGET=//p:other\n"
        smoke = 'build_image A "a" "$r" \\\n  --test_timeout=1200 --test_env=A "$SMOKE_IMAGE_TARGET"\n'
        held = 'build_image B "b" "$r" --test_timeout=900 "$HELD_PORT_IMAGE_TARGET"\n'
        filters = "fast=(--test_timeout_filters=short,moderate)\n"
        base_leg.write_text(targets + smoke + held + filters)
        unread = "comparison UNKNOWN: .github/scripts/ci-leg.sh: "
        mangled = "x --test_time\\\\out"
        smoke_command = smoke.replace(" \\\n  ", " ").rstrip("\n")
        with_hash = smoke_command.replace(
            "--test_timeout", "--test_env=FOO=foo#bar --test_timeout"
        ) + "\n"
        mangled_with_flag = f"{smoke_command} {mangled.removeprefix('x ')}"
        for text, diagnostics in (
            (smoke + held + filters, ()),
            (smoke.replace("1200", "900") + held, ()),
            (smoke + held.replace("=900", " 900"), ()),
            (
                with_hash.replace("1200", "3600") + held,
                ("--test_timeout for //p:smoke rose from 1200 to 3600",),
            ),
            (
                with_hash.replace("--test_timeout=1200", "--test_time\\\nout=3600") + held,
                ("--test_timeout for //p:smoke rose from 1200 to 3600",),
            ),
            (with_hash.rstrip("\n") + " # not a flag: --test_timeout=3600\n" + held, ()),
            (smoke.rstrip("\n") + " # not a flag: --test_timeout=3600\n" + held, ()),
            (with_hash.replace("foo#bar", "'foo #bar'") + held, ()),
            (with_hash.replace("foo#bar", "foo\\ #bar") + held, ()),
            (
                smoke.replace("1200", "1201") + held,
                ("--test_timeout for //p:smoke rose from 1200 to 1201",),
            ),
            (
                smoke.replace("=1200", " 3600") + held,
                ("--test_timeout for //p:smoke rose from 1200 to 3600",),
            ),
            (
                smoke.replace("--test_timeout", '--test_"timeout"').replace("1200", "1201") + held,
                ("--test_timeout for //p:smoke rose from 1200 to 1201",),
            ),
            (
                smoke.replace("--test_timeout=1200 ", "") + held,
                ("--test_timeout=1200 for //p:smoke is removed",),
            ),
            (
                smoke + held.replace("HELD_PORT", "OTHER"),
                ("--test_timeout=900 for //p:other is new", "--test_timeout=900 for //p:held is removed"),
            ),
            (
                smoke + held + "bazel test --test_timeout=60,300 //x\n",
                (unread + "'bazel test --test_timeout=60,300 //x' passes --test_timeout to no one image target",),
            ),
            (
                smoke.replace("1200", '"$t"') + held,
                (unread + "//p:smoke: expected positive whole seconds, got '$t'",),
            ),
            (
                smoke + held + "t=--test_timeout=3600\n",
                (unread + "'t=--test_timeout=3600' is a --test_timeout form this check does not read",),
            ),
            (
                smoke + "# a note that ends in a backslash \\\n" + smoke.replace("1200", "3600") + held,
                (unread + "//p:smoke has more than one --test_timeout",),
            ),
            (
                smoke + "# an unmatched ' in a comment ending in a backslash \\\n" + smoke.replace("1200", "3600") + held,
                (unread + "//p:smoke has more than one --test_timeout",),
            ),
            (
                smoke + smoke.replace("--test_timeout=1200", "--test_time\\\nout=3600") + held,
                (unread + "//p:smoke has more than one --test_timeout",),
            ),
            (
                smoke + held + mangled + "\n",
                (unread + f"{mangled!r} spells --test_timeout in a form this check does not read",),
            ),
            (
                mangled_with_flag + "\n" + held,
                (unread + f"{mangled_with_flag!r} spells --test_timeout",),
            ),
        ):
            with self.subTest(text=text):
                leg.write_text(targets + text)
                self.check([rule(deadline=180)], row(), errors=diagnostics)

    def test_retiring_ci_leg_accepts_the_ci_pin_but_not_a_raise(self):
        base_leg = self.base_files / size_ratchet.CI_LEG
        base_leg.parent.mkdir(parents=True, exist_ok=True)
        base_leg.write_text(
            "IMAGE_TARGET=//p:image\n"
            'build_image A "a" "$r" --test_timeout=1200 "$IMAGE_TARGET"\n'
        )
        self.addCleanup(base_leg.unlink)
        workflow = Path(".github/workflows/ci.yaml")
        workflow.parent.mkdir(parents=True, exist_ok=True)
        self.addCleanup(workflow.unlink)
        for pin, errors in (
            ("60,300,900,4200", ()),
            ("60,300,1200,4200", ("--test_timeout=1200 exceeds the base's long timeout (900 s)",)),
            ("61", ("--test_timeout=61 exceeds the base's short timeout (60 s)",)),
        ):
            with self.subTest(pin=pin):
                workflow.write_text(f"steps:\n  - run: bazel test --test_timeout={pin} //p:all\n")
                self.check([rule(deadline=180)], row(), errors=errors)

    def test_later_changes_keep_the_base_pin_and_ignore_test_fixtures(self):
        workflow = Path(".github/workflows/ci.yaml")
        base_workflow = self.base_files / workflow
        pin = (
            "steps:\n  - run: |\n    bazel test //p:all \\\n"
            "      --test_time\"out\" '60,300,600,4200'\n"
            "    bash .github/scripts/nested/runner.sh\n"
            "    python3 .github/scripts/runner_test.py\n"
            "    bash .github/scripts/runner.test.sh\n"
            "    bash .github/scripts/testdata/run.sh\n"
        )
        for path in (workflow, base_workflow):
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(pin)
            self.addCleanup(path.unlink)
        for name in ("runner_test.py", "runner.test.sh", "testdata/run.sh", "not-run.sh"):
            fixture = Path(".github/scripts") / name
            fixture.parent.mkdir(parents=True, exist_ok=True)
            fixture.write_text("bazel test --test_timeout=1200 //p:all\n")
            self.addCleanup(fixture.unlink)
        runner = Path(".github/scripts/nested/runner.sh")
        runner.parent.mkdir(parents=True, exist_ok=True)
        child = runner.with_name("child.sh")
        runner.write_text("bash .github/scripts/nested/child.sh\n")
        child.write_text("bazel test --test_timeout=60 //p:all\n")
        self.addCleanup(runner.unlink)
        self.addCleanup(child.unlink)

        self.check([rule(deadline=180)], row())
        workflow.write_text(pin.replace(",600,", ",900,"))
        self.check(
            [rule(deadline=180)], row(),
            errors=(".github/workflows/ci.yaml: --test_timeout=900 exceeds the base's long timeout (600 s)",),
        )
        workflow.write_text(pin)
        child.write_text("bazel test --test_timeout=60,300,1200,4200 //p:all\n")
        self.check(
            [rule(deadline=180)], row(),
            errors=(".github/scripts/nested/child.sh: --test_timeout=1200 exceeds the base's long timeout (600 s)",),
        )

    def test_a_literal_pin_already_in_the_base_does_not_block(self):
        workflow = Path(".github/workflows/ci.yaml")
        for path in (workflow, self.base_files / workflow):
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text("steps:\n  - run: bazel test --test_timeout=60,300,1200,4200 //p:all\n")
            self.addCleanup(path.unlink)
        self.check([rule(deadline=180)], row())
        workflow.write_text(workflow.read_text().replace("1200", "1201"))
        self.check(
            [rule(deadline=180)], row(),
            errors=("--test_timeout=1201 exceeds the base's long timeout (900 s)",),
        )

    def test_base_pins_follow_the_base_workflow_and_script_from_git(self):
        with tempfile.TemporaryDirectory(dir=self.work) as directory, contextlib.chdir(directory):
            workflow = Path(".github/workflows/ci.yaml")
            workflow.parent.mkdir(parents=True)
            workflow.write_text("steps:\n  - run: bash ./run-ci.sh\n")
            script = Path("run-ci.sh")
            script.write_text("bazel test --test_timeout=60,300,700,4200 //p:all\n")
            subprocess.run(["git", "init", "-q"], check=True)
            subprocess.run(["git", "add", "--", str(workflow), str(script)], check=True)
            subprocess.run(
                ["git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
                 "commit", "-qm", "base"],
                check=True,
            )
            workflow.unlink()
            script.write_text("bazel test --test_timeout=60,300,800,4200 //p:all\n")
            self.assertEqual(base_ci_timeout_pins("HEAD"), {script: {(60, 300, 700, 4200)}})

    def test_only_a_tree_bazel_reads_the_same_rules_from_keeps_its_graph(self):
        with (
            tempfile.TemporaryDirectory(dir=self.work) as directory,
            contextlib.chdir(directory),
        ):

            def git(*args):
                return subprocess.check_output(
                    [
                        "git",
                        "-c",
                        "user.name=Fixture",
                        "-c",
                        "user.email=fixture@example.invalid",
                        *args,
                    ],
                    text=True,
                ).strip()

            Path("BUILD.bazel").write_text("sh_test(name = 't')\n")
            Path("defs.bzl").write_text("")
            Path("t.sh").write_text("")
            git("init", "-q")
            git("add", "-A")
            git("commit", "-q", "-m", "base")
            base = git("rev-parse", "HEAD")
            self.assertTrue(size_ratchet.same_rules(base))
            for change, edit, same in (
                (
                    "an edit of a file no rule is read from",
                    lambda: Path("t.sh").write_text("x\n"),
                    True,
                ),
                (
                    "an edit of a BUILD file",
                    lambda: Path("BUILD.bazel").write_text("sh_test(name = 'u')\n"),
                    False,
                ),
                (
                    "an edit of a Starlark file",
                    lambda: Path("defs.bzl").write_text("X = 1\n"),
                    False,
                ),
                ("an untracked file", lambda: Path("u.sh").write_text(""), False),
                ("a deleted file", lambda: Path("t.sh").unlink(), False),
            ):
                with self.subTest(change=change):
                    edit()
                    self.assertEqual(size_ratchet.same_rules(base), same)
                    git("checkout", "-q", "--", ".")
                    git("clean", "-qfd")
            with self.assertRaisesRegex(ValueError, "cannot check out change base"):
                size_ratchet.graph_at("0" * 40, Path(directory) / "scratch")

    def test_moves_and_splits_can_only_reuse_a_removed_budget(self):
        self.check(
            [rule(MOVED, deadline=120)], row(MOVED, deadline=120, moved_from=LABEL)
        )
        self.check(
            [rule(MOVED, deadline=181)],
            row(MOVED, deadline=181, moved_from=LABEL),
            errors=("deadline rose from 180 to 181",),
        )
        self.check(
            [rule(deadline=180), rule(MOVED, deadline=180)],
            row() + row(MOVED, moved_from=LABEL),
            errors=("source still has a head exception",),
        )
        self.check(
            [rule(MOVED, deadline=120), rule("//pkg:second_test", deadline=90)],
            row(MOVED, deadline=120, moved_from=LABEL)
            + row("//pkg:second_test", deadline=90, moved_from=LABEL),
        )

    def test_ci_timeout_flags_must_exist_once_and_never_increase(self):
        for text, diagnostic in (
            ("", "expected one test:ci --test_timeout= line"),
            (RC + RC, "expected one test:ci --test_timeout= line"),
            (RC.replace(",300,", ",301,"), "CI moderate timeout rose from 300 to 301"),
            (
                RC + "test:ci --config=ratchet_probe\n"
                "test:ratchet_probe --test_timeout=600,600,900,4200\n",
                "expected one test:ci --test_timeout= line",
            ),
            (
                RC + "try-import %workspace%/bazel/ratchet-probe.bazelrc\n",
                "rc imports can override the test timeouts",
            ),
        ):
            with self.subTest(text=text):
                size_ratchet.RC.write_text(text)
                self.check([rule(deadline=180)], row(), errors=(diagnostic,))

    def test_multiline_base_read_failure_marks_each_line_unknown(self):
        with patch.object(
            size_ratchet,
            "files_at",
            side_effect=ValueError("unable to read base\nmissing object"),
        ):
            self.check(
                [rule(size="small")],
                errors=(
                    "comparison UNKNOWN: unable to read base",
                    "comparison UNKNOWN: missing object",
                ),
            )

    def test_ci_uses_its_artifact_and_fails_if_missing_after_checking_head(self):
        os.environ.pop("LEGION_BASE_SHA")
        self.check([rule(size="small")], summary="comparison UNKNOWN (no change base)")
        runner = self.work / "runner"
        os.environ.update(GITHUB_ACTIONS="true", RUNNER_TEMP=str(runner))
        base_file = runner / "ci-targets/base.txt"
        base_file.parent.mkdir(parents=True, exist_ok=True)
        base_file.write_text(BASE + "\n")
        self.check([rule(size="small")], summary=f"change base {BASE}")
        base_file.unlink()
        self.check(
            [rule(MOVED)],
            errors=("unlisted test budget", "comparison UNKNOWN: cannot read"),
        )

    def test_bootstrap_compares_immutable_seed_and_rejects_foreign_base(self):
        # The real Git fixture proves ancestry and blob reads. Other cases only need base files;
        # they inject those bytes at the boundary to avoid dozens of identical Git calls.
        with (
            tempfile.TemporaryDirectory(dir=self.work) as directory,
            contextlib.chdir(directory),
        ):

            def git(*args, body=None):
                return subprocess.check_output(
                    [
                        "git",
                        "-c",
                        "user.name=Fixture",
                        "-c",
                        "user.email=fixture@example.invalid",
                        *args,
                    ],
                    input=body,
                    text=True,
                ).strip()

            git("init", "-q")
            tree = git("mktree", body="")
            anchor = git("commit-tree", tree, "-m", "seed")
            child = git("commit-tree", tree, "-p", anchor, "-m", "newer main")
            foreign = git("commit-tree", tree, "-m", "unrelated base")
            blob = git("hash-object", "-w", "--stdin", body=row())
            empty = Path("base")
            empty.mkdir()
            (empty / size_ratchet.RC).write_text(RC)
            with (
                patch.object(size_ratchet, "SEED_COMMIT", anchor),
                patch.object(size_ratchet, "SEED_BLOB", blob),
            ):
                with self.assertRaisesRegex(ValueError, "only the introducing change"):
                    size_ratchet.base_exceptions(foreign, empty)
                before, source = size_ratchet.base_exceptions(child, empty)
                self.assertIn(blob, source)
                raised = size_ratchet.read_exceptions(
                    row(deadline=181).encode(), "head"
                )
                problems = []
                size_ratchet.compare(
                    raised,
                    {LABEL: raised[LABEL].budget},
                    before,
                    size_ratchet.limits(empty / size_ratchet.RC),
                    problems,
                    {LABEL: before[LABEL].budget},
                )
                self.assertEqual(problems, [f"{LABEL}: deadline rose from 180 to 181"])
