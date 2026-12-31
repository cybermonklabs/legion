"""Exercise the test budget check without starting Bazel."""

import contextlib
import io
import json
import os
import re
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import ratchet_moves
import size_ratchet
from bazel_patterns import RuleGraph

RC = "test:ci --test_timeout=60,300,900,4200\n"
WORKFLOW = Path(".github/workflows/ci.yaml")
WORKFLOW_PIN = "60,300,900,4200"
LABEL = "//pkg:budget_test"
MOVED = "//pkg:moved_test"
SHORT = "//pkg:short_deadline"
SHARDED = "//pkg:sharded_test"
FAMILY = "//pkg:family_test"
FAMILY_PARTS = (FAMILY, FAMILY + "_shard_2", FAMILY + "_shard_3")
READS = "//reads:reads_test"
WRITES = "//writes:writes_test"
DEFAULT_BUDGET = "//small:small_test"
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
BASE_CASES = {
    FAMILY: ["TestA", "TestB"],
    FAMILY_PARTS[1]: ["TestC", "TestD"],
    FAMILY_PARTS[2]: ["TestE", "TestF", "TestG"],
}
SPLIT_CASES = {
    FAMILY: ["TestA", "TestB"],
    FAMILY_PARTS[1]: ["TestC", "TestD"],
    READS: ["TestE"],
    WRITES: ["TestF"],
    DEFAULT_BUDGET: ["TestG"],
}


