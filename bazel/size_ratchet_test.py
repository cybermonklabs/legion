"""Exercise the test budget check without starting Bazel."""

import contextlib
import io
import json
import os
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest.mock import Mock, patch

import size_ratchet
from bazel_patterns import RuleGraph
from ratchet_moves import split_suites

RC = "test:ci --test_timeout=60,300,900,4200\n"
WORKFLOW = Path(".github/workflows/ci.yaml")
WORKFLOW_PIN = "60,300,900,4200"
LABEL = "//pkg:budget_test"
MOVED = "//pkg:moved_test"
SHORT = "//pkg:short_deadline"
SHARDED = "//pkg:sharded_test"
TAKER = "//pkg:taker_a_test"
SECOND_TAKER = "//pkg:taker_b_test"
BASE = "a" * 40
NATIVE_REFILL_ARGS = (
    "3600",
    "$(rootpath //bazel/sh:harness.sh)",
    "packages/envoy/scripts/e2e-refill.sh",
    "--binaries",
    "$(rootpath :e2e_refill_binaries)",
    "--listener-bin",
    "$(rootpath //packages/envoy/cmd/listener:listener)",
    "--original-fixtures",
    "--scenario",
    "all",
)


def workflow(pin=WORKFLOW_PIN):
    command = "      - run: bazel test --config=ci //pkg:all\n"
    if pin is not None:
        command = (
            "      - run: |\n          bazel test --config=ci //pkg:all \\\n"
            f"            --test_timeout={pin}\n"
        )
    return "jobs:\n  ci:\n    steps:\n" + command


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
    srcs=(),
    args=(),
    platforms=(),
    kind="sh_test",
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
            {"name": "srcs", "stringListValue": list(srcs)},
            {"name": "args", "stringListValue": list(args)},
            {"name": "target_compatible_with", "stringListValue": list(platforms)},
            {"name": "shard_count", "intValue": shards},
        )
    )
    return json.dumps(
        {
            "type": "RULE",
            "rule": {"name": label, "ruleClass": kind, "attribute": attrs},
        }
    )


def suite(label, parts, tags=("manual",)):
    return json.dumps({"type": "RULE", "rule": {
        "name": label, "ruleClass": "test_suite", "ruleInput": list(parts),
        "attribute": [{"name": "tags", "stringListValue": list(tags)}],
    }})


