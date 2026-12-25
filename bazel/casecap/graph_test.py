"""Millisecond graph-control fixtures; no Bazel process or real test runs."""

import json
import subprocess
import unittest
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest import mock

from bazel_patterns import RuleGraph
from casecap import stale
from casecap.graph import compare, declarations, read_rows, scan_scope, trusted_rows

A = "//a:test"
B = "//b:test"
OLD = '["TestOld"]'
NEW = '["TestNew"]'


def row(label=A, case=OLD, limit=122, origin="-", runner="go"):
    return f"{label}\t{runner}\t{case}\t{limit}\t{origin}\n"


def rows(*lines):
    return read_rows("".join(sorted(lines)).encode(), "fixture")


def test_rule(
    label,
    *,
    source="//bazel/go:wrapper.sh",
    cap=None,
    fragment=None,
    runner=None,
    tags=(),
):
    data = ["//bazel/casecap:check"]
    if fragment:
        data.append(fragment)
    env = {"LEGION_CASE_CAP_TARGET": label}
    if cap is not None:
        env["LEGION_CASE_CAPS"] = cap
    tags = [*tags, *(["bun-runner"] if runner == "bun" else [])]
    return json.dumps(
        {
            "type": "RULE",
            "rule": {
                "name": label,
                "ruleClass": "sh_test",
                "ruleInput": data,
                "attribute": [
                    {"name": "srcs", "stringListValue": [source]},
                    {"name": "data", "stringListValue": data},
                    {"name": "tags", "stringListValue": tags},
                    {
                        "name": "args",
                        "stringListValue": ["--junit"] if runner == "bun" else [],
                    },
                    {
                        "name": "env",
                        "stringDictValue": [
                            {"key": k, "value": v} for k, v in env.items()
                        ],
                    },
                ],
            },
        }
    )


def commit_base(root, files):
    for path, text in files.items():
        (root / path).parent.mkdir(parents=True, exist_ok=True)
        (root / path).write_text(text)
    subprocess.run(["git", "init", "-q", root], check=True)
    subprocess.run(["git", "-C", root, "add", *files], check=True)
    subprocess.run(
        ["git", "-C", root, "-c", "user.name=Fixture", "-c",
         "user.email=fixture@example.invalid", "commit", "-qm", "base"],
        check=True,
    )
    return subprocess.check_output(["git", "-C", root, "rev-parse", "HEAD"], text=True).strip()