class Cases:
    """check_splits' reader in a fixture. base and head give the cases each target runs at the change base and at
    the head: one list for every mode, a list for each architecture, or the reason the census cannot list it; a
    target that they do not hold runs no Go test binary. groups names the family of the Go test binary that a target
    runs, by label or by (side, label), or an error to raise; by default a target's family is its label without
    _shard_<n>. packages names a target's Go package the same way; by default it is its Bazel package. configured
    holds the targets that the tags of each configuration build, by label or by (side, label). edited holds the
    tests whose Go sources or requests the change edits. sides records each listing."""

    def __init__(self, base, head, *, groups=None, edited=(), packages=None, configured=()):
        self.found, self.groups, self.edited, self.sides = {"base": base, "head": head}, groups or {}, edited, []
        self.packages, self.built = packages or {}, set(configured)

    def family(self, side, label):
        group = self.groups.get((side, label), self.groups.get(label))
        if isinstance(group, Exception):
            raise group
        if group is not None:
            return group
        return ratchet_moves.family(label) if self.found[side].get(label) is not None else None

    def package(self, side, label):
        return self.packages.get((side, label), self.packages.get(label, ratchet_moves.package(label)))

    def configured(self, side, label):
        return label in self.built or (side, label) in self.built

    def touched(self, labels):
        if isinstance(self.edited, Exception):
            raise self.edited
        return set(self.edited) & set(labels)

    def lists(self, side, labels):
        self.sides.append(side)
        lists = {}
        for label in labels:
            cases = self.found[side].get(label)
            if isinstance(cases, list):
                cases = dict.fromkeys(ratchet_moves.MODES, cases)
            if isinstance(cases, dict):
                cases = {mode if isinstance(mode, tuple) else (mode, ""): list(names) for mode, names in cases.items()}
            lists[label] = cases
        return lists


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
        self, rules, rows="", *, errors=(), summary=None, base=BASE_RULES, base_rules=None, cases=None
    ):
        self.head_list.write_text(rows)
        self.base_graph.return_value = RuleGraph(base)
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            result = size_ratchet.check(
                RuleGraph(rules), self.work, base_rules=base_rules, case_reader=cases
            )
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
                f"the split of {LABEL} is UNKNOWN, so it is refused: {LABEL} at the change base runs no Go test "
                "binary whose cases the census reads",
            ),
        )

    def test_a_proven_split_keeps_the_sources_shards_for_one_target_alone_in_any_order(self):
        cases = Cases({LABEL: ["TestA", "TestB"]}, {MOVED: ["TestA"], SHARDED: ["TestB"]})
        both = tuple(
            f"{label}: shard_count rose from 1 to 4; one target moved from {LABEL} may keep its shard_count 4, and "
            f"{MOVED} and {SHARDED} each set one above 1"
            for label in (MOVED, SHARDED)
        )
        for name, counts, errors in (
            ("the target that sorts second keeps them", (1, 4), ()),
            ("the target that sorts first keeps them", (4, 1), ()),
            ("both keep them", (4, 4), both),
            ("more than the source had", (1, 5), (f"{SHARDED}: shard_count rose from 4 to 5",)),
        ):
            with self.subTest(name=name):
                self.check(
                    [rule(MOVED, deadline=180, shards=counts[0]), rule(SHARDED, deadline=180, shards=counts[1])],
                    row(MOVED, moved_from=LABEL) + row(SHARDED, moved_from=LABEL),
                    base=[rule(deadline=180, shards=4)],
                    cases=cases,
                    errors=errors,
                )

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
            errors=(
                *(
                    f"{part}: from {source}: source already moved to {parts[0][0]}"
                    for part, _ in parts[1:]
                ),
                f"the split of {source} is UNKNOWN, so it is refused: {source} at the change base runs no Go "
                "test binary whose cases the census reads",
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
            errors=(
                f"{unrelated}: from {LABEL}: source already moved to {MOVED}",
                f"the split of {LABEL} is UNKNOWN, so it is refused: {LABEL} at the change base runs no Go test "
                f"binary whose cases the census reads; {MOVED} at the head runs no Go test binary whose cases the "
                f"census reads; {unrelated} at the head runs no Go test binary whose cases the census reads",
            ),
        )

    def split(
        self, *, rules=(), rows="", head_cases=None, base_cases=None, errors=(), base=(), base_rows="", cases=None,
        **reader,
    ):
        """One family of three targets, two kept and the third split between two new rows and a new target on
        the default budget, unless the case changes it. base and base_rows add tests and rows to the change base;
        reader goes to the fixture's Cases."""
        self.addCleanup(self.base_list.write_text, self.base_list.read_text())
        self.base_list.write_text("".join(row(label) for label in FAMILY_PARTS) + base_rows)
        head = [
            rule(FAMILY, deadline=180),
            rule(FAMILY_PARTS[1], deadline=180),
            rule(READS, deadline=180),
            rule(DEFAULT_BUDGET, size="small"),
            *(rules or (rule(WRITES, deadline=180),)),
        ]
        rows = (
            row(FAMILY) + row(FAMILY_PARTS[1]) + row(READS, moved_from=FAMILY_PARTS[2])
            + (rows or row(WRITES, moved_from=FAMILY_PARTS[2]))
        )
        return self.check(
            head,
            rows,
            base=[*(rule(label, deadline=180) for label in FAMILY_PARTS), *base],
            cases=cases or Cases(base_cases or BASE_CASES, head_cases or SPLIT_CASES, **reader),
            errors=errors,
        )

    def test_a_gone_target_may_move_to_several_rows_whose_cases_split_its_family(self):
        self.split()

    def test_two_splits_in_one_change_are_each_checked_from_one_listing_of_each_side(self):
        other_parts = ("//other:other_test", "//other:other_test_shard_2")
        moved_a, moved_b = "//a:a_test", "//b:b_test"
        self.addCleanup(self.base_list.write_text, self.base_list.read_text())
        self.base_list.write_text("".join(row(label) for label in (*FAMILY_PARTS, *other_parts)))
        head = [
            rule(FAMILY, deadline=180), rule(FAMILY_PARTS[1], deadline=180), rule(READS, deadline=180),
            rule(WRITES, deadline=180), rule(DEFAULT_BUDGET, size="small"), rule(other_parts[0], deadline=180),
            rule(moved_a, deadline=180), rule(moved_b, deadline=180),
        ]
        rows = (
            row(FAMILY) + row(FAMILY_PARTS[1]) + row(READS, moved_from=FAMILY_PARTS[2])
            + row(WRITES, moved_from=FAMILY_PARTS[2]) + row(other_parts[0])
            + row(moved_a, moved_from=other_parts[1]) + row(moved_b, moved_from=other_parts[1])
        )
        base = [rule(label, deadline=180) for label in (*FAMILY_PARTS, *other_parts)]
        base_cases = BASE_CASES | {other_parts[0]: ["TestP"], other_parts[1]: ["TestQ", "TestR"]}
        head_cases = SPLIT_CASES | {other_parts[0]: ["TestP"], moved_a: ["TestQ"], moved_b: ["TestR"]}
        cases = Cases(base_cases, head_cases)
        self.check(head, rows, base=base, cases=cases)
        self.assertEqual(cases.sides, ["base", "head"])
        self.check(
            head, rows, base=base, cases=Cases(base_cases, head_cases | {moved_b: ["TestQ"]}),
            errors=(
                f"the split of {other_parts[0]} loses 1 case in amd64 and arm64: TestR",
                f"the split of {other_parts[0]} runs 1 case more times than the members ran it at the change base "
                f"in amd64 and arm64: TestQ in {moved_a} and {moved_b}",
                f"{moved_b}: from {other_parts[1]}: source already moved to {moved_a}",
            ),
        )

    def test_a_split_that_loses_a_case_fails(self):
        already = f"{WRITES}: from {FAMILY_PARTS[2]}: source already moved to {READS}"
        for name, cases, errors in (
            ("in every mode", SPLIT_CASES | {DEFAULT_BUDGET: ["TestH"]}, (
                f"the split of {FAMILY} loses 1 case in amd64 and arm64: TestG; the head runs each fewer times "
                "than the members ran it at the change base",
            )),
            ("in one mode", SPLIT_CASES | {DEFAULT_BUDGET: {"amd64": ["TestG"], "arm64": ["TestH"]}}, (
                f"the split of {FAMILY} loses 1 case in arm64: TestG",
                f"the split of {FAMILY} adds 1 case in arm64 that no member ran at the change base: "
                f"TestH in {DEFAULT_BUDGET}",
            )),
        ):
            with self.subTest(name=name):
                self.split(head_cases=cases, errors=(*errors, already))

    def test_a_split_that_runs_a_case_twice_fails(self):
        already = f"{WRITES}: from {FAMILY_PARTS[2]}: source already moved to {READS}"
        for name, head_cases, twice in (
            ("in two targets", {WRITES: ["TestF", "TestG"]}, f"TestG in {DEFAULT_BUDGET} and {WRITES}"),
            ("in one list", {WRITES: ["TestF", "TestF"]}, f"TestF in {WRITES} and {WRITES}"),
        ):
            with self.subTest(name=name):
                self.split(
                    head_cases=SPLIT_CASES | head_cases,
                    errors=(
                        f"the split of {FAMILY} runs 1 case more times than the members ran it at the change base "
                        f"in amd64 and arm64: {twice}; a test of the same name in a target that the change adds or edits counts too",
                        already,
                    ),
                )

    def test_a_split_with_an_empty_or_unreadable_case_list_fails(self):
        already = f"{WRITES}: from {FAMILY_PARTS[2]}: source already moved to {READS}"
        smoke = {(arch, "smoke"): [] for arch in ratchet_moves.MODES}
        both_smoke = "amd64 under --config=smoke and arm64 under --config=smoke"
        for name, base_cases, head_cases, reason in (
            ("empty in both architectures of one configuration at the head", BASE_CASES,
             SPLIT_CASES | {WRITES: {**{(arch, ""): ["TestF"] for arch in ratchet_moves.MODES}, **smoke}},
             f"{WRITES} at the head lists no case in {both_smoke}"),
            ("empty in both architectures of one configuration at the base",
             BASE_CASES | {FAMILY_PARTS[2]: {**{(arch, ""): ["TestE", "TestF", "TestG"] for arch in ratchet_moves.MODES},
                                             **smoke}},
             SPLIT_CASES, f"{FAMILY_PARTS[2]} at the change base lists no case in {both_smoke}"),
            ("an added target that lists no case", BASE_CASES, SPLIT_CASES | {DEFAULT_BUDGET: []},
             f"{DEFAULT_BUDGET} at the head lists no case in amd64 and arm64, so the check cannot tell whether it runs "
             "a case of the family"),
            ("empty at the head", BASE_CASES, SPLIT_CASES | {READS: []},
             f"{READS} at the head lists no case in amd64 and arm64"),
            ("empty at the base", BASE_CASES | {FAMILY: []}, SPLIT_CASES,
             f"{FAMILY} at the change base lists no case in amd64 and arm64"),
            ("empty in one mode", BASE_CASES, SPLIT_CASES | {WRITES: {"amd64": ["TestF"], "arm64": []}},
             f"{WRITES} at the head lists no case in arm64"),
            ("unread", BASE_CASES, {key: value for key, value in SPLIT_CASES.items() if key != WRITES},
             f"{WRITES} at the head runs no Go test binary whose cases the census reads"),
            ("empty in one mode of an added target", BASE_CASES,
             SPLIT_CASES | {DEFAULT_BUDGET: {"amd64": ["TestG"], "arm64": []}},
             f"{DEFAULT_BUDGET} at the head lists no case in arm64"),
            ("an added target that the census cannot read", BASE_CASES,
             SPLIT_CASES | {DEFAULT_BUDGET: "the census cannot follow it"},
             f"{DEFAULT_BUDGET} at the head: the census cannot follow it, so the check cannot tell whether it runs a "
             "case of the family"),
        ):
            with self.subTest(name=name):
                self.split(
                    base_cases=base_cases, head_cases=head_cases,
                    errors=(f"the split of {FAMILY} is UNKNOWN, so it is refused: {reason}", already),
                )

    def test_a_split_whose_census_fails_is_unknown(self):
        def failing(side, labels):
            raise ValueError("the Go case census failed: no go")

        cases = Cases({}, {})
        cases.lists = failing

        self.addCleanup(self.base_list.write_text, self.base_list.read_text())
        self.base_list.write_text("".join(row(label) for label in FAMILY_PARTS[:2]))
        self.check(
            [rule(FAMILY, deadline=180), rule(READS, deadline=180), rule(WRITES, deadline=180)],
            row(FAMILY) + row(READS, moved_from=FAMILY_PARTS[1]) + row(WRITES, moved_from=FAMILY_PARTS[1]),
            base=[rule(label, deadline=180) for label in FAMILY_PARTS[:2]],
            cases=cases,
            errors=(
                f"the split of {FAMILY} is UNKNOWN, so it is refused: the Go case census failed: no go",
                f"{WRITES}: from {FAMILY_PARTS[1]}: source already moved to {READS}",
            ),
        )

    def test_a_split_from_a_target_that_still_runs_fails(self):
        self.split(
            rules=(rule(WRITES, deadline=180), rule(FAMILY_PARTS[2], size="small")),
            errors=(
                f"the split of {FAMILY}: {FAMILY_PARTS[2]}, the from of {READS} and {WRITES}, is still a rule at "
                "the head; each member that a split's rows name must be gone",
                f"{WRITES}: from {FAMILY_PARTS[2]}: source already moved to {READS}",
            ),
        )

    def test_a_split_row_above_its_sources_budget_fails(self):
        self.split(
            rules=(rule(WRITES, deadline=200),),
            rows=row(WRITES, deadline=200, moved_from=FAMILY_PARTS[2]),
            errors=(f"{WRITES}: deadline rose from 180 to 200",),
        )

    def test_a_split_whose_edited_go_sources_cannot_be_read_is_unknown(self):
        self.split(
            edited=ValueError("git diff failed: no repository"),
            errors=(
                f"the split of {FAMILY} is UNKNOWN, so it is refused: the Go sources that the change edits cannot be "
                "read: git diff failed: no repository",
                f"{WRITES}: from {FAMILY_PARTS[2]}: source already moved to {READS}",
            ),
        )

    def test_rows_that_name_two_members_once_each_are_a_split_whose_cases_are_checked(self):
        self.addCleanup(self.base_list.write_text, self.base_list.read_text())
        self.base_list.write_text("".join(row(label) for label in FAMILY_PARTS))
        head = [rule(FAMILY, deadline=180), rule(READS, deadline=180), rule(WRITES, deadline=180)]
        rows = row(FAMILY) + row(READS, moved_from=FAMILY_PARTS[1]) + row(WRITES, moved_from=FAMILY_PARTS[2])
        for name, writes, errors in (
            ("each case kept", ["TestE", "TestF", "TestG"], ()),
            ("a case lost", ["TestE", "TestF"], (f"the split of {FAMILY} loses 1 case in amd64 and arm64: TestG",)),
        ):
            with self.subTest(name=name):
                self.check(
                    head,
                    rows,
                    base=[rule(label, deadline=180) for label in FAMILY_PARTS],
                    cases=Cases(BASE_CASES, {FAMILY: ["TestA", "TestB"], READS: ["TestC", "TestD"], WRITES: writes}),
                    errors=errors,
                )

    def test_a_split_from_a_member_that_stays_as_another_rule_fails(self):
        self.split(
            rules=(rule(WRITES, deadline=180), rule(FAMILY_PARTS[2], kind="alias")),
            errors=(
                f"the split of {FAMILY}: {FAMILY_PARTS[2]}, the from of {READS} and {WRITES}, is still a rule at "
                "the head; each member that a split's rows name must be gone",
                f"{WRITES}: from {FAMILY_PARTS[2]}: source already moved to {READS}",
            ),
        )

    def test_a_part_that_builds_the_familys_go_test_package_is_a_member(self):
        norace = "//pkg:family_norace_test"
        groups = {label: "pkg/family" for label in (*FAMILY_PARTS, norace)}
        already = f"{WRITES}: from {FAMILY_PARTS[2]}: source already moved to {READS}"
        for name, reads, unread, errors in (
            ("its cases moved", ["TestE", "TestN"], {}, ()),
            ("its cases lost", ["TestE"], {}, (f"the split of {FAMILY} loses 1 case in amd64 and arm64: TestN", already)),
            ("its Go test package unread", ["TestE", "TestN"], {norace: ValueError("the census cannot follow it")}, (
                f"the split of {FAMILY} is UNKNOWN, so it is refused: {norace} at the change base: the census cannot "
                "follow it; so the check cannot tell whether it is a member",
                already,
            )),
        ):
            with self.subTest(name=name):
                self.split(
                    base=[rule(norace, size="small")],
                    base_cases=BASE_CASES | {norace: ["TestN"]},
                    head_cases=SPLIT_CASES | {READS: reads},
                    groups=groups | unread,
                    errors=errors,
                )

    def test_a_target_whose_row_names_another_familys_member_counts_for_this_family_too(self):
        other, more = "//other:other_test", "//more:more_test"
        for name, writes, errors in (
            ("its own cases", ["TestO"], ()),
            ("a case of this family beside its own, which counts as added to this family", ["TestO", "TestG"], (
                f"the split of {FAMILY} runs 1 case more times than the members ran it at the change base in amd64 "
                f"and arm64: TestG in {DEFAULT_BUDGET} and {WRITES}",
                f"the split of {FAMILY} adds 1 case in amd64 and arm64 that no member ran at the change base: TestO "
                f"in {WRITES}; a new case goes in a change of its own",
                f"{READS}: from {FAMILY_PARTS[2]}: source already moved to {more}",
            )),
        ):
            with self.subTest(name=name):
                self.split(
                    rules=(rule(WRITES, deadline=180), rule(more, deadline=180)),
                    rows=row(more, moved_from=FAMILY_PARTS[2]) + row(WRITES, moved_from=other),
                    base=[rule(other, deadline=180)],
                    base_rows=row(other),
                    base_cases=BASE_CASES | {other: ["TestO"]},
                    head_cases={**SPLIT_CASES, READS: ["TestE"], more: ["TestF"], WRITES: writes},
                    errors=errors,
                )

    def test_an_existing_target_whose_go_sources_change_counts_for_the_split(self):
        already = f"{WRITES}: from {FAMILY_PARTS[2]}: source already moved to {READS}"
        twice = (
            f"the split of {FAMILY} runs 1 case more times than the members ran it at the change base in amd64 and "
            f"arm64: TestG in {DEFAULT_BUDGET} and {WRITES}; a test of the same name in a target that the change adds "
            "or edits counts too"
        )
        for name, before, after, errors in (
            ("a case moved into it", ["TestS"], {DEFAULT_BUDGET: ["TestS", "TestG"]}, ()),
            ("a case that it runs twice", ["TestS"], {DEFAULT_BUDGET: ["TestS", "TestG"], WRITES: ["TestF", "TestG"]},
             (twice, already)),
            ("a case of its own with a member's name stays its own", ["TestG"],
             {DEFAULT_BUDGET: ["TestG"], WRITES: ["TestF", "TestG"]}, ()),
        ):
            with self.subTest(name=name):
                self.split(
                    base=[rule(DEFAULT_BUDGET, size="small")],
                    base_cases=BASE_CASES | {DEFAULT_BUDGET: before},
                    head_cases=SPLIT_CASES | after,
                    edited={DEFAULT_BUDGET},
                    errors=errors,
                )

    def test_a_case_that_a_target_of_both_commits_ran_as_its_own_stands_in_for_no_lost_case(self):
        lost = (
            f"the split of {FAMILY} loses 1 case in amd64 and arm64: TestG; the head runs each fewer times than the "
            "members ran it at the change base"
        )
        for name, packages, errors in (
            ("in the same Go package", {}, (lost, f"{WRITES}: from {FAMILY_PARTS[2]}: source already moved to {READS}")),
            ("in a Go package that the change moves it from", {("base", DEFAULT_BUDGET): "old/small"}, ()),
        ):
            with self.subTest(name=name):
                self.split(
                    base=[rule(DEFAULT_BUDGET, size="small")],
                    base_cases=BASE_CASES | {DEFAULT_BUDGET: ["TestG"]},
                    head_cases=SPLIT_CASES,
                    edited={DEFAULT_BUDGET},
                    packages=packages,
                    errors=errors,
                )

    def test_an_added_part_of_a_split_target_that_runs_only_new_cases_fails(self):
        long = "//writes:writes_long_test"
        for name, part, groups in (
            ("a _shard_<n> part", WRITES + "_shard_2", {}),
            ("a part that builds its Go test package", long, {("head", WRITES): "writes", ("head", long): "writes"}),
        ):
            with self.subTest(name=name):
                self.split(
                    rules=(rule(WRITES, deadline=180), rule(part, size="small")),
                    head_cases=SPLIT_CASES | {part: ["TestNew"]},
                    groups=groups,
                    errors=(
                        f"the split of {FAMILY} adds 1 case in amd64 and arm64 that no member ran at the change base: "
                        f"TestNew in {part}; a new case goes in a change of its own",
                        f"{WRITES}: from {FAMILY_PARTS[2]}: source already moved to {READS}",
                    ),
                )

    def test_a_family_that_lists_no_case_at_the_change_base_is_unknown(self):
        already = f"{WRITES}: from {FAMILY_PARTS[2]}: source already moved to {READS}"
        empty_head = {FAMILY: [], FAMILY_PARTS[1]: [], READS: [], WRITES: []}
        for name, base_cases, head_cases, reason in (
            ("every list empty", dict.fromkeys(FAMILY_PARTS, []), empty_head, "lists no case in amd64 and arm64"),
            ("no list read", dict.fromkeys(FAMILY_PARTS), SPLIT_CASES,
             "runs no Go test binary whose cases the census reads"),
            ("no mode read", dict.fromkeys(FAMILY_PARTS, {}), empty_head, "runs in neither amd64 nor arm64"),
        ):
            with self.subTest(name=name):
                self.split(
                    base_cases=base_cases,
                    head_cases=head_cases,
                    errors=(
                        f"the split of {FAMILY} is UNKNOWN, so it is refused: "
                        + "; ".join(f"{label} at the change base {reason}" for label in FAMILY_PARTS),
                        already,
                    ),
                )

    def test_a_case_that_two_members_ran_must_run_twice_at_the_head(self):
        alone = "//pkg:family_alone_test"
        groups = {label: "pkg/family" for label in (*FAMILY_PARTS, alone)}
        for name, rules, errors in (
            ("both runs kept", (rule(WRITES, deadline=180), rule(alone, size="small")), ()),
            ("one run dropped", (rule(WRITES, deadline=180),), (
                f"the split of {FAMILY} loses 1 case in amd64 and arm64: TestA (1 of 2 runs, in {FAMILY}); the head "
                "runs each fewer times than the members ran it at the change base",
                f"{WRITES}: from {FAMILY_PARTS[2]}: source already moved to {READS}",
            )),
        ):
            with self.subTest(name=name):
                self.split(
                    rules=rules,
                    base=[rule(alone, size="small")],
                    base_cases=BASE_CASES | {alone: ["TestA"]},
                    head_cases=SPLIT_CASES | {alone: ["TestA"]},
                    groups=groups,
                    errors=errors,
                )

    def test_a_case_missing_in_one_configuration_of_one_architecture_fails(self):
        modes = [(arch, config) for arch in ratchet_moves.MODES for config in ("", "smoke")]
        base = {mode: ["TestE", "TestF", "TestG", *(["TestS"] if mode[1] else [])] for mode in modes}
        for name, missing, configured, errors in (
            ("in every configuration", None, (), ()),
            ("missing in arm64 under smoke", ("arm64", "smoke"), (), (
                f"the split of {FAMILY} loses 1 case in arm64 under --config=smoke: TestS; the head runs each fewer "
                "times than the members ran it at the change base",
                f"{WRITES}: from {FAMILY_PARTS[2]}: source already moved to {READS}",
            )),
            ("a target that the tags of each configuration build", None, {READS}, (
                f"the split of {FAMILY} is UNKNOWN, so it is refused: {READS} at the head sets no build tags of its own, "
                "so --config=smoke builds it with that configuration's tags, which the census does not read",
                f"{WRITES}: from {FAMILY_PARTS[2]}: source already moved to {READS}",
            )),
        ):
            with self.subTest(name=name):
                head = {mode: ["TestG", *(["TestS"] if mode[1] and mode != missing else [])] for mode in modes}
                self.split(
                    base_cases=BASE_CASES | {FAMILY_PARTS[2]: base},
                    head_cases=SPLIT_CASES | {DEFAULT_BUDGET: head},
                    configured=configured,
                    errors=errors,
                )

    def test_a_new_target_that_holds_cases_of_two_families_fails(self):
        other_parts = ("//other:other_test", "//other:other_test_shard_2")
        moved_a, moved_b = "//a:a_test", "//b:b_test"
        self.addCleanup(self.base_list.write_text, self.base_list.read_text())
        self.base_list.write_text("".join(row(label) for label in (*FAMILY_PARTS, *other_parts)))
        head = [
            rule(FAMILY, deadline=180), rule(FAMILY_PARTS[1], deadline=180), rule(READS, deadline=180),
            rule(WRITES, deadline=180), rule(DEFAULT_BUDGET, size="small"), rule(other_parts[0], deadline=180),
            rule(moved_a, deadline=180), rule(moved_b, deadline=180),
        ]
        rows = (
            row(FAMILY) + row(FAMILY_PARTS[1]) + row(READS, moved_from=FAMILY_PARTS[2])
            + row(WRITES, moved_from=FAMILY_PARTS[2]) + row(other_parts[0])
            + row(moved_a, moved_from=other_parts[1]) + row(moved_b, moved_from=other_parts[1])
        )
        base_cases = BASE_CASES | {other_parts[0]: ["TestP"], other_parts[1]: ["TestQ", "TestR"]}
        head_cases = {
            FAMILY: ["TestA", "TestB"], FAMILY_PARTS[1]: ["TestC", "TestD"], READS: ["TestE"], WRITES: ["TestF"],
            other_parts[0]: ["TestP"], moved_a: ["TestQ"], moved_b: ["TestR", "TestG"],
        }
        self.check(
            head,
            rows,
            base=[rule(label, deadline=180) for label in (*FAMILY_PARTS, *other_parts)],
            cases=Cases(base_cases, head_cases),
            errors=(
                f"the split of {FAMILY}: {moved_b} runs cases of this family and of the split of {other_parts[0]}; a "
                "target runs the cases of one family alone",
                f"the split of {other_parts[0]}: {moved_b} runs cases of this family and of the split of {FAMILY}; a "
                "target runs the cases of one family alone",
                f"{WRITES}: from {FAMILY_PARTS[2]}: source already moved to {READS}",
                f"{moved_b}: from {other_parts[1]}: source already moved to {moved_a}",
            ),
        )

    def test_three_splits_in_one_change_each_count_their_own_targets(self):
        """The fixture's family; //other:other_test_shard_2, gone to two rows, one of its cases now in
        //other:other_test, which stays and which the change edits; and //third:third_test, gone to one row and a
        new test on the default budget, which makes it a split too."""
        other_parts, third = ("//other:other_test", "//other:other_test_shard_2"), "//third:third_test"
        moved_a, moved_b, moved_c, third_small = "//a:a_test", "//b:b_test", "//c:c_test", "//third:small_test"
        self.addCleanup(self.base_list.write_text, self.base_list.read_text())
        self.base_list.write_text("".join(row(label) for label in (*FAMILY_PARTS, *other_parts, third)))
        head = [
            rule(FAMILY, deadline=180), rule(FAMILY_PARTS[1], deadline=180), rule(READS, deadline=180),
            rule(WRITES, deadline=180), rule(DEFAULT_BUDGET, size="small"), rule(other_parts[0], deadline=180),
            rule(moved_a, deadline=180), rule(moved_b, deadline=180), rule(moved_c, deadline=180),
            rule(third_small, size="small"),
        ]
        rows = (
            row(FAMILY) + row(FAMILY_PARTS[1]) + row(READS, moved_from=FAMILY_PARTS[2])
            + row(WRITES, moved_from=FAMILY_PARTS[2]) + row(other_parts[0]) + row(moved_a, moved_from=other_parts[1])
            + row(moved_b, moved_from=other_parts[1]) + row(moved_c, moved_from=third)
        )
        base_cases = BASE_CASES | {
            other_parts[0]: ["TestP"], other_parts[1]: ["TestOtherMoved", "TestR", "TestS"], third: ["TestT", "TestU"],
        }
        head_cases = SPLIT_CASES | {
            other_parts[0]: ["TestP", "TestOtherMoved"], moved_a: ["TestR"], moved_b: ["TestS"], moved_c: ["TestT"],
            third_small: ["TestU"],
        }
        for name, changed, errors in (
            ("each proven", {}, ()),
            ("a case of the split of one row run twice", {third_small: ["TestU", "TestT"]}, (
                f"the split of {third} runs 1 case more times than the members ran it at the change base in amd64 and "
                f"arm64: TestT in {moved_c} and {third_small}",
            )),
        ):
            with self.subTest(name=name):
                self.check(
                    head, rows, base=[rule(label, deadline=180) for label in (*FAMILY_PARTS, *other_parts, third)],
                    cases=Cases(base_cases, head_cases | changed, edited={other_parts[0]}), errors=errors,
                )

    def test_a_member_that_one_row_names_and_whose_family_cannot_be_named_is_unknown(self):
        one, two, x, y = "//pkg:part_one_test", "//pkg:part_two_test", "//x:x_test", "//y:y_test"
        self.addCleanup(self.base_list.write_text, self.base_list.read_text())
        self.base_list.write_text(row(one) + row(two))
        unread = "the census cannot follow it"
        for name, group, errors in (
            ("both named", "pkg/parts", ()),
            ("one unnamed", ValueError(unread), (
                f"the family of {two}, the from of {y}, is UNKNOWN, so the move is refused: {two} at the change base: "
                f"{unread}",
                f"the split of {one} is UNKNOWN, so it is refused: {two} at the change base: {unread}; so the check "
                "cannot tell whether it is a member",
            )),
        ):
            with self.subTest(name=name):
                self.check(
                    [rule(x, deadline=180), rule(y, deadline=180)],
                    row(x, moved_from=one) + row(y, moved_from=two),
                    base=[rule(one, deadline=180), rule(two, deadline=180)],
                    cases=Cases({one: ["TestA"], two: ["TestB"]}, {x: ["TestA"], y: ["TestB"]},
                                groups={one: "pkg/parts", two: group}),
                    errors=errors,
                )
        with self.subTest(name="a move of no Go test beside a test whose family cannot be named"):
            self.base_list.write_text(row(one))
            self.check(
                [rule(x, deadline=180)],
                row(x, moved_from=one),
                base=[rule(one, deadline=180), rule(two)],
                cases=Cases({}, {}, groups={two: ValueError(unread)}),
                errors=(f"the split of {one} is UNKNOWN, so it is refused: {two} at the change base: {unread}; so the "
                        "check cannot tell whether it is a member",),
            )

    def test_a_new_test_of_new_cases_is_no_part_of_a_split(self):
        fresh = "//fresh:fresh_test"
        for name, cases, errors in (
            ("new cases alone", ["TestAdded"], ()),
            ("a case of the family beside them", ["TestAdded", "TestG"], (
                f"the split of {FAMILY} runs 1 case more times than the members ran it at the change base in amd64 and "
                f"arm64: TestG in {fresh} and {DEFAULT_BUDGET}",
                f"the split of {FAMILY} adds 1 case in amd64 and arm64 that no member ran at the change base: "
                f"TestAdded in {fresh}",
                f"{WRITES}: from {FAMILY_PARTS[2]}: source already moved to {READS}",
            )),
        ):
            with self.subTest(name=name):
                self.split(rules=(rule(WRITES, deadline=180), rule(fresh, size="small")),
                           head_cases=SPLIT_CASES | {fresh: cases}, errors=errors)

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
                size_ratchet.compare(
                    raised,
                    {LABEL: raised[LABEL].budget},
                    before,
                    size_ratchet.limits(empty / size_ratchet.RC),
                    problems,
                    {LABEL: before[LABEL].budget},
                )
                self.assertEqual(problems, [f"{LABEL}: deadline rose from 180 to 181"])


