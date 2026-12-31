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


def case_lists(base, head):
    """A case lister for a split: the cases each target runs at the change base and at the head, one list for
    every mode or a list for each mode; None for a target the fixture does not list, as for a test that runs no
    Go test binary."""

    def listed(side, labels):
        found = base if side == "base" else head
        lists = {}
        for label in labels:
            cases = found.get(label)
            if cases is not None and not isinstance(cases, dict):
                cases = dict.fromkeys(ratchet_moves.MODES, cases)
            lists[label] = None if cases is None else {mode: set(names) for mode, names in cases.items()}
        return lists

    return listed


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
                RuleGraph(rules), self.work, base_rules=base_rules, list_cases=cases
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

    def test_a_proven_split_keeps_the_sources_shards_for_its_first_target_alone(self):
        cases = case_lists({LABEL: ["TestA", "TestB"]}, {MOVED: ["TestA"], SHARDED: ["TestB"]})
        self.check(
            [rule(MOVED, deadline=180, shards=4), rule(SHARDED, deadline=180, shards=4)],
            row(MOVED, moved_from=LABEL) + row(SHARDED, moved_from=LABEL),
            base=[rule(deadline=180, shards=4)],
            cases=cases,
            errors=(f"{SHARDED}: shard_count rose from 1 to 4",),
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

    def split(self, *, rules=(), rows="", head_cases=None, base_cases=None, errors=()):
        """One family of three targets, two kept and the third split between two new rows and a new target on
        the default budget, unless the case changes it."""
        base_rows = "".join(row(label) for label in FAMILY_PARTS)
        self.addCleanup(self.base_list.write_text, self.base_list.read_text())
        self.base_list.write_text(base_rows)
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
            base=[rule(label, deadline=180) for label in FAMILY_PARTS],
            cases=case_lists(base_cases or BASE_CASES, head_cases or SPLIT_CASES),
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
        sides, listed = [], case_lists(base_cases, head_cases)

        def counted(side, labels):
            sides.append(side)
            return listed(side, labels)

        self.check(head, rows, base=base, cases=counted)
        self.assertEqual(sides, ["base", "head"])
        self.check(
            head, rows, base=base, cases=case_lists(base_cases, head_cases | {moved_b: ["TestQ"]}),
            errors=(
                f"the split of {other_parts[0]} loses 1 case in amd64 and arm64: TestR",
                f"the split of {other_parts[0]} runs 1 case in more than one target in amd64 and arm64: TestQ in "
                f"{moved_a} and {moved_b}",
                f"{moved_b}: from {other_parts[1]}: source already moved to {moved_a}",
            ),
        )

    def test_a_split_that_loses_a_case_fails(self):
        already = f"{WRITES}: from {FAMILY_PARTS[2]}: source already moved to {READS}"
        for name, cases, errors in (
            ("in every mode", SPLIT_CASES | {DEFAULT_BUDGET: ["TestH"]}, (
                f"the split of {FAMILY} loses 1 case in amd64 and arm64: TestG; a member ran each at the change "
                "base, and no target of the split runs it at the head",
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
        self.split(
            head_cases=SPLIT_CASES | {WRITES: ["TestF", "TestG"]},
            errors=(
                f"the split of {FAMILY} runs 1 case in more than one target in amd64 and arm64: "
                f"TestG in {DEFAULT_BUDGET} and {WRITES}",
                f"{WRITES}: from {FAMILY_PARTS[2]}: source already moved to {READS}",
            ),
        )

    def test_a_split_with_an_empty_or_unreadable_case_list_fails(self):
        already = f"{WRITES}: from {FAMILY_PARTS[2]}: source already moved to {READS}"
        for name, base_cases, head_cases, reason in (
            ("empty at the head", BASE_CASES, SPLIT_CASES | {READS: []},
             f"{READS} at the head lists no case in amd64 and arm64"),
            ("empty at the base", BASE_CASES | {FAMILY: []}, SPLIT_CASES,
             f"{FAMILY} at the change base lists no case in amd64 and arm64"),
            ("empty in one mode", BASE_CASES, SPLIT_CASES | {WRITES: {"amd64": ["TestF"], "arm64": []}},
             f"{WRITES} at the head lists no case in arm64"),
            ("unread", BASE_CASES, {key: value for key, value in SPLIT_CASES.items() if key != WRITES},
             f"{WRITES} at the head runs no Go test binary whose cases the census reads"),
        ):
            with self.subTest(name=name):
                self.split(
                    base_cases=base_cases, head_cases=head_cases,
                    errors=(f"the split of {FAMILY} is UNKNOWN, so it is refused: {reason}", already),
                )

    def test_a_split_whose_census_fails_is_unknown(self):
        def failing(side, labels):
            raise ValueError("the Go case census failed: no go")

        self.addCleanup(self.base_list.write_text, self.base_list.read_text())
        self.base_list.write_text("".join(row(label) for label in FAMILY_PARTS[:2]))
        self.check(
            [rule(FAMILY, deadline=180), rule(READS, deadline=180), rule(WRITES, deadline=180)],
            row(FAMILY) + row(READS, moved_from=FAMILY_PARTS[1]) + row(WRITES, moved_from=FAMILY_PARTS[1]),
            base=[rule(label, deadline=180) for label in FAMILY_PARTS[:2]],
            cases=failing,
            errors=(
                f"the split of {FAMILY} is UNKNOWN, so it is refused: the Go case census failed: no go",
                f"{WRITES}: from {FAMILY_PARTS[1]}: source already moved to {READS}",
            ),
        )

    def test_a_split_from_a_target_that_still_runs_fails(self):
        self.split(
            rules=(rule(WRITES, deadline=180), rule(FAMILY_PARTS[2], size="small")),
            errors=(
                f"the split of {FAMILY}: {FAMILY_PARTS[2]}, the from of {READS} and {WRITES}, still runs at the "
                "head; each member that a split's rows name must be gone",
                f"{WRITES}: from {FAMILY_PARTS[2]}: source already moved to {READS}",
            ),
        )

    def test_a_split_row_above_its_sources_budget_fails(self):
        self.split(
            rules=(rule(WRITES, deadline=200),),
            rows=row(WRITES, deadline=200, moved_from=FAMILY_PARTS[2]),
            errors=(f"{WRITES}: deadline rose from 180 to 200",),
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
                size_ratchet.compare(
                    raised,
                    {LABEL: raised[LABEL].budget},
                    before,
                    size_ratchet.limits(empty / size_ratchet.RC),
                    problems,
                    {LABEL: before[LABEL].budget},
                )
                self.assertEqual(problems, [f"{LABEL}: deadline rose from 180 to 181"])


def wrapped_go_test(label, source):
    """The rules of label, a test that runs one Go test binary through //bazel/go:wrapper.sh, whose one
    source is source in label's package."""
    package, name = label.removeprefix("//").split(":")
    inner = f"//{package}:{name}_inner"
    return [
        json.dumps({"type": "RULE", "rule": {
            "name": inner, "ruleClass": "go_test", "ruleInput": [f"//{package}:{source}"], "attribute": [
                {"name": "srcs", "stringListValue": [f"//{package}:{source}"]},
                {"name": "tags", "stringListValue": ["ci-inner", "manual"]},
                {"name": "gotags", "stringListValue": []},
                {"name": "args", "stringListValue": []},
            ],
        }}),
        json.dumps({"type": "RULE", "rule": {
            "name": label, "ruleClass": "sh_test", "ruleInput": ["//bazel/go:wrapper.sh", inner], "attribute": [
                {"name": "srcs", "stringListValue": ["//bazel/go:wrapper.sh"]},
                {"name": "data", "stringListValue": [inner]},
                {"name": "tags", "stringListValue": []},
                {"name": "args", "stringListValue": [f"$(rootpath :{name}_inner)"]},
            ],
        }}),
    ]


class GoCasesTest(unittest.TestCase):
    """ratchet_moves.go_cases, with each `go run` of the census and each change-base.sh answered here."""

    GO, SH = "//a:a_test", "//sh:sh_test"

    def setUp(self):
        self.root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.enterContext(contextlib.chdir(self.root))
        (self.root / "a").mkdir()
        (self.root / "a" / "a_test.go").write_text("package a\n")
        self.graph = RuleGraph([*wrapped_go_test(self.GO, "a_test.go"), rule(self.SH)])
        self.calls = []

    def answered(self, names, *, label=None, code=0, count=None):
        def run(argv, *, input=None, cwd=None, env=None, **_):
            self.calls.append((argv, cwd, env, input))
            if argv[0] == "bash":
                for path in argv[5:]:
                    staged = Path(argv[4]) / "files" / path
                    staged.parent.mkdir(parents=True, exist_ok=True)
                    staged.write_text("package a\n")
                return subprocess.CompletedProcess(argv, 0, "", "")
            answers = [json.dumps({"Label": label or request["Label"], "Names": names[request["Arch"]]})
                       for request in map(json.loads, input.splitlines())]
            stdout = "".join(f"{answer}\n" for answer in answers[:count])
            return subprocess.CompletedProcess(argv, code, stdout, "no go" if code else "")

        return patch.object(ratchet_moves.subprocess, "run", run)

    def test_a_go_test_lists_the_cases_of_each_mode_and_a_test_without_go_lists_none(self):
        with self.answered({"amd64": ["TestA", "TestB"], "arm64": ["TestA"]}):
            lists = ratchet_moves.go_cases(self.graph, Path("."), [self.GO, self.SH])
        self.assertEqual(lists, {self.GO: {"amd64": {"TestA", "TestB"}, "arm64": {"TestA"}}, self.SH: None})
        [(argv, cwd, env, requests)] = self.calls
        self.assertEqual(argv, ["go", "run", str(Path("bazel/casecap/census/main.go").resolve())])
        self.assertEqual((cwd, env["GOWORK"], env["GO111MODULE"]), (Path("."), "off", "off"))
        self.assertEqual([(request["Label"], request["Arch"], request["Files"])
                          for request in map(json.loads, requests.splitlines())],
                         [(self.GO, "amd64", ["a/a_test.go"]), (self.GO, "arm64", ["a/a_test.go"])])

    def test_the_change_base_lists_the_cases_of_the_sources_that_it_holds(self):
        (self.root / "a" / "a_test.go").unlink()
        with self.answered({"amd64": ["TestOld"], "arm64": ["TestOld"]}):
            lists = ratchet_moves.census(RuleGraph([rule(self.SH)]), self.graph, BASE)("base", [self.GO])
        self.assertEqual(lists, {self.GO: {"amd64": {"TestOld"}, "arm64": {"TestOld"}}})
        (staging, _, _, _), (_, cwd, _, _) = self.calls
        self.assertEqual(staging[:4] + staging[5:], ["bash", "bazel/change-base.sh", ".", BASE, "a/a_test.go"])
        self.assertEqual(cwd, Path(staging[4]) / "files")

    def test_a_census_that_cannot_list_a_go_test_raises(self):
        names = {"amd64": ["TestA"], "arm64": ["TestA"]}
        for name, answered, reason in (
            ("go fails", {"code": 1}, "the Go case census failed: no go"),
            ("too few answers", {"count": 1}, "the Go case census answered 1 of 2 requests"),
            ("another label", {"label": "//b:b_test"}, "the Go case census answered .*//b:b_test.* for //a:a_test"),
        ):
            with self.subTest(name=name), self.answered(names, **answered), self.assertRaisesRegex(ValueError, reason):
                ratchet_moves.go_cases(self.graph, Path("."), [self.GO])
        (self.root / "a" / "a_test.go").unlink()
        with self.subTest(name="absent source"), self.assertRaisesRegex(ValueError, "census cannot read"):
            ratchet_moves.go_cases(self.graph, Path("."), [self.GO])
        with self.subTest(name="no base commit"), self.assertRaisesRegex(ValueError, "no change base commit"):
            ratchet_moves.census(self.graph, self.graph, None)("base", [self.GO])
        self.assertEqual(ratchet_moves.census(self.graph, self.graph, None)("base", [self.SH]), {self.SH: None})