def native_refill_rule(**overrides):
    settings = dict(
        size="small", timeout="eternal", deadline=3600, tags=("manual",), shards=0,
        srcs=("//bazel/sh:deadline.sh",), args=NATIVE_REFILL_ARGS,
        platforms=("@@platforms//os:linux", "@@platforms//cpu:aarch64"),
    )
    record = json.loads(rule("//packages/envoy/scripts:e2e_refill_native", **(settings | overrides)))
    record["rule"]["attribute"].extend((
        {"name": "data", "type": "LABEL_LIST", "stringListValue": [
            "//bazel/sh:harness.sh",
            "//packages/envoy/scripts:e2e-refill.sh",
            "//packages/envoy/scripts:e2e-refill-live.sh",
            "//packages/envoy/scripts:lib/listener-rig.sh",
            "//packages/envoy/scripts:lib/nats-host.sh",
            "//packages/envoy/scripts:e2e_refill_binaries",
            "//bazel/tools:nats_server_2_14_10",
            "//packages/envoy/cmd/listener:listener",
            "//:bazel_pins",
        ]},
        *({"name": name, "type": "BOOLEAN", "booleanValue": False, "explicitlySpecified": False,
           "intValue": 0, "stringValue": "false"} for name in ("local", "flaky")),
        {
            "name": "env", "type": "STRING_DICT", "explicitlySpecified": True,
            "stringDictValue": [{
                "key": "REFILL_LEGACY_NATS_RUNFILE",
                "value": "$(rlocationpath //bazel/tools:nats_server_2_14_10)",
            }],
        },
        {"name": "env_inherit", "type": "STRING_LIST", "explicitlySpecified": False},
    ))
    return json.dumps(record)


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
        (cls.base_files / WORKFLOW).parent.mkdir(parents=True)
        cls.head_list = cls.work / size_ratchet.EXCEPTIONS
        cls.head_list.parent.mkdir()

    def setUp(self):
        self.enterContext(contextlib.chdir(self.work))
        size_ratchet.RC.write_text(RC)
        (self.base_files / size_ratchet.RC).write_text(RC)
        (self.base_files / WORKFLOW).write_text(
            "jobs:\n  ci:\n    steps:\n      - run: bazel test --config=ci //pkg:all\n"
        )
        WORKFLOW.parent.mkdir(parents=True, exist_ok=True)
        WORKFLOW.write_text(workflow())
        self.enterContext(patch.dict(os.environ, {"LEGION_BASE_SHA": BASE}))
        os.environ.pop("CI_COMPARISON_KIND", None)
        os.environ.pop("GITHUB_ACTIONS", None)
        self.read_base_files = size_ratchet.files_at
        self.enterContext(
            patch.object(size_ratchet, "files_at", return_value=self.base_files)
        )
        self.read_base_graph = size_ratchet.base_graph
        self.base_graph = self.enterContext(patch.object(size_ratchet, "base_graph"))

    def check(
        self, rules, rows="", *, errors=(), summary=None, base=BASE_RULES, base_rules=None
    ):
        self.head_list.write_text(rows)
        self.base_graph.return_value = RuleGraph(base)
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            result = size_ratchet.check(RuleGraph(rules), self.work, base_rules=base_rules)
        actual = result.errors
        self.assertEqual(len(actual), len(errors), actual)
        for error in errors:
            self.assertTrue(any(error in line for line in actual), (error, actual))
        if summary:
            self.assertIn(summary, output.getvalue())
        return result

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

    def test_a_moved_row_keeps_the_shard_count_of_its_source(self):
        sharded = (rule(deadline=180, shards=4),)
        self.check([rule(MOVED, deadline=180, shards=4)], row(MOVED, moved_from=LABEL), base=sharded)
        self.check(
            [rule(MOVED, deadline=180, shards=5)],
            row(MOVED, moved_from=LABEL),
            base=sharded,
            errors=(f"{MOVED}: shard_count rose from 4 to 5",),
        )

    def test_a_historical_move_cannot_supply_shards_to_a_returning_target(self):
        replacement = "//pkg:replacement_test"
        old_test = rule(deadline=180, shards=4)
        replacement_test = rule(replacement, deadline=180, shards=4)
        new_test = rule(MOVED, size="small", shards=4)
        historical_row = row(MOVED, size="small", timeout="short", deadline=None, moved_from=LABEL)
        self.addCleanup(self.base_list.write_text, self.base_list.read_text())

        self.base_list.write_text(row() + row(replacement))
        first_move = historical_row + row(replacement)
        self.check([new_test, replacement_test], first_move, base=[old_test, replacement_test])

        self.base_list.write_text(first_move)
        second_move = historical_row + row(moved_from=replacement)
        self.check([old_test], second_move, base=[new_test, replacement_test])

        self.base_list.write_text(second_move)
        errors = (f"{MOVED}: shard_count rose from 1 to 4",)
        with self.subTest(source="kept"):
            self.check([old_test, new_test], second_move, base=[old_test], errors=errors)
        with self.subTest(source="moved again"):
            self.check(
                [new_test, rule(SHARDED, deadline=180, shards=4)],
                historical_row + row(SHARDED, moved_from=LABEL),
                base=[old_test],
                errors=errors,
            )

    def test_only_one_new_destination_can_keep_the_sources_shards(self):
        self.check(
            [rule(MOVED, deadline=180, shards=4), rule(SHARDED, deadline=180, shards=4)],
            row(MOVED, moved_from=LABEL) + row(SHARDED, moved_from=LABEL),
            base=[rule(deadline=180, shards=4)],
            errors=(
                f"{SHARDED}: from {LABEL}: source already moved to {MOVED}",
                f"{SHARDED}: shard_count rose from 1 to 4",
            ),
        )

    def use_sharded_base(self):
        """List SHARDED (medium, moderate, 120 s) at the change base for the rest of the test."""
        self.addCleanup(self.base_list.write_text, self.base_list.read_text())
        self.base_list.write_text(row(SHARDED, deadline=120))

    def test_a_new_single_shard_target_takes_one_shard_its_source_gives_up(self):
        self.use_sharded_base()
        self.check(
            [rule(SHARDED, deadline=120, shards=23), rule(TAKER, deadline=120)],
            row(SHARDED, deadline=120) + row(TAKER, deadline=120, moved_from=SHARDED),
            base=[rule(SHARDED, deadline=120, shards=24)],
            summary="compared 2 exceptions",
        )

    def test_a_new_budget_that_names_no_source_fails_beside_a_dropped_shard(self):
        self.use_sharded_base()
        listed = row(SHARDED, deadline=120)
        for name, rows, error in (
            ("no row", listed, f"{TAKER}: unlisted test budget (medium, moderate, 120)"),
            ("no from", listed + row(TAKER, deadline=120), f"{TAKER}: exception added after the change base"),
        ):
            with self.subTest(name):
                self.check(
                    [rule(SHARDED, deadline=120, shards=23), rule(TAKER, deadline=120)],
                    rows,
                    base=[rule(SHARDED, deadline=120, shards=24)],
                    errors=(error,),
                )

    def test_a_source_whose_shard_count_did_not_drop_gives_no_shard(self):
        self.use_sharded_base()
        self.check(
            [rule(SHARDED, deadline=120, shards=24), rule(TAKER, deadline=120)],
            row(SHARDED, deadline=120) + row(TAKER, deadline=120, moved_from=SHARDED),
            base=[rule(SHARDED, deadline=120, shards=24)],
            errors=(
                (
                    f"{TAKER}: from {SHARDED}: source still has a head exception, "
                    "and its shard_count did not drop (24 at the change base, 24 in this tree)"
                ),
            ),
        )

    def test_a_source_gives_no_more_shards_than_its_shard_count_drops(self):
        self.use_sharded_base()
        takers = [rule(TAKER, deadline=120), rule(SECOND_TAKER, deadline=120)]
        rows = (
            row(SHARDED, deadline=120)
            + row(TAKER, deadline=120, moved_from=SHARDED)
            + row(SECOND_TAKER, deadline=120, moved_from=SHARDED)
        )
        base = [rule(SHARDED, deadline=120, shards=24)]
        self.check(
            [rule(SHARDED, deadline=120, shards=23), *takers],
            rows,
            base=base,
            errors=(
                (
                    f"{SECOND_TAKER}: from {SHARDED}: source still has a head exception, "
                    f"and it gave up 1 shard, which {TAKER} takes"
                ),
            ),
        )
        self.check([rule(SHARDED, deadline=120, shards=22), *takers], rows, base=base)

    def test_a_taker_whose_budget_is_refused_leaves_the_shard_to_the_next(self):
        self.use_sharded_base()
        self.check(
            [
                rule(SHARDED, deadline=120, shards=23),
                rule(TAKER, size="large", timeout="moderate", deadline=120),
                rule(SECOND_TAKER, deadline=120),
            ],
            row(SHARDED, deadline=120)
            + row(TAKER, size="large", deadline=120, moved_from=SHARDED)
            + row(SECOND_TAKER, deadline=120, moved_from=SHARDED),
            base=[rule(SHARDED, deadline=120, shards=24)],
            errors=(f"{TAKER}: size rose from medium to large",),
        )

    def test_a_test_that_takes_a_shard_keeps_its_sources_size_timeout_and_deadline(self):
        self.use_sharded_base()
        for name, taker, listed, error in (
            (
                "larger size",
                rule(TAKER, size="large", timeout="moderate", deadline=120),
                row(TAKER, size="large", deadline=120, moved_from=SHARDED),
                f"{TAKER}: size rose from medium to large",
            ),
            (
                "longer timeout",
                rule(TAKER, timeout="long", deadline=120),
                row(TAKER, timeout="long", deadline=120, moved_from=SHARDED),
                f"{TAKER}: timeout rose from moderate to long",
            ),
            (
                "higher deadline",
                rule(TAKER, deadline=180),
                row(TAKER, deadline=180, moved_from=SHARDED),
                f"{TAKER}: deadline rose from 120 to 180",
            ),
            (
                "no deadline",
                rule(TAKER),
                row(TAKER, deadline=None, moved_from=SHARDED),
                f"{TAKER}: removing deadline 120 raises the cap to 300",
            ),
            (
                "smaller size",
                rule(TAKER, size="small", timeout="moderate", deadline=120),
                row(TAKER, size="small", deadline=120, moved_from=SHARDED),
                (
                    f"{TAKER}: from {SHARDED}: a test that takes a shard keeps the size and timeout "
                    "of its source (medium, moderate), not (small, moderate)"
                ),
            ),
            (
                "two shards",
                rule(TAKER, deadline=120, shards=2),
                row(TAKER, deadline=120, moved_from=SHARDED),
                f"{TAKER}: shard_count rose from 1 to 2",
            ),
        ):
            with self.subTest(name):
                self.check(
                    [rule(SHARDED, deadline=120, shards=23), taker],
                    row(SHARDED, deadline=120) + listed,
                    base=[rule(SHARDED, deadline=120, shards=24)],
                    errors=(error,),
                )

    def test_only_a_new_test_takes_a_shard(self):
        self.use_sharded_base()
        self.check(
            [rule(SHARDED, deadline=120, shards=23), rule(TAKER, deadline=120)],
            row(SHARDED, deadline=120) + row(TAKER, deadline=120, moved_from=SHARDED),
            base=[rule(SHARDED, deadline=120, shards=24), rule(TAKER, size="small")],
            errors=(
                (
                    f"{TAKER}: from {SHARDED}: source still has a head exception, and {TAKER} "
                    "runs at the change base: only a new test takes a shard its source gives up"
                ),
            ),
        )

    def test_a_source_that_no_longer_runs_gives_no_shard(self):
        self.use_sharded_base()
        result = self.check(
            [rule(TAKER, deadline=120)],
            row(SHARDED, deadline=120) + row(TAKER, deadline=120, moved_from=SHARDED),
            base=[rule(SHARDED, deadline=120, shards=24)],
            errors=(
                (
                    f"{TAKER}: from {SHARDED}: source still has a head exception, "
                    "and it is no runnable test both at the change base and in this tree"
                ),
            ),
        )
        self.assertEqual(len(result.warnings), 1, result.warnings)
        self.assertIn(f"{SHARDED}: stale exception", result.warnings[0])

    def test_rows_must_match_head(self):
        self.check(
            [rule(deadline=180)],
            row(deadline=120),
            errors=("exception disagrees with target",),
        )
        self.check([rule(size="small")], row(), errors=("stale exception",))
        self.check([], errors=("the rule graph contains no runnable tests",))

    def test_deleted_target_with_retained_row_warns(self):
        warnings = self.check([BASE_RULES[1]], row(), base=BASE_RULES).warnings
        self.assertEqual(len(warnings), 1, warnings)
        self.assertIn(LABEL, warnings[0])

    def test_dispatch_new_slow_targets_still_fail(self):
        hold = "//packages/envoy/cmd/dispatch:dispatch_hold_bounds_test"
        cipher = "//packages/envoy/internal/cipher/ciphertest:ciphertest_test"
        self.check(
            [BASE_RULES[0], rule(hold, timeout="long", deadline=720), rule(cipher)],
            row(),
            errors=(
                f"{hold}: unlisted test budget (medium, long, 720)",
                f"{cipher}: unlisted test budget (medium, moderate, -)",
            ),
        )

    def test_telemetry_four_way_split_still_rejects_three_extra_moves(self):
        prefix = "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_linear_"
        source = prefix + "views_test"
        parts = [
            (prefix + name + "_test", deadline)
            for name, deadline in (
                ("claim_intervals", 300),
                ("claim_views_memory", 180),
                ("claim_visits", 300),
                ("views_quadratic", 300),
            )
        ]
        self.base_list.write_text(row(source, deadline=300))
        self.addCleanup(self.base_list.write_text, row() + row(SHORT, deadline=30))
        self.check(
            [rule(part, deadline=deadline) for part, deadline in parts],
            "".join(row(part, deadline=deadline, moved_from=source) for part, deadline in parts),
            base=[rule(source, deadline=300)],
            errors=tuple(
                f"{part}: from {source}: source already moved to {parts[0][0]}"
                for part, _ in parts[1:]
            ),
        )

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

    def test_native_refill_budget_is_approved_without_a_ledger_row(self):
        native = "//packages/envoy/scripts:e2e_refill_native"
        approved = native_refill_rule()
        ordinary = row() + row(SHORT, deadline=30)
        approval = "native refill budget approved by"
        native_row = row(native, size="small", timeout="eternal", deadline=3600)
        with patch("bazel_patterns.query_lines", return_value=[approved]):
            self.check([*BASE_RULES, approved], ordinary, summary=approval)
            self.check([*BASE_RULES, approved], ordinary + native_row,
                       errors=(f"{native}: native refill budget has no exception row",))
            self.addCleanup(self.base_list.write_text, self.base_list.read_text())
            self.base_list.write_text(ordinary + native_row)
            self.check([*BASE_RULES, approved], ordinary, base=[*BASE_RULES, approved], summary=approval)
            self.check([*BASE_RULES, approved], ordinary + native_row, base=[*BASE_RULES, approved],
                       errors=(f"{native}: native refill budget has no exception row",))

    def test_retained_native_refill_is_checked_even_when_short_or_an_alias(self):
        native = "//packages/envoy/scripts:e2e_refill_native"
        approved = native_refill_rule()
        ordinary = row() + row(SHORT, deadline=30)
        for changed in (native_refill_rule(timeout="short", deadline=None), native_refill_rule(kind="alias")):
            with self.subTest(changed=json.loads(changed)["rule"]["ruleClass"]):
                with patch("bazel_patterns.query_lines", return_value=[approved]):
                    self.check([*BASE_RULES, changed], ordinary, base=[*BASE_RULES, approved],
                               errors=(f"{native}: native refill budget requires",))

    def test_native_refill_allowance_does_not_admit_another_target(self):
        native = "//packages/envoy/scripts:e2e_refill_native"
        original = "//packages/envoy/scripts:e2e_refill"
        sanctioned = dict(
            size="small", timeout="eternal", deadline=3600, tags=("manual",), shards=0,
            srcs=("//bazel/sh:deadline.sh",), args=NATIVE_REFILL_ARGS,
            platforms=("@@platforms//os:linux", "@platforms//cpu:aarch64"),
        )
        old_rule = rule(original, size="small", shards=7)
        old_row = row(original, size="small", timeout="short", deadline=None)
        self.base_list.write_text(old_row)
        self.addCleanup(self.base_list.write_text, row() + row(SHORT, deadline=30))

        approved = native_refill_rule()
        self.enterContext(patch("bazel_patterns.query_lines", return_value=[approved]))
        self.check([old_rule, approved], old_row, base=[old_rule])
        self.check([old_rule, approved], old_row, base=[old_rule, approved])
        for other in ("//packages/envoy/scripts:e2e_refill_other", native + "_shard_0"):
            with self.subTest(other=other):
                self.check([old_rule, approved, rule(other, **sanctioned)], old_row, base=[old_rule],
                           errors=(f"{other}: unlisted test budget",))
                self.check(
                    [old_rule, approved, rule(other, **sanctioned)],
                    old_row + row(other, size="small", timeout="eternal", deadline=3600), base=[old_rule],
                    errors=(f"{other}: exception added after the change base",),
                )
        self.check(
            [rule(original, **sanctioned), native_refill_rule()],
            old_row, base=[old_rule],
            errors=("timeout rose from short to eternal", "exception disagrees with target"),
        )
        self.check(
            [old_rule, native_refill_rule(deadline=3601)],
            old_row, base=[old_rule], errors=("native refill budget requires",),
        )
        for change in (
            {"tags": ()},
            {"tags": ("manual", "no-sandbox")},
            {"platforms": ("@platforms//os:linux",)},
            {"srcs": ("//pkg:other.sh",)},
            {"args": ("3601", *NATIVE_REFILL_ARGS[1:])},
        ):
            with self.subTest(change=change):
                self.check(
                    [old_rule, native_refill_rule(**change)], old_row,
                    base=[old_rule], errors=("native refill budget requires",),
                )
        self.check(
            [old_rule, native_refill_rule(shards=2)], old_row,
            base=[old_rule], errors=("native refill budget requires",),
        )

    def test_native_refill_rejects_agreeing_wrong_declarations(self):
        native = "//packages/envoy/scripts:e2e_refill_native"
        entries = row() + row(SHORT, deadline=30)
        for change in (
            {"platforms": ("@@platforms//os:linux",)},
            {"srcs": ("//pkg:other.sh",)},
            {"tags": ("manual", "no-sandbox")},
            {"kind": "py_test"},
            {"shards": 1},
        ):
            changed = native_refill_rule(**change)
            with self.subTest(change=change), patch("bazel_patterns.query_lines", return_value=[changed]):
                self.check([*BASE_RULES, changed], entries, errors=(f"{native}: native refill budget requires",))

    def test_native_refill_rejects_substitutions_in_both_query_results(self):
        for first, last, replacement in (
            (1, 2, ("$(rootpath //pkg:other.sh)",)),
            (2, 3, ("packages/envoy/scripts/other.sh",)),
            (4, 5, ("$(rootpath :other_binaries)",)),
            (6, 7, ("$(rootpath :other_listener)",)),
            (7, 8, ()),
            (9, 10, ("ci-reconnect",)),
            (10, 10, ("--scenario", "ci-reconnect")),
        ):
            with self.subTest(first=first, last=last, replacement=replacement):
                args = NATIVE_REFILL_ARGS[:first] + replacement + NATIVE_REFILL_ARGS[last:]
                changed = native_refill_rule(args=args)
                with patch("bazel_patterns.query_lines", return_value=[changed]):
                    self.check(
                        [*BASE_RULES, changed],
                        row() + row(SHORT, deadline=30),
                        errors=("native refill budget requires",),
                    )

    def test_service_wrapper_cannot_hide_the_native_refill_budget(self):
        native = "//packages/envoy/scripts:e2e_refill_native"
        ordinary = "//pkg:ordinary_service"

        def wrapped_test(label, wrapper):
            inner = rule(
                label, size="small", timeout="eternal", deadline=3600,
                tags=("manual", "ci-service-inner"), shards=0,
                srcs=("//bazel/sh:deadline.sh",), args=NATIVE_REFILL_ARGS,
                platforms=("@platforms//os:linux", "@platforms//cpu:aarch64"),
            )
            outer = json.loads(rule(wrapper, size="small", deadline=60))
            outer["rule"]["ruleClass"] = "timed_service_test"
            outer["rule"]["attribute"].append({"name": "service", "stringValue": label})
            return inner, json.dumps(outer)

        self.check(
            [*BASE_RULES, *wrapped_test(native, "//pkg:native_wrapper"),
             *wrapped_test(ordinary, "//pkg:ordinary_wrapper")],
            row() + row(SHORT, deadline=30),
            errors=(f"{native}: native refill budget requires",),
        )

    def test_native_refill_allowance_cannot_be_transferred(self):
        native = "//packages/envoy/scripts:e2e_refill_native"
        other = "//pkg:replacement"
        original = native_refill_rule()
        self.base_list.write_text("")
        self.addCleanup(self.base_list.write_text, row() + row(SHORT, deadline=30))
        for source in (native, "/" + native, "//packages:envoy/scripts/e2e_refill_native"):
            with self.subTest(source=source):
                self.check(
                    [rule(other, size="small", timeout="eternal", deadline=3600)],
                    row(other, size="small", timeout="eternal", deadline=3600, moved_from=source),
                    base=[original], errors=("native refill budget cannot be transferred",),
                )

    def test_native_refill_refuses_incoming_move_and_passes_without_a_row(self):
        native = "//packages/envoy/scripts:e2e_refill_native"
        budget = dict(size="small", timeout="eternal", deadline=3600)
        self.base_list.write_text(row(MOVED, **budget))
        self.addCleanup(self.base_list.write_text, row() + row(SHORT, deadline=30))
        approved = native_refill_rule()
        base = [rule(MOVED, **budget)]
        with patch("bazel_patterns.query_lines", return_value=[approved]):
            for dest in (native, "/" + native, "//packages:envoy/scripts/e2e_refill_native"):
                with self.subTest(dest=dest):
                    self.check(
                        [approved], row(dest, moved_from=MOVED, **budget),
                        base=base, errors=(f"{dest}: from {MOVED}: native refill budget cannot be transferred",),
                    )
            self.check([approved], base=base)

    def test_native_refill_requires_independent_literal_attributes_and_keeps_flat_data(self):
        native = "//packages/envoy/scripts:e2e_refill_native"
        flat = json.loads(native_refill_rule())
        flat_data = next(attr["stringListValue"] for attr in flat["rule"]["attribute"] if attr["name"] == "data")
        flat["rule"]["attribute"] = [
            attr for attr in flat["rule"]["attribute"] if attr["name"] not in ("local", "flaky")
        ]
        flat_answer = [*BASE_RULES, json.dumps(flat)]
        saved = self.work / "saved-native.rules"
        saved.write_text("\n".join(flat_answer) + "\n")
        self.addCleanup(saved.unlink)
        self.head_list.write_text(row())
        self.base_graph.return_value = RuleGraph(BASE_RULES)
        for shape, use_saved in (
            ("conditional", True), ("conditional", False), ("duplicate", False),
            ("conditional data", True), ("conditional data", False),
            ("literal", True), ("literal", False), ("empty", True), ("changed args", True),
            ("changed kind", True),
            ("missing shard count", True), ("foreign exact rule", True),
        ):
            with self.subTest(shape=shape, use_saved=use_saved):
                raw = json.loads(native_refill_rule())
                attrs = {attr["name"]: attr for attr in raw["rule"]["attribute"]}
                if shape in ("conditional", "conditional data"):
                    name = "data" if shape == "conditional data" else "target_compatible_with"
                    labels = attrs[name].pop("stringListValue")
                    attrs[name].update({
                        "type": "SELECTOR_LIST",
                        "selectorList": {"type": "LABEL_LIST", "elements": [{"entries": [
                            {"label": "//pkg:arm", "stringListValue": labels},
                            {"label": "//conditions:default", "stringListValue": []},
                        ]}]},
                    })
                elif shape == "duplicate":
                    attrs["target_compatible_with"]["stringListValue"].append("@platforms//os:linux")
                elif shape == "changed args":
                    attrs["args"]["stringListValue"].append("extra")
                elif shape == "changed kind":
                    raw["rule"]["ruleClass"] = "py_test"
                elif shape == "missing shard count":
                    raw["rule"]["attribute"].remove(attrs["shard_count"])
                elif shape == "foreign exact rule":
                    raw["rule"]["name"] = "//pkg:other"

                def query(pattern, output, flags, **kwargs):
                    if pattern == "//...":
                        return flat_answer
                    self.assertEqual(pattern, native)
                    self.assertIn("--noproto:flatten_selects", flags)
                    return [] if shape == "empty" else [json.dumps(raw)]

                with patch("bazel_patterns.query_lines", side_effect=query):
                    graph = RuleGraph.load(saved if use_saved else None)
                    result = size_ratchet.check(graph, self.work)
                self.assertEqual(graph.values(native, "data"), tuple(flat_data))
                if shape == "literal":
                    self.assertEqual(result.errors, [])
                else:
                    self.assertEqual(len(result.errors), 1, result.errors)
                    diagnostic = (
                        "could not verify the literal native refill attributes"
                        if shape in ("empty", "foreign exact rule") else "native refill budget requires"
                    )
                    self.assertIn(diagnostic, result.errors[0])

    def test_native_refill_requires_observed_nonlocal_nonflaky_execution(self):
        native = "//packages/envoy/scripts:e2e_refill_native"
        entries = row() + row(SHORT, deadline=30)
        flattened = json.loads(native_refill_rule())
        flattened["rule"]["attribute"] = [
            attr for attr in flattened["rule"]["attribute"] if attr["name"] not in ("local", "flaky")
        ]
        flat_line = json.dumps(flattened)
        with patch("bazel_patterns.query_lines", return_value=[native_refill_rule()]):
            self.check([*BASE_RULES, flat_line], entries)
        for flag in ("local", "flaky"):
            for shape in ("enabled", "absent", "unknown value"):
                exact = json.loads(native_refill_rule())
                attrs = exact["rule"]["attribute"]
                attr = next(attr for attr in attrs if attr["name"] == flag)
                if shape == "enabled":
                    attr.update(booleanValue=True, intValue=1, stringValue="true", explicitlySpecified=True)
                elif shape == "absent":
                    attrs.remove(attr)
                else:
                    for field in ("booleanValue", "intValue", "stringValue"):
                        del attr[field]
                with self.subTest(flag=flag, shape=shape):
                    with patch("bazel_patterns.query_lines", return_value=[json.dumps(exact)]):
                        self.check([*BASE_RULES, flat_line], entries, errors=(f"{native}: native refill budget requires",))

    def test_native_refill_cannot_hide_an_inner_test_it_holds(self):
        borrowed = "//packages/envoy/scripts:e2e_refill_binaries"
        inner = rule(borrowed, size="small", timeout="eternal", tags=("manual", "ci-inner"))
        approved = native_refill_rule()
        entries = row() + row(SHORT, deadline=30)
        with patch("bazel_patterns.query_lines", return_value=[approved]):
            self.check([*BASE_RULES, inner], entries, errors=(f"{borrowed}: unlisted test budget",))
            self.check([*BASE_RULES, approved, inner], entries, errors=(f"{borrowed}: unlisted test budget",))

    def test_native_refill_rejects_a_foreign_flattened_record(self):
        record = json.loads(native_refill_rule())
        other = "//pkg:other"
        record["rule"]["name"] = other
        flattened = RuleGraph([json.dumps(record)]).rules[other]
        with patch("bazel_patterns.query_lines", return_value=[native_refill_rule()]):
            self.assertFalse(size_ratchet.native_refill_literals_match(flattened))

    def test_native_refill_requires_typed_literal_environment_in_both_queries(self):
        native = "//packages/envoy/scripts:e2e_refill_native"
        entries = row() + row(SHORT, deadline=30)
        baseline = native_refill_rule()
        attrs = json.loads(baseline)["rule"]["attribute"]
        env, inherit = attrs[-2:]
        wrong_runfile = {"key": "REFILL_LEGACY_NATS_RUNFILE", "value": "$(rlocationpath //tools:other_nats)"}
        extra_hook = {"key": "BASH_ENV", "value": "test-bootstrap.sh"}
        conditional = {
            "name": "env", "type": "SELECTOR_LIST",
            "selectorList": {"type": "STRING_DICT", "elements": [{"entries": [
                {"label": "//tools:arm", "stringDictValue": env["stringDictValue"]},
                {"label": "//conditions:default", "stringDictValue": []},
            ]}]},
        }

        def with_environment(*environment):
            record = json.loads(baseline)
            record["rule"]["attribute"] = [*attrs[:-2], *environment]
            return json.dumps(record)

        duplicate_env = with_environment(env | {"stringDictValue": [wrong_runfile]}, env, inherit)
        duplicate_inherit = with_environment(env, inherit | {"stringListValue": ["BASH_ENV"]}, inherit)

        with patch("bazel_patterns.query_lines", return_value=[baseline]):
            self.check([*BASE_RULES, baseline], entries)
        for name, flattened, exact in (
            ("wrong runfile", with_environment(env | {"stringDictValue": [wrong_runfile]}, inherit), None),
            ("extra hook", with_environment(env | {"stringDictValue": [*env["stringDictValue"], extra_hook]}, inherit), None),
            ("inherited hook", with_environment(env, inherit | {"stringListValue": ["BASH_ENV"]}), None),
            ("flattened selector agrees", baseline, with_environment(conditional, inherit)),
            ("query disagreement", with_environment(env | {"stringDictValue": [wrong_runfile]}, inherit), baseline),
            ("missing inherited list", with_environment(env), None),
            ("wrong type", with_environment(env, inherit | {"type": "LABEL_LIST"}), None),
            ("malformed dictionary", with_environment(env | {"stringDictValue": {"key": "value"}}, inherit), None),
            ("duplicate env attribute", with_environment(conditional, env, inherit), None),
            ("duplicate dictionary key", with_environment(env | {"stringDictValue": env["stringDictValue"] * 2}, inherit), None),
            ("duplicate literal env in flattened query", duplicate_env, baseline),
            ("duplicate literal env in exact query", baseline, duplicate_env),
            ("duplicate literal env_inherit in flattened query", duplicate_inherit, baseline),
            ("duplicate literal env_inherit in exact query", baseline, duplicate_inherit),
        ):
            with self.subTest(name=name), patch("bazel_patterns.query_lines", return_value=[exact or flattened]):
                self.check([*BASE_RULES, flattened], entries, errors=(f"{native}: native refill budget requires",))

    def test_a_part_keeps_its_budget_when_the_suite_of_its_parts_comes_or_goes(self):
        self.addCleanup(self.base_list.write_text, self.base_list.read_text())
        names = [f"{LABEL}_shard_{number}" for number in (1, 2)]
        held, second = suite(LABEL, names), rule(names[1], size="small")
        small = [rule(names[0], size="small"), second]
        listed, raised = ([rule(names[0], deadline=seconds), second] for seconds in (180, 181))
        for head, base, label, old in (([], [held], names[0], LABEL), ([held], [], LABEL, names[0])):
            with self.subTest(label=label):
                self.base_list.write_text("")
                self.check([*head, *listed], base=[*base, *small],
                           errors=(f"{label}: unlisted test budget (medium, moderate, 180)",))
                self.base_list.write_text(row(old))
                self.check([*head, *listed], row(label, moved_from=old), base=[*base, *listed])
                self.check([*head, *raised], row(label, deadline=181, moved_from=old), base=[*base, *listed],
                           errors=(f"{label}: deadline rose from 180 to 181",))

    def test_the_first_part_takes_the_row_of_the_suite_of_its_parts(self):
        names = [f"{LABEL}_shard_{number}" for number in range(1, 5)]
        other = rule("//pkg:other_test", size="small")
        rest = [*(rule(name, size="small") for name in names[1:3]), other]
        first = rule(names[0], deadline=180)
        plain = [rule(deadline=180), *rest]
        whole = [suite(LABEL, names[:3]), first, *rest]
        for base in (plain, whole):
            with self.subTest(base=base[0]):
                self.assertEqual([], self.check(whole, row(), base=base).warnings)
                self.check([whole[0], rule(names[0], deadline=181), *rest], row(deadline=181), base=base,
                           errors=(f"{LABEL}: deadline rose from 180 to 181",))
                self.check(whole, row() + row(names[0]), base=base,
                           errors=(f"{names[0]}: the exception of a split test's first part has the label {LABEL}",))
        with self.subTest("the first part takes its name back"):
            self.check(plain, row(), base=whole)
            self.check([rule(deadline=181), *rest], row(deadline=181), base=whole,
                       errors=(f"{LABEL}: deadline rose from 180 to 181",))
        unlisted = f"{names[0]}: unlisted test budget (medium, moderate, 180)"
        for name, head, bases in (
            ("a part left out of the suite", [suite(LABEL, names[:2]), first, *rest], (plain, whole)),
            ("another test in the suite", [suite(LABEL, [*names[:3], "//pkg:other_test"]), first, *rest], (plain, whole)),
            ("a tag that takes parts out of the suite", [suite(LABEL, names[:3], ["slow"]), first, *rest], (plain, whole)),
            ("a part that the base does not have", [suite(LABEL, names), first, *rest, rule(names[3], size="small")], (plain,)),
            ("the last part gone", [suite(LABEL, names[:2]), first, rest[0], other], (plain,)),
            ("a test that was never split", whole, ([plain[0], other],)),
            ("a gap in the numbers", [suite(LABEL, [names[0], names[2]]), first, *rest[1:]], ([plain[0], *rest[1:]],)),
            ("a suite of one part", [suite(LABEL, names[:1]), first, other], ([other],)),
        ):
            for base in bases:
                with self.subTest(name=name, base=base[0]):
                    self.check(head, row(), base=base, errors=(unlisted,))

    def test_the_check_of_the_cases_finds_the_suites_with_the_change_base(self):
        names = [f"{LABEL}_shard_{number}" for number in (1, 2)]
        second = rule(names[1], size="small")
        head = RuleGraph([suite(LABEL, names), rule(names[0], deadline=180), second])
        self.head_list.write_text(row())
        for name, base, wanted in (
            ("the first part gave its name", [rule(deadline=180), second], {LABEL: set(names)}),
            ("a test that was never split", [rule(deadline=180)], {}),
        ):
            with self.subTest(name=name), contextlib.redirect_stdout(io.StringIO()):
                self.base_graph.return_value = RuleGraph(base)
                check_cases = Mock()
                size_ratchet.check(head, self.work, check_cases=check_cases)
                graph, earlier = check_cases.call_args.args[0], check_cases.call_args.kwargs.get("earlier")
                self.assertEqual(wanted, split_suites(graph, earlier))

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
            summary=f"each test's budget with the rule graph at {BASE}",
        )
        self.check(
            inherited,
            rows,
            base=[rule("//pkg:baseline", size="small")],
            errors=(
                "exception disagrees with target",
                f"{MOVED}: unlisted test budget (medium, moderate, -)",
                f"{SHORT}: stale exception",
                f"{SHARDED}: unlisted shard_count 2",
                f"{LABEL}: the change base has no runnable {LABEL} whose budget this exception keeps",
            ),
        )

    def test_an_inherited_finding_fails_nothing_and_is_listed_for_a_warning(self):
        base = [rule(deadline=180), rule(MOVED)]
        unlisted = f"{MOVED}: unlisted test budget (medium, moderate, -)"
        warnings = self.check(base, row(), base=base).warnings
        self.assertEqual(len(warnings), 1, warnings)
        self.assertIn(f"the change base has this already: {unlisted}", warnings[0])
        changed = self.check(
            [*base, rule("//pkg:new_test")],
            row(),
            base=base,
            errors=("//pkg:new_test: unlisted test budget (medium, moderate, -)",),
        )
        self.assertEqual(changed.warnings, warnings)

    def test_a_change_still_fails_where_it_is_worse_than_its_base(self):
        base = [
            rule(deadline=120),
            rule(MOVED),
            rule(SHORT, size="small", deadline=30),
            rule(SHARDED, size="small", shards=2),
            rule("//pkg:baseline", size="small"),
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
                "unlisted deadline finding introduced on an existing test",
                head("//pkg:baseline", rule("//pkg:baseline", size="small", deadline=61)),
                rows,
                ("//pkg:baseline: unlisted test budget (small, short, 61)",),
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
        self.base_graph.side_effect = ValueError(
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

    def test_saved_base_graph_sets_the_budget_limit_without_a_query(self):
        base_rules = self.work / "captured-base.jsonl"
        base_rules.write_text("\n".join((rule(deadline=120), BASE_RULES[1])) + "\n")
        with patch(
            "bazel_patterns.query_lines", side_effect=AssertionError("unexpected Bazel query")
        ):
            self.check(
                (rule(deadline=180),),
                row(),
                errors=(f"{LABEL}: deadline rose from 120 to 180",),
                base_rules=base_rules,
            )
        self.base_graph.assert_not_called()

    def test_unusable_saved_base_graph_is_unknown_without_fallback(self):
        for case, content in (
            ("missing", None),
            ("malformed-json", BASE_RULES[0] + "\n{\n"),
            ("missing-rule", '{"type":"RULE"}\n'),
            ("non-object", "null\n"),
            ("no-tests", '{"type":"RULE","rule":{"name":"//pkg:lib","ruleClass":"sh_library"}}\n'),
        ):
            with (
                self.subTest(case=case),
                patch("bazel_patterns.query_lines", side_effect=AssertionError("unexpected Bazel query")),
            ):
                base_rules = self.work / f"{case}-base.jsonl"
                if content is not None:
                    base_rules.write_text(content)
                self.check(
                    (rule(size="small"),),
                    errors=(f"comparison UNKNOWN: {base_rules}:",),
                    base_rules=base_rules,
                )
                self.base_graph.assert_not_called()

    def test_saved_base_graph_requires_a_declared_change_base(self):
        os.environ.pop("LEGION_BASE_SHA")
        base_rules = self.work / "undeclared-base.jsonl"
        base_rules.write_text(BASE_RULES[0] + "\n")
        self.check(
            (rule(size="small"),),
            errors=("comparison UNKNOWN: a saved base rule graph requires LEGION_BASE_SHA",),
            base_rules=base_rules,
        )
        self.base_graph.assert_not_called()

    def test_listed_shard_reduction_still_requires_removing_a_stale_row(self):
        base = [rule(SHORT, size="small", deadline=30, shards=2)]
        rows = row(SHORT, size="small", timeout="short", deadline=30)
        self.addCleanup(self.base_list.write_text, self.base_list.read_text())
        self.base_list.write_text(rows)
        self.check(base, rows, base=base)
        head = [rule(SHORT, size="small", deadline=30)]
        self.check(head, rows, base=base, errors=(f"{SHORT}: stale exception",))
        self.check(head, base=base)

    def test_workflow_pin_is_judged_with_the_retired_script_present(self):
        leg = Path(".github/scripts/ci-leg.sh")
        leg.parent.mkdir(exist_ok=True)
        leg.write_text("bazel test --test_timeout=$not_a_pin //pkg:all\n")
        self.addCleanup(leg.unlink)
        for pin, errors in (
            ("60,300,1200,4200", ("--test_timeout=1200 exceeds the base's long timeout (900 s)",)),
            (WORKFLOW_PIN, ()),
            ("60,300,899,4200", ()),
            ("61", ("--test_timeout=61 exceeds the base's short timeout (60 s)",)),
        ):
            with self.subTest(pin=pin):
                WORKFLOW.write_text(workflow(pin))
                self.check([rule(deadline=180)], row(), errors=errors)

    def test_the_base_workflow_pin_ratchets_further_than_its_rc(self):
        (self.base_files / WORKFLOW).write_text(workflow("60,300,600,4200"))
        for pin, errors in (
            ("60,300,900,4200", ("--test_timeout=900 exceeds the base's long timeout (600 s)",)),
            ("60,300,600,4200", ()),
            ("60,300,599,4200", ()),
        ):
            with self.subTest(pin=pin):
                WORKFLOW.write_text(workflow(pin))
                self.check([rule(deadline=180)], row(), errors=errors)

        WORKFLOW.write_text(workflow("60,300,600,4200"))
        size_ratchet.RC.write_text(RC.replace(",900,", ",901,"))
        self.check([rule(deadline=180)], row(), errors=("CI long timeout rose from 900 to 901",))

    def test_removing_a_workflow_pin_compares_the_commands_effective_rc_fallback(self):
        canary = "  main-cache:\n    steps:\n      - run: bazel test --config=ci //pkg:canary\n"
        WORKFLOW.write_text(workflow(None) + canary)
        for old_pin, errors in (
            ("60,300,600,4200", ("effective CI long timeout rose from 600 to 900",)),
            (WORKFLOW_PIN, ()),
        ):
            with self.subTest(old_pin=old_pin):
                (self.base_files / WORKFLOW).write_text(workflow(old_pin) + canary)
                self.check([rule(deadline=180)], row(), errors=errors)

    def test_a_lower_workflow_pin_is_compared_with_the_base_command_line_not_its_rc(self):
        (self.base_files / WORKFLOW).write_text(workflow("60,300,1200,4200"))
        WORKFLOW.write_text(workflow("60,300,1100,4200"))
        self.check([rule(deadline=180)], row())

    def test_raising_rc_cap_fails_with_an_unchanged_workflow_pin(self):
        size_ratchet.RC.write_text(RC.replace("=60,", "=120,"))
        self.check([rule(deadline=180)], row(), errors=("CI short timeout rose from 60 to 120",))

    def test_dropping_config_and_pin_cannot_use_the_ci_rc(self):
        rc = RC.replace("=60,", "=45,")
        size_ratchet.RC.write_text(rc)
        (self.base_files / size_ratchet.RC).write_text(rc)
        (self.base_files / WORKFLOW).write_text(workflow("45,300,900,4200"))
        WORKFLOW.write_text(workflow(None).replace(" --config=ci", ""))
        self.check([rule(deadline=180)], row(), errors=("effective CI short timeout rose from 45 to 60",))

    def test_reads_shell_words_in_real_workflow_commands_not_fixtures(self):
        text = workflow().replace(
            "            --test_timeout=60,300,900,4200\n",
            "            --test_time\"out\" '60,300,900,4200' # --test_timeout=1200\n"
            "          printf '%s\\n' ';' 'bazel test --test_timeout=1200 //pkg:all'\n"
            "          cat >example.sh <<'FIXTURE'\n"
            "          bazel test --test_timeout=1200 //pkg:all\n"
            "          FIXTURE\n",
        )
        WORKFLOW.write_text(text)
        self.check([rule(deadline=180)], row())
        WORKFLOW.write_text(text + "          true && bazel test --test_timeout=60,300,1200,4200 //pkg:all\n")
        self.check(
            [rule(deadline=180)], row(),
            errors=("--test_timeout=1200 exceeds the base's long timeout (900 s)",),
        )

    def test_refuses_missing_ambiguous_or_unreadable_workflow_pins(self):
        for command in (
            "echo 'bazel test --test_timeout=60,300,900,4200 //pkg:all'",
            "bazel test --test_timeout= //pkg:all",
            "bazel test --test_timeout=60,300,900 //pkg:all",
            "bazel test --test_timeout=60,300,0,4200 //pkg:all",
            'bazel test --test_timeout="$TIMEOUTS" //pkg:all',
            'bazel test --test_timeout="60,300,900,4200 //pkg:all',
            "bazel test --test_timeout=60,300,900,4200 --test_timeout=1200 //pkg:all",
            'bash -c "bazel test --test_timeout=1200 //pkg:all"',
            'bazel test -- --test_timeout=60,300,900,4200',
        ):
            with self.subTest(command=command):
                WORKFLOW.write_text(f"jobs:\n  ci:\n    steps:\n      - run: {command}\n")
                self.check(
                    [rule(deadline=180)], row(),
                    errors=(".github/workflows/ci.yaml:",),
                )

    def test_refuses_an_executable_here_document_even_with_a_valid_pin_elsewhere(self):
        WORKFLOW.write_text(
            workflow()
            + "          cat <<'SCRIPT' | bash\n"
            + "          bazel test --test_timeout=1200 //pkg:all\n"
            + "          SCRIPT\n"
        )
        self.check(
            [rule(deadline=180)], row(),
            errors=("cannot read a --test_timeout inside an executable here-document",),
        )

    def test_an_unreadable_base_workflow_pin_does_not_fall_back_to_rc(self):
        (self.base_files / WORKFLOW).write_text(workflow("$TIMEOUTS"))
        self.check(
            [rule(deadline=180)], row(),
            errors=("comparison UNKNOWN:",),
        )

    def test_timeout_inputs_come_from_the_staged_base_not_the_worktree(self):
        stage = Path(__file__).with_name("change-base.sh").read_bytes()
        with tempfile.TemporaryDirectory(dir=self.work) as directory, contextlib.chdir(directory):
            WORKFLOW.parent.mkdir(parents=True)
            WORKFLOW.write_text(workflow("60,300,700,4200"))
            size_ratchet.RC.write_text(RC)
            git("init", "-q")
            git("add", "-A")
            git("commit", "-qm", "base pins")
            base = git("rev-parse", "HEAD")
            WORKFLOW.write_text(workflow("60,300,800,4200"))
            Path("bazel").mkdir()
            Path("bazel/change-base.sh").write_bytes(stage)
            files = self.read_base_files(base, Path(directory) / "stage")
            self.assertEqual((files / WORKFLOW).read_text(), workflow("60,300,700,4200"))
            self.assertEqual((files / size_ratchet.RC).read_text(), RC)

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

    def test_ci_rc_pins_are_optional_but_may_not_increase(self):
        (self.base_files / WORKFLOW).write_text(workflow(None))
        for text, errors in (
            ("", ()),
            (RC + RC, ("expected at most one test:ci --test_timeout= line",)),
            (RC.replace("=60,", "=61,"), ("CI short timeout rose from 60 to 61",)),
            (RC.replace(",300,", ",301,"), ("CI moderate timeout rose from 300 to 301",)),
            (RC.replace(",900,", ",901,"), ("CI long timeout rose from 900 to 901",)),
            (RC.replace(",4200", ",4201"), ("CI eternal timeout rose from 4200 to 4201",)),
            (
                RC + "test:ci --config=ratchet_probe\n"
                "test:ratchet_probe --test_timeout=600,600,900,4200\n",
                ("expected at most one test:ci --test_timeout= line",),
            ),
        ):
            with self.subTest(text=text):
                WORKFLOW.write_text(workflow(None if text else WORKFLOW_PIN))
                size_ratchet.RC.write_text(text)
                self.check([rule(deadline=180)], row(), errors=errors)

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

    def test_repository_rule_inputs_cannot_inherit_new_head_budget(self):
        self.base_graph.side_effect = self.read_base_graph
        with (
            tempfile.TemporaryDirectory(dir=self.work) as directory,
            contextlib.chdir(directory),
        ):
            size_ratchet.EXCEPTIONS.parent.mkdir()
            files = {
                "go.mod": "module example.invalid/fixture\n",
                "BUILD.bazel": 'sh_test(name = "budget_test", srcs = ["t.sh"])\n',
                "t.sh": "",
                str(size_ratchet.RC): RC,
                str(size_ratchet.EXCEPTIONS): "",
                str(WORKFLOW): workflow(),
            }
            WORKFLOW.parent.mkdir(parents=True)
            for path, content in files.items():
                Path(path).write_text(content)
            git("init", "-q")
            git("add", "-A")
            git("commit", "-q", "-m", "base")
            os.environ["LEGION_BASE_SHA"] = git("rev-parse", "HEAD")
            head = RuleGraph([rule(size="medium", deadline=180)])
            base = RuleGraph([rule(size="small", deadline=30)])
            Path("go.mod").write_text(files["go.mod"] + "\ngo 1.27\n")

            def load_base(*args, **kwargs):
                self.assertEqual(Path("go.mod").read_text(), files["go.mod"])
                return base

            with (
                patch.object(RuleGraph, "load", side_effect=load_base) as query,
                patch.object(
                    size_ratchet, "base_exceptions", return_value=({}, "fixture")
                ),
            ):
                result = size_ratchet.check(head, self.work)
            finding = f"{LABEL}: unlisted test budget (medium, moderate, 180)"
            self.assertTrue(any(finding in problem for problem in result.errors), result.errors)
            self.assertEqual(result.warnings, [])
            self.assertEqual(result.base, os.environ["LEGION_BASE_SHA"])
            self.assertIs(result.base_graph, base)
            query.assert_called_once()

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
                caps = size_ratchet.limits(empty / size_ratchet.RC)
                size_ratchet.compare(
                    raised,
                    {LABEL: raised[LABEL].budget},
                    {LABEL: 0},
                    before,
                    caps,
                    problems,
                    size_ratchet.Earlier(before, {LABEL: before[LABEL].budget}, {LABEL: 0}, caps),
                )
                self.assertEqual(problems, [f"{LABEL}: deadline rose from 180 to 181"])