def wrapped_go_test(label, source, *, gotags=(), race=None, srcs=(), args=(), platforms=()):
    """The rules of label, a test that runs one Go test binary through //bazel/go:wrapper.sh, whose source is
    source in label's package: gotags, race and the other srcs go to that binary, args and platforms to label."""
    package, name = label.removeprefix("//").split(":")
    inner = f"//{package}:{name}_inner"
    sources = [f"//{package}:{source}", *srcs]
    attributes = [
        {"name": "srcs", "stringListValue": sources},
        {"name": "tags", "stringListValue": ["ci-inner", "manual"]},
        {"name": "gotags", "stringListValue": list(gotags)},
        {"name": "args", "stringListValue": []},
    ]
    if race is not None:
        attributes.append({"name": "race", "stringValue": race})
    return [
        json.dumps({"type": "RULE", "rule": {
            "name": inner, "ruleClass": "go_test", "ruleInput": sources, "attribute": attributes,
        }}),
        json.dumps({"type": "RULE", "rule": {
            "name": label, "ruleClass": "sh_test", "ruleInput": ["//bazel/go:wrapper.sh", inner], "attribute": [
                {"name": "srcs", "stringListValue": ["//bazel/go:wrapper.sh"]},
                {"name": "data", "stringListValue": [inner]},
                {"name": "tags", "stringListValue": []},
                {"name": "args", "stringListValue": [f"$(rootpath :{name}_inner)", *args]},
                {"name": "target_compatible_with", "stringListValue": list(platforms)},
            ],
        }}),
    ]