class CaseGraphTests(unittest.TestCase):
    def test_only_consumed_base_allowances_can_move(self):
        before = rows(row())
        origin = f'[{json.dumps(A)},"go",{OLD}]'
        for name, head, want in (
            ("raise", rows(row(limit=123)), "rose from 122 to 123"),
            ("added independently", rows(row(case=NEW)), "new exception needs from"),
            ("same-cap move", rows(row(B, NEW, origin=origin)), None),
            ("move and raise", rows(row(B, NEW, 123, origin)), "rose from 122 to 123"),
            ("copied", rows(row(), row(B, NEW, origin=origin)), "still has"),
            ("lowered", rows(row(limit=121)), None),
            ("removed to lower default", rows(), None),
        ):
            with self.subTest(name=name):
                errors = []
                compare(head, before, {A: 60, B: 60}, errors)
                if want:
                    self.assertIn(want, "\n".join(errors))
                else:
                    self.assertEqual(errors, [])

    def test_removing_lower_ceiling_does_not_raise_runnable_case(self):
        errors = []
        compare(rows(), rows(row(limit=59)), {A: 60}, errors)
        self.assertIn("removing cap 59 raises", "\n".join(errors))
        errors = []
        compare(rows(), rows(row(limit=59)), {}, errors)
        self.assertEqual(errors, [])

    def test_strict_row_format(self):
        for content in (
            row() + row(),
            row(case='[ "TestOld"]'),
            row(limit="0122"),
            row(origin='["//a:test","bun",["a.ts","row"]]'),
        ):
            with self.subTest(content=content), self.assertRaises(ValueError):
                rows(content)

    def test_fragment_matches_one_public_action(self):
        with TemporaryDirectory() as temp:
            root = Path(temp)
            file = root / "bazel/casecap/fragments/a/test.tsv"
            file.parent.mkdir(parents=True)
            file.write_text(f"{OLD}\t122\n")
            wrong = root / "a/test.case-caps.tsv"
            wrong.parent.mkdir()
            wrong.write_bytes(file.read_bytes())
            label = "//bazel/casecap/fragments:a/test.tsv"
            reference = f"$(rlocationpath {label})"
            for cap, fragment, limit, want in (
                (reference, label, 122, None),
                (
                    "$(rlocationpath //a:test.case-caps.tsv)",
                    "//a:test.case-caps.tsv",
                    122,
                    "must be //bazel/casecap/fragments:a/test.tsv",
                ),
                (reference, label, 123, "fragment differs"),
                (reference, label, 121, "target ceiling"),
                (reference, None, 122, "not in data"),
                ("default", None, 122, "missing exception fragment"),
                (None, label, 122, "missing LEGION_CASE_CAPS"),
            ):
                head = rows(row(limit=123 if want == "fragment differs" else 122))
                graph = RuleGraph(
                    [
                        test_rule(A, cap=cap, fragment=fragment),
                        test_rule(B, cap="default"),
                    ]
                )
                errors = []
                declarations(graph, {A: limit, B: 60}, head, root, errors)
                if want:
                    self.assertIn(want, "\n".join(errors))
                else:
                    self.assertEqual(errors, [])

    def test_shards_share_their_tests_fragment(self):
        shard = "//a:test_shard_2"
        label = "//bazel/casecap/fragments:a/test.tsv"
        own = "//bazel/casecap/fragments:a/test_shard_2.tsv"
        reference = f"$(rlocationpath {label})"
        with TemporaryDirectory() as temp:
            root = Path(temp)
            file = root / "bazel/casecap/fragments/a/test.tsv"
            file.parent.mkdir(parents=True)
            file.write_text(f"{OLD}\t122\n")
            for name, keyed, cap, fragment, reader, want in (
                ("shared", A, reference, label, None, None),
                (
                    "own fragment",
                    A,
                    f"$(rlocationpath {own})",
                    own,
                    None,
                    f"cap fragment must be {label}",
                ),
                ("default", A, "default", None, None, "missing exception fragment"),
                ("shard row", shard, reference, label, None, f"key them by {A}"),
                (
                    "other test",
                    A,
                    reference,
                    label,
                    label,
                    f"{B}: reaches {label}, reserved for {A}",
                ),
            ):
                with self.subTest(name=name):
                    graph = RuleGraph(
                        [
                            test_rule(
                                A, cap=reference, fragment=label, tags=["go-case-cap"]
                            ),
                            test_rule(
                                shard, cap=cap, fragment=fragment, tags=["go-case-cap"]
                            ),
                            test_rule(B, cap="default", fragment=reader),
                        ]
                    )
                    errors = []
                    declarations(
                        graph,
                        {A: 122, shard: 122, B: 60},
                        rows(row(keyed)),
                        root,
                        errors,
                    )
                    if want:
                        self.assertIn(want, "\n".join(errors))
                    else:
                        self.assertEqual(errors, [])

    def test_stale_rows_take_the_union_of_a_tests_shards(self):
        shard = A + "_shard_2"
        runs = {A: [], shard: ["TestOld"]}

        def census(argv, *, input, **kwargs):
            return "".join(
                json.dumps(runs[json.loads(line)["Label"]]) + "\n"
                for line in input.splitlines()
            )

        gone = f'{A} go ["TestGone"]: stale row: remove it'
        for name, owners, changed, want in (
            ("union", {shard: A}, {shard}, [gone]),
            ("one shard alone", {}, {A}, [gone, f"{A} go {OLD}: stale row: remove it"]),
        ):
            with (
                self.subTest(name=name),
                mock.patch.object(
                    stale,
                    "go_census_request",
                    lambda graph, root, label: {"Label": label, "Files": ["a/a_test.go"]},
                ),
                mock.patch.object(stale.subprocess, "check_output", census),
            ):
                errors, warnings = [], []
                stale.check_go(
                    RuleGraph([test_rule(A), test_rule(shard)]),
                    Path("."),
                    rows(row(), row(case='["TestGone"]')),
                    {},
                    changed,
                    owners,
                    errors,
                    warnings,
                )
                self.assertEqual(errors, [])
                self.assertEqual(warnings, want)

    def test_go_deletions_warn_and_a_reused_stale_case_cannot_keep_its_cap(self):
        removed = [f"TestRemoved{i:02}" for i in range(18)]
        retained = rows(*(row(case=json.dumps([case])) for case in [*removed, "TestKept", "TestReused"]))
        with TemporaryDirectory() as temp:
            root = Path(temp)
            base = commit_base(root, {
                "a/a_test.go": "package a\n" + "".join(
                    f"func {name}(t *testing.T) {{}}\n" for name in [*removed, "TestKept"]
                ),
                "a/b_test.go": "package a\nfunc TestReused(t *testing.T) {}\n",
            })
            graph = RuleGraph([test_rule(A)])
            for names, reuse, expected_warnings in (
                (["TestKept"], False, 18),
                (["TestKept", "TestReused"], True, 18),
                ([*removed, "TestKept"], False, 0),
            ):
                head = retained if reuse else {
                    key: entry for key, entry in retained.items()
                    if key[2] != '["TestReused"]'
                }
                with (
                    self.subTest(names=names),
                    mock.patch.object(stale, "go_census_request", return_value={"Label": A, "Files": ["a/a_test.go"]}),
                    mock.patch.object(stale.subprocess, "check_output", return_value=(json.dumps(names) + "\n") * 2),
                ):
                    problems, warnings = [], []
                    stale.check_go(
                        graph, root, head,
                        {"a/a_test.go": "M"}, {A}, {}, problems, warnings,
                        base=base, before=retained, base_graph=graph,
                    )
                    self.assertEqual(len(warnings), expected_warnings, warnings)
                    self.assertEqual(len(problems), int(reuse), problems)
                    if problems:
                        self.assertIn("TestReused", problems[0])

    def test_go_case_cap_survives_a_target_or_file_move(self):
        before = rows(row(case='["TestKept"]', limit=300))
        for label, path, changes in (
            (B, "b/b_test.go", {"bazel/test-case-exceptions.tsv": "M"}),
            (A, "a/renamed_test.go", {"a/a_test.go": "D", "a/renamed_test.go": "A"}),
        ):
            with self.subTest(label=label, path=path), TemporaryDirectory() as temp:
                root = Path(temp)
                base = commit_base(root, {
                    "a/a_test.go": "package a\nfunc TestKept(t *testing.T) {}\n",
                    "a/owner_test.go": "package a\nfunc TestOther(t *testing.T) {}\n",
                })
                shard = A + "_shard_2"
                old_files = {A: "a/owner_test.go", shard: "a/a_test.go"}
                old_graph = RuleGraph([test_rule(target, tags=["go-case-cap"]) for target in old_files])
                graph = RuleGraph([test_rule(label)])
                files_by_graph = {old_graph: old_files, graph: {label: path}}
                head = before if label == A else rows(row(
                    label, '["TestKept"]', 300, origin='["//a:test","go",["TestKept"]]',
                ))
                problems, warnings = [], []
                with (
                    mock.patch.object(
                        stale, "go_census_request",
                        side_effect=lambda rules, root, target, files=files_by_graph: {
                            "Label": target, "Files": [files[rules][target]],
                        },
                    ),
                    mock.patch.object(stale.subprocess, "check_output", return_value='["TestKept"]\n' * 2),
                ):
                    stale.check_go(
                        graph, root, head, changes, {label}, {}, problems, warnings,
                        base=base, before=before, base_graph=old_graph,
                    )
                self.assertEqual((problems, warnings), ([], []))

    def test_a_capped_case_in_another_packages_test_file_is_found_at_the_base(self):
        retained = rows(row(case='["TestKept"]', limit=300))
        for name, base_files, want in (
            ("the case is at the base", {"b/b_test.go": ["TestKept"]}, 0),
            ("the case is not at the base", {"b/b_test.go": ["TestOther"]}, 1),
            (
                "only another target's file beside it has the case",
                {"b/b_test.go": ["TestOther"], "b/other_test.go": ["TestKept"]},
                1,
            ),
        ):
            with self.subTest(name), TemporaryDirectory() as temp:
                root = Path(temp)
                base = commit_base(root, {
                    path: "package b\n" + "".join(f"func {test}(t *testing.T) {{}}\n" for test in names)
                    for path, names in base_files.items()
                })
                graph = RuleGraph([test_rule(A)])
                problems, warnings = [], []
                with (
                    mock.patch.object(stale, "go_census_request", return_value={"Label": A, "Files": ["b/b_test.go"]}),
                    mock.patch.object(stale.subprocess, "check_output", return_value='["TestKept"]\n' * 2),
                ):
                    stale.check_go(
                        graph, root, retained,
                        {"b/b_test.go": "M"}, {A}, {}, problems, warnings,
                        base=base, before=retained, base_graph=graph,
                    )
                self.assertEqual(warnings, [])
                self.assertEqual(len(problems), want, problems)

    def test_bun_row_for_deleted_target_warns_but_cannot_grant_a_new_target_a_cap(self):
        case = '["a/test.test.ts","example"]'
        retained = rows(row(case=case, runner="bun"))
        fragment = "//bazel/casecap/fragments:a/test.tsv"
        with TemporaryDirectory() as temp:
            root = Path(temp)
            file = root / "bazel/casecap/fragments/a/test.tsv"
            file.parent.mkdir(parents=True)
            file.write_text(f"{case}\t122\n")
            action = test_rule(
                A, source="//a:test.test.ts", runner="bun",
                cap=f"$(rlocationpath {fragment})", fragment=fragment,
            )
            for rules, ceilings, base_tests, counts in (
                ([], {}, {A}, (0, 1)),
                ([action], {A: 122}, set(), (1, 0)),
                ([action], {A: 122}, {A}, (0, 0)),
                ([test_rule(A, cap="default")], {A: 122}, {A}, (1, 0)),
            ):
                with self.subTest(rules=rules, base_tests=base_tests):
                    problems, warnings = [], []
                    defaults = declarations(
                        RuleGraph(rules), ceilings, retained, root, problems, warnings,
                    )
                    compare(retained, retained, defaults, problems, base_tests=base_tests)
                    self.assertEqual((len(problems), len(warnings)), counts, (problems, warnings))

    def test_case_scan_scope_keeps_launch_changes_full(self):
        self.assertEqual(scan_scope({"a/test.ts": "M"}, True), set())
        self.assertIsNone(scan_scope({"a/test.ts": "A"}, True))
        self.assertIsNone(scan_scope({"a/BUILD.bazel": "M"}, True))
        self.assertIsNone(scan_scope({"a/test.ts": "M"}, False))
        self.assertEqual(
            scan_scope({"bazel/casecap/fragments/a/test.tsv": "M"}, True),
            {"//bazel/casecap/fragments:a/test.tsv"},
        )

    def test_missing_base_is_instrumentation_failure(self):
        with (
            TemporaryDirectory() as temp,
            self.assertRaisesRegex(ValueError, "comparison UNKNOWN"),
        ):
            trusted_rows("0" * 40, Path(temp))


if __name__ == "__main__":
    unittest.main()
