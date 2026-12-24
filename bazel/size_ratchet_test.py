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

RC = "test:ci --test_timeout=60,300,900,4200\n"
LABEL = "//pkg:budget_test"
MOVED = "//pkg:moved_test"
SHORT = "//pkg:short_deadline"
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
        self.read_base_graph = size_ratchet.base_graph
        self.base_graph = self.enterContext(patch.object(size_ratchet, "base_graph"))

    def check(
        self, rules, rows="", *, errors=(), inherited=(), summary=None, base=BASE_RULES
    ):
        self.head_list.write_text(rows)
        self.base_graph.return_value = RuleGraph(base)
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            size_ratchet.check(RuleGraph(rules), self.work)
        actual = (self.work / "test-size-problems").read_text().splitlines()
        self.assertEqual(len(actual), len(errors), actual)
        for error in errors:
            self.assertTrue(any(error in line for line in actual), (error, actual))
        report = self.work / "test-size-inherited"
        warnings = report.read_text().splitlines() if report.is_file() else []
        self.assertEqual(len(warnings), len(inherited), warnings)
        for warning in inherited:
            self.assertTrue(
                any(warning in line for line in warnings), (warning, warnings)
            )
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

    def test_listed_shards_cannot_increase(self):
        diagnostic = f"{LABEL}: shard_count rose from 1 to 32"
        self.check([rule(deadline=180, shards=32)], row(), errors=(diagnostic,))
        sharded = (rule(deadline=180, shards=32),)
        self.check(sharded, row(), base=sharded)
        self.check([rule(deadline=180, shards=2)], row(), base=sharded)
        self.check(
            [rule(deadline=180, shards=1)], row(), base=(rule(deadline=180, shards=0),)
        )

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

    def test_inherited_size_findings_warn_but_added_or_increased_findings_fail(self):
        unlisted = rule(MOVED, size="small", timeout="moderate", deadline=120)
        sharded = "//pkg:sharded"
        base = (rule(deadline=180), unlisted, rule(sharded, size="small", shards=2))
        budget = f"{MOVED}: unlisted test budget (small, moderate, 120)"
        shard_count = f"{sharded}: unlisted shard_count 2"
        self.check(base, row(), inherited=(budget, shard_count), base=base)
        self.check(
            (*base, rule("//pkg:planted", size="small", timeout="moderate", deadline=120)),
            row(),
            errors=("//pkg:planted: unlisted test budget (small, moderate, 120)",),
            inherited=(budget, shard_count),
            base=base,
        )
        self.check(
            (base[0], rule(MOVED, size="small", timeout="moderate", deadline=121), base[2]),
            row(),
            errors=(f"{MOVED}: unlisted test budget (small, moderate, 121)",),
            inherited=(shard_count,),
            base=base,
        )
        self.check(
            (*base[:2], rule(sharded, size="small", shards=3)),
            row(),
            errors=(f"{sharded}: unlisted shard_count 3",),
            inherited=(budget,),
            base=base,
        )

    def test_unchanged_mismatch_and_stale_row_do_not_give_new_budget(self):
        base = (rule(deadline=181), rule(SHORT, size="small", deadline=30))
        self.check(
            base,
            row() + row(SHORT, deadline=30),
            inherited=(f"{LABEL}: exception disagrees", f"{SHORT}: stale exception"),
            base=base,
        )
        self.check(
            base,
            row(deadline=181) + row(SHORT, deadline=30),
            errors=(f"{LABEL}: deadline rose from 180 to 181",),
            inherited=(f"{SHORT}: stale exception",),
            base=base,
        )
        self.check(
            (rule(deadline=180),),
            row(),
            errors=(f"{LABEL}: the change base has no runnable {LABEL}",),
            base=(base[1],),
        )

    def test_unreadable_base_graph_does_not_excuse_a_finding(self):
        self.base_graph.side_effect = ValueError("cannot query base rules")
        self.check(
            (rule(MOVED),),
            errors=(
                f"{MOVED}: unlisted test budget",
                "comparison UNKNOWN: cannot query base rules",
            ),
        )

    def test_empty_base_graph_is_unknown(self):
        self.check(
            (rule(MOVED),),
            errors=(
                f"{MOVED}: unlisted test budget",
                "comparison UNKNOWN: the rule graph contains no runnable tests",
            ),
            base=(),
        )

    def test_moves_can_only_reuse_a_removed_budget(self):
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

    def test_removed_exception_can_only_move_once(self):
        unrelated = "//unrelated:other_test"
        self.check(
            [rule(MOVED, deadline=120), rule(unrelated, deadline=90)],
            row(MOVED, deadline=120, moved_from=LABEL)
            + row(unrelated, deadline=90, moved_from=LABEL),
            errors=(f"{unrelated}: from {LABEL}: source already moved to {MOVED}",),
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
        ):
            with self.subTest(text=text):
                size_ratchet.RC.write_text(text)
                self.check([rule(deadline=180)], row(), errors=(diagnostic,))

    def test_ci_timeout_parser_rejects_rc_import_directives(self):
        for directive in (
            'import "%workspace%/bazel/other.bazelrc"',
            "try-import %workspace%/bazel/other.bazelrc",
            "try-import-if-bazel-version >=8.0.0 %workspace%/bazel/other.bazelrc",
            "'try-import-if-bazel-version' >=8.0.0 %workspace%/bazel/other.bazelrc",
            "try-import-if-bazel-\\\nversion >=8.0.0 %workspace%/bazel/other.bazelrc",
            "'try\\-import' %workspace%/bazel/other.bazelrc",
            "'' import %workspace%/bazel/other.bazelrc",
            "import-if-future %workspace%/bazel/other.bazelrc",
            "try-import-experimental %workspace%/bazel/other.bazelrc",
        ):
            with self.subTest(directive=directive):
                size_ratchet.RC.write_text(f"{RC}  {directive}\n")
                self.check(
                    [rule(deadline=180)],
                    row(),
                    errors=("rc imports can override the test timeouts",),
                )
        size_ratchet.RC.write_text(f"{RC}# import %workspace%/bazel/other.bazelrc\n")
        self.check([rule(deadline=180)], row())

    def test_reuses_head_graph_only_when_rule_inputs_are_unchanged(self):
        self.base_graph.side_effect = self.read_base_graph
        with (
            tempfile.TemporaryDirectory(dir=self.work) as directory,
            contextlib.chdir(directory),
        ):
            size_ratchet.EXCEPTIONS.parent.mkdir()
            files = {
                "BUILD.bazel": 'sh_test(name = "budget_test", srcs = ["t.sh"])\n',
                "defs.bzl": "",
                "t.sh": "",
                str(size_ratchet.RC): RC,
                str(size_ratchet.EXCEPTIONS): row(),
            }
            for path, content in files.items():
                Path(path).write_text(content)
            git("init", "-q")
            git("add", "-A")
            git("commit", "-q", "-m", "base")
            os.environ["LEGION_BASE_SHA"] = git("rev-parse", "HEAD")
            graph = RuleGraph([rule(deadline=180)])
            for name, content, queries in (
                ("t.sh", "echo changed\n", 0),
                ("BUILD.bazel", files["BUILD.bazel"] + "exports_files([])\n", 1),
                ("defs.bzl", "X = 1\n", 1),
                (str(size_ratchet.RC), RC + "test:ci --test_output=errors\n", 1),
                ("new.sh", "", 1),
                ("t.sh", None, 1),
            ):
                with self.subTest(path=name, content=content):
                    path = Path(name)
                    if content is None:
                        path.unlink()
                    else:
                        path.write_text(content)
                    try:
                        with patch.object(RuleGraph, "load", return_value=graph) as query:
                            size_ratchet.check(graph, self.work)
                        self.assertEqual(
                            (self.work / "test-size-problems").read_text(), ""
                        )
                        self.assertEqual(query.call_count, queries)
                    finally:
                        if name in files:
                            path.write_text(files[name])
                        else:
                            path.unlink()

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

    def test_ci_requires_explicit_base_after_checking_head(self):
        os.environ.pop("LEGION_BASE_SHA")
        self.check([rule(size="small")], summary="comparison UNKNOWN (no change base)")
        runner = self.work / "runner"
        os.environ.update(GITHUB_ACTIONS="true", RUNNER_TEMP=str(runner))
        base_file = runner / "ci-targets/base.txt"
        base_file.parent.mkdir(parents=True, exist_ok=True)
        base_file.write_text(BASE + "\n")

        self.check(
            [rule(MOVED)],
            errors=("unlisted test budget", "comparison UNKNOWN: LEGION_BASE_SHA"),
        )
        os.environ["LEGION_BASE_SHA"] = BASE
        self.check([rule(size="small")], summary=f"change base {BASE}")

    def test_bootstrap_compares_immutable_seed_and_rejects_foreign_base(self):
        with (
            tempfile.TemporaryDirectory(dir=self.work) as directory,
            contextlib.chdir(directory),
        ):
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