class GoCasesTest(unittest.TestCase):
    """ratchet_moves.Census and plan, with each `go run` of the census answered here."""

    GO, OTHER, SH = "//a:a_test", "//b:b_test", "//sh:sh_test"
    BOTH = {"amd64": ["TestA"], "arm64": ["TestA"]}

    def setUp(self):
        self.root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.enterContext(contextlib.chdir(self.root))
        for path in ("a/a_test.go", "b/b_test.go"):
            (self.root / path).parent.mkdir()
            (self.root / path).write_text("package a\n")
        self.calls = []

    def graph(self, *extra, **options):
        return RuleGraph([*wrapped_go_test(self.GO, "a_test.go", **options), rule(self.SH), *extra])

    def request(self, arch, config="", **fields):
        shown = f"{arch} under --config={config}" if config else arch
        return {"Label": f"{self.GO} {shown}", "Files": ["a/a_test.go"], "Tags": [], "Arch": arch, "Run": "",
                "Skip": "", "ExactTag": "", "Shard": 0, "Shards": 1, "Race": False, **fields}

    def answered(self, names, *, reply=None, code=0, fails=None):
        """Answer each `go run` of the census: names gives each request's cases by its Arch; reply turns the
        answers into the lines that the census prints, one JSON line each by default; a run whose requests
        include the label fails exits 1."""

        def run(argv, *, input=None, cwd=None, env=None, **_):
            requests = [json.loads(line) for line in input.splitlines()]
            self.calls.append((argv, cwd, env, requests))
            if code or (fails and any(request["Label"].startswith(f"{fails} ") for request in requests)):
                return subprocess.CompletedProcess(argv, code or 1, "", "no go")
            answers = [{"Label": request["Label"], "Names": names[request["Arch"]], "Absent": []}
                       for request in requests]
            lines = (reply or (lambda each: each))(answers)
            stdout = "".join(f"{line if isinstance(line, str) else json.dumps(line)}\n" for line in lines)
            return subprocess.CompletedProcess(argv, 0, stdout, "")

        return patch.object(ratchet_moves.subprocess, "run", run)

    def test_the_census_lists_each_mode_of_a_go_test_and_none_for_a_test_without_go(self):
        census = ratchet_moves.Census(self.graph(), None, BASE)
        with self.answered({"amd64": ["TestA", "TestB"], "arm64": ["TestA"]}):
            lists = census.lists("head", {self.GO, self.SH})
        self.assertEqual(
            lists, {self.GO: {("amd64", ""): ["TestA", "TestB"], ("arm64", ""): ["TestA"]}, self.SH: None}
        )
        [(argv, cwd, env, requests)] = self.calls
        self.assertEqual(argv, ["go", "run", str(Path("bazel/casecap/census/main.go").resolve())])
        self.assertEqual((cwd, env["GOWORK"], env["GO111MODULE"]), (Path("."), "off", "off"))
        self.assertEqual(requests, [self.request("amd64"), self.request("arm64")])

    def test_each_request_keeps_the_targets_platforms_tags_race_and_flags(self):
        smoke = ["smoke", "testhooks"]
        for name, options, requests, names in (
            ("arm64 only", {"platforms": ["@@platforms//cpu:aarch64", "@@platforms//os:linux"]},
             [self.request("arm64")], "TestA"),
            ("amd64 only", {"platforms": ["@platforms//cpu:x86_64"]}, [self.request("amd64")], "TestA"),
            ("the tags of each configuration", {"gotags": ["smoke", "testhooks", "testhooks"]}, [
                self.request("amd64", Tags=["testhooks"]), self.request("amd64", "smoke", Tags=smoke),
                self.request("arm64", Tags=["testhooks"]), self.request("arm64", "smoke", Tags=smoke),
            ], "TestA"),
            ("tags of every configuration", {"gotags": ["integration", "testhooks"]}, [
                self.request("amd64", Tags=["integration", "testhooks"]),
                self.request("arm64", Tags=["integration", "testhooks"]),
            ], "TestA"),
            ("race", {"race": "on"}, [self.request("amd64", Race=True), self.request("arm64", Race=True)],
             "TestA under -race"),
            ("race off", {"race": "off"}, [self.request("amd64"), self.request("arm64")], "TestA under race=off"),
            ("skip and run as given", {"args": ["--test.skip=TestA", "-test.run", "TestB|TestC", "-test.count=1"]}, [
                self.request("amd64", Run="TestB|TestC", Skip="TestA"),
                self.request("arm64", Run="TestB|TestC", Skip="TestA"),
            ], "TestA"),
        ):
            with self.subTest(name=name):
                self.calls = []
                with self.answered(self.BOTH):
                    lists = ratchet_moves.Census(self.graph(**options), None, BASE).lists("head", {self.GO})
                [(_, _, _, asked)] = self.calls
                self.assertEqual(asked, requests)
                modes = {(request["Arch"], request["Label"].partition("--config=")[2]) for request in requests}
                self.assertEqual(lists, {self.GO: {mode: [names] for mode in modes}})

    def test_a_family_is_the_test_whose_inner_a_target_runs_without_shard(self):
        def runs(label, *inners):
            return json.dumps({"type": "RULE", "rule": {
                "name": label, "ruleClass": "sh_test", "ruleInput": ["//bazel/go:wrapper.sh", *inners], "attribute": [
                    {"name": "srcs", "stringListValue": ["//bazel/go:wrapper.sh"]},
                    {"name": "data", "stringListValue": list(inners)},
                    {"name": "tags", "stringListValue": []},
                    {"name": "args", "stringListValue": [f"$(rootpath {inners[0]})"] if len(inners) == 1 else []},
                    {"name": "target_compatible_with", "stringListValue": []},
                ],
            }})

        inner = "//a:a_test_inner"
        census = ratchet_moves.Census(self.graph(
            runs("//a:a_test_shard_2", inner), runs("//a:a_part_test", inner),
            *wrapped_go_test("//a:a_plain_test", "a_test.go"), runs("//a:a_two_test", inner, "//a:a_plain_test_inner"),
        ), None, BASE)
        for label, expected in (
            (self.GO, self.GO), ("//a:a_test_shard_2", self.GO), ("//a:a_part_test", self.GO),
            ("//a:a_plain_test", "//a:a_plain_test"), (self.SH, None),
        ):
            with self.subTest(label=label):
                self.assertEqual(census.family("head", label), expected)
        self.assertEqual(census.package("head", "//a:a_part_test"), "a")
        with self.assertRaisesRegex(ValueError, "cannot identify the canonical test binary"):
            census.family("head", "//a:a_two_test")

    def test_a_target_whose_cases_the_census_cannot_read_gives_its_reason_and_asks_nothing(self):
        generated = json.dumps({"type": "RULE", "rule": {
            "name": "//a:generate", "ruleClass": "genrule", "ruleOutput": ["//a:generated_test.go"], "attribute": [],
        }})
        for name, graph, reason in (
            ("a count below 1", self.graph(args=["-test.count=0"]),
             "it passes -test.count 0; the census reads each case as run once, so the check refuses any other count"),
            ("a count above 1", self.graph(args=["-test.count", "2"]),
             "it passes -test.count 2; the census reads each case as run once, so the check refuses any other count"),
            ("a -test.run of two branches", self.graph(args=["-test.run", "^TestA$", "--test.run=^TestB$"]),
             "it passes -test.run twice, '^TestA$' and '^TestB$', as a select() prints both branches, so the census "
             "cannot tell which one it runs"),
            ("a test flag it does not read", self.graph(args=["-test.list=."]),
             "it passes -test.list=., a test flag whose effect on its cases the census does not read"),
            ("a race it does not read", self.graph(race="maybe"),
             "its race attribute reads ['maybe'], which the census cannot read"),
            ("a platform it does not read", self.graph(platforms=["@platforms//os:macos"]),
             "its target_compatible_with names @platforms//os:macos, which the census cannot read"),
            ("both CPUs", self.graph(platforms=["@platforms//cpu:x86_64", "@platforms//cpu:aarch64"]),
             "its target_compatible_with names more than one CPU (amd64 and arm64), as a select() prints them"),
            ("a rule of another kind among its sources", self.graph(rule("//a:gen", kind="genrule"), srcs=["//a:gen"]),
             "its Go sources come from //a:gen, whose files the census does not read"),
            ("a generated source", self.graph(generated, srcs=["//a:generated_test.go"]),
             "its Go sources come from //a:generated_test.go, whose files the census does not read"),
            ("a --tagged that its args cut short", self.graph(args=["--tagged", "$(rootpath :tagged)"]),
             f"the census cannot read its request: {self.GO}: --tagged takes the tagged tests, a tag and a package "
             "directory, and its args end before them"),
            ("a --shard that its args cut short", self.graph(args=["--shard", "1"]),
             f"the census cannot read its request: {self.GO}: --shard takes a shard and a count, whole numbers, and its "
             "args give ['1']"),
        ):
            with self.subTest(name=name):
                self.calls = []
                self.assertEqual(ratchet_moves.plan(graph, self.GO).reason, reason)
                with self.answered(self.BOTH):
                    self.assertEqual(ratchet_moves.Census(graph, None, BASE).lists("head", {self.GO}),
                                     {self.GO: reason})
                self.assertEqual(self.calls, [])

    def test_each_answer_is_matched_by_its_label_and_mode_and_read_whole(self):
        census = ratchet_moves.Census(self.graph(), None, BASE)
        names = {"amd64": ["TestA", "TestB"], "arm64": ["TestA"]}
        with self.answered(names, reply=lambda answers: answers[::-1]):
            self.assertEqual(census.lists("head", {self.GO}),
                             {self.GO: {("amd64", ""): ["TestA", "TestB"], ("arm64", ""): ["TestA"]}})
        absent = {"Name": "TestB", "Reason": "-test.run TestA does not match it", "OtherShard": False}
        with self.answered(names, reply=lambda answers: [{**answer, "Names": ["TestA"], "Absent": [absent]}
                                                         for answer in answers]):
            self.assertEqual(census.lists("head", {self.GO}),
                             {self.GO: {("amd64", ""): ["TestA"], ("arm64", ""): ["TestA"]}})
        once = "which no request asked for once"
        for name, answered, reason in (
            ("go fails", {"code": 1}, "the Go case census failed: no go"),
            ("an answer missing", {"reply": lambda answers: answers[:1]},
             f"the Go case census gave no answer to {self.GO} arm64"),
            ("an answer twice", {"reply": lambda answers: [answers[0], *answers]}, once),
            ("another label", {"reply": lambda answers: [{**answers[0], "Label": "//b:b_test amd64"}, answers[1]]},
             once),
            ("a label without its mode", {"reply": lambda answers: [{**answers[0], "Label": self.GO}, answers[1]]},
             once),
            ("no Absent", {"reply": lambda answers: [{**answer, "Absent": None} for answer in answers]},
             "with Absent 'null', which is no list of cases with the reason each does not run"),
            ("an Absent record without its reason",
             {"reply": lambda answers: [{**answer, "Absent": [{"Name": "TestB"}]} for answer in answers]},
             "which is no list of cases with the reason each does not run"),
            ("a case both run and absent",
             {"reply": lambda answers: [{**answer, "Absent": [{**absent, "Name": "TestA"}]} for answer in answers]},
             "with TestA both run and absent"),
            ("Names that are no list", {"reply": lambda answers: [{**answer, "Names": "TestA"} for answer in answers]},
             "which is no list of names"),
            ("a line that is no JSON", {"reply": lambda answers: ["no json", *answers]}, "Expecting value"),
            ("a label that is no string",
             {"reply": lambda answers: [{**answers[0], "Label": [answers[0]["Label"]]}, answers[1]]}, once),
        ):
            with self.subTest(name=name), self.answered(names, **answered):
                [(label, given)] = census.lists("head", {self.GO}).items()
                self.assertEqual(label, self.GO)
                self.assertIsInstance(given, str)
                self.assertIn(reason, given)

    def test_a_target_that_the_census_cannot_read_leaves_the_others_read(self):
        graph = self.graph(*wrapped_go_test(self.OTHER, "b_test.go"))
        with self.answered(self.BOTH, fails=self.OTHER):
            lists = ratchet_moves.Census(graph, None, BASE).lists("head", {self.GO, self.OTHER})
        self.assertEqual(lists, {
            self.GO: {("amd64", ""): ["TestA"], ("arm64", ""): ["TestA"]},
            self.OTHER: "the Go case census failed: no go",
        })
        self.assertEqual([[request["Label"] for request in requests] for _, _, _, requests in self.calls], [
            [f"{self.GO} amd64", f"{self.GO} arm64", f"{self.OTHER} amd64", f"{self.OTHER} arm64"],
            [f"{self.GO} amd64", f"{self.GO} arm64"],
            [f"{self.OTHER} amd64", f"{self.OTHER} arm64"],
        ])

    def committed(self):
        """A git repository at the root that holds bazel/change-base.sh and the Go sources, committed; its
        commit."""
        (self.root / "bazel").mkdir()
        shutil.copy(Path(__file__).resolve().parent / "change-base.sh", self.root / "bazel" / "change-base.sh")
        git("init", "-q")
        git("add", "-A")
        git("commit", "-q", "-m", "base")
        return git("rev-parse", "HEAD")

    def test_the_change_base_is_read_from_the_files_that_change_base_sh_stages_from_its_commit(self):
        source = self.root / "a" / "a_test.go"
        source.write_text("package a\n\nfunc TestFromCommit(t *testing.T) {}\n")
        base = self.committed()
        source.write_text("package a\n\nfunc TestFromWorktree(t *testing.T) {}\n")
        (self.root / "c").mkdir()
        (self.root / "c" / "c_test.go").write_text("package c\n\nfunc TestNew(t *testing.T) {}\n")
        run, roots = subprocess.run, []

        def census(argv, *, input=None, cwd=None, **options):
            if argv[0] != "go":
                return run(argv, input=input, cwd=cwd, **options)
            roots.append(Path(cwd))
            answers = []
            for request in map(json.loads, input.splitlines()):
                text = "".join((Path(cwd) / path).read_text() for path in request["Files"])
                answers.append({"Label": request["Label"], "Names": re.findall(r"func (Test\w+)", text), "Absent": []})
            return subprocess.CompletedProcess(argv, 0, "".join(json.dumps(answer) + "\n" for answer in answers), "")

        graph = self.graph(*wrapped_go_test("//c:c_test", "c_test.go"))
        reader = ratchet_moves.Census(graph, graph, base)
        with patch.object(ratchet_moves.subprocess, "run", census):
            self.assertEqual(reader.lists("base", {self.GO, "//c:c_test"}), {
                self.GO: {("amd64", ""): ["TestFromCommit"], ("arm64", ""): ["TestFromCommit"]},
                "//c:c_test": "its Go source c/c_test.go is no file at the change base",
            })
            self.assertEqual(reader.lists("head", {self.GO}),
                             {self.GO: {("amd64", ""): ["TestFromWorktree"], ("arm64", ""): ["TestFromWorktree"]}})
            with self.assertRaisesRegex(ValueError, "no change base commit"):
                ratchet_moves.Census(graph, graph, None).lists("base", {self.GO})
        self.assertEqual(len(roots), 2, roots)
        self.assertNotEqual(roots[0], Path("."))
        self.assertEqual(roots[1], Path("."))

    def test_touched_names_each_go_test_whose_go_sources_the_change_edits(self):
        base = self.committed()
        graph = self.graph(*wrapped_go_test(self.OTHER, "b_test.go"))
        head = self.graph(*wrapped_go_test(self.OTHER, "b_test.go", srcs=["//b:extra_test.go"]))
        labels = {self.GO, self.OTHER, self.SH}
        self.assertEqual(ratchet_moves.Census(graph, graph, base).touched(labels), set())
        (self.root / "a" / "a_test.go").write_text("package a\n\nfunc TestEdited(t *testing.T) {}\n")
        self.assertEqual(ratchet_moves.Census(graph, graph, base).touched(labels), {self.GO})
        (self.root / "b" / "extra_test.go").write_text("package a\n")
        self.assertEqual(ratchet_moves.Census(head, graph, base).touched(labels), {self.GO, self.OTHER})
        self.assertEqual(ratchet_moves.Census(graph, graph, None).touched({self.SH}), set())
        with self.assertRaisesRegex(ValueError, "no change base commit"):
            ratchet_moves.Census(graph, graph, None).touched(labels)

    def test_touched_names_each_go_test_whose_configured_request_the_change_edits(self):
        base = self.graph(*wrapped_go_test(self.OTHER, "b_test.go"))
        for name, head, touched in (
            ("no change", base, set()),
            ("a -test.run of its own", self.graph(*wrapped_go_test(self.OTHER, "b_test.go", args=["-test.run", "TestD"])),
             {self.OTHER}),
            ("race", self.graph(*wrapped_go_test(self.OTHER, "b_test.go", race="off")), {self.OTHER}),
            ("its build tags", self.graph(*wrapped_go_test(self.OTHER, "b_test.go", gotags=["smoke", "x", "x"])),
             {self.OTHER}),
        ):
            with self.subTest(name=name), patch.object(ratchet_moves, "edited_go_files", return_value=set()):
                self.assertEqual(ratchet_moves.Census(head, base, BASE).touched({self.GO, self.OTHER, self.SH}), touched)

    def test_a_race_auto_target_whose_sources_hold_a_race_constraint_is_unread(self):
        constrained = "//go:build !race\n\npackage a\n\nfunc TestPlain(t *testing.T) {}\n"
        for name, race, source, expected in (
            ("race auto, no constraint", None, "package a\n// +build race\n", {("amd64", ""): ["TestA"], ("arm64", ""): ["TestA"]}),
            ("race auto, a constraint", None, constrained, "its Go source a/a_test.go has a build constraint on race, "
             'and race = "auto" follows --config=race, which the census does not read'),
            ("race on, a constraint", "on", constrained,
             {("amd64", ""): ["TestA under -race"], ("arm64", ""): ["TestA under -race"]}),
        ):
            with self.subTest(name=name):
                (self.root / "a" / "a_test.go").write_text(source)
                with self.answered(self.BOTH):
                    self.assertEqual(ratchet_moves.Census(self.graph(race=race), None, BASE).lists("head", {self.GO}),
                                     {self.GO: expected})

    def test_a_case_that_moves_from_a_race_target_to_one_without_race_fails_the_split(self):
        family, part, reads, writes = "//a:a_test", "//a:a_test_shard_2", "//r:r_test", "//w:w_test"
        for path in ("a/a2_test.go", "r/r_test.go", "w/w_test.go"):
            (self.root / path).parent.mkdir(exist_ok=True)
            (self.root / path).write_text("package a\n")
        base = RuleGraph([*wrapped_go_test(family, "a_test.go", race="on"),
                          *wrapped_go_test(part, "a2_test.go", race="on")])
        names = {family: ["TestA"], part: ["TestB", "TestC"], reads: ["TestB"], writes: ["TestC"]}

        def census(argv, *, input=None, **_):
            self.assertEqual(argv[0], "go")
            answers = [{"Label": request["Label"], "Names": names[request["Label"].split()[0]], "Absent": []}
                       for request in map(json.loads, input.splitlines())]
            return subprocess.CompletedProcess(argv, 0, "".join(json.dumps(answer) + "\n" for answer in answers), "")

        for name, race, problems in (
            ("race kept", "on", []),
            ("race dropped", "off", [
                f"L: the split of {family} loses 1 case in amd64 and arm64: TestB under -race; the head runs each "
                "fewer times than the members ran it at the change base",
                f"L: the split of {family} adds 1 case in amd64 and arm64 that no member ran at the change base: TestB "
                f"under race=off in {reads}; a new case goes in a change of its own",
            ]),
        ):
            with self.subTest(name=name):
                head = RuleGraph([*wrapped_go_test(family, "a_test.go", race="on"),
                                  *wrapped_go_test(reads, "r_test.go", race=race),
                                  *wrapped_go_test(writes, "w_test.go", race="on")])
                with (
                    patch.object(ratchet_moves.subprocess, "run", census),
                    patch.object(ratchet_moves, "staged", lambda commit, scratch, files: Path(".")),
                    patch.object(ratchet_moves, "edited_go_files", return_value=set()),
                ):
                    found = ratchet_moves.check_splits(
                        {reads: part, writes: part}, size_ratchet.public_tests(base), size_ratchet.public_tests(head),
                        head.rules.keys(), ratchet_moves.Census(head, base, BASE), "L",
                    )
                self.assertEqual(found.problems, problems)
                self.assertEqual(found.members, set() if problems else {family, part})
