"""Millisecond graph-control fixtures; no Bazel process or real test runs."""

import json
import re
import subprocess
import unittest
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest import mock

from bazel_patterns import RuleGraph
from casecap.go_census import go_request, launched_binary
from casecap import stale
from casecap.graph import (
    cap_inputs_changed,
    compare,
    declarations,
    read_rows,
    route,
    trusted_rows,
)

A = "//a:test"
B = "//b:test"
OLD = '["TestOld"]'
NEW = '["TestNew"]'


INNER = "$(rootpath :test_inner)"


def wrapped(*args, gotags=(), env=None):
    """The graph of a test, A, that gives args to a wrapper of one Go test binary, INNER, whose
    gotags a flattened query prints as given. env: the environment of A."""
    inner = json.dumps({
        "type": "RULE",
        "rule": {
            "name": "//a:test_inner",
            "ruleClass": "go_test",
            "ruleInput": ["//a:a_test.go"],
            "attribute": [
                {"name": "srcs", "stringListValue": ["//a:a_test.go"]},
                {"name": "tags", "stringListValue": ["ci-inner", "manual"]},
                {"name": "gotags", "stringListValue": list(gotags)},
                {"name": "args", "stringListValue": []},
            ],
        },
    })
    outer = json.dumps({
        "type": "RULE",
        "rule": {
            "name": A,
            "ruleClass": "sh_test",
            "ruleInput": ["//bazel/go:wrapper.sh", "//a:test_inner"],
            "attribute": [
                {"name": "srcs", "stringListValue": ["//bazel/go:wrapper.sh"]},
                {"name": "data", "stringListValue": ["//a:test_inner"]},
                {"name": "tags", "stringListValue": []},
                {"name": "args", "stringListValue": list(args)},
                *([{"name": "env", "stringDictValue": [{"key": key, "value": value} for key, value in env.items()]}]
                  if env else []),
            ],
        },
    })
    return RuleGraph([outer, inner])


def timed(*args):
    """The graph of a timed service test, A, as the go_test macro declares one with services and a deadline
    (bazel/go/test_pipeline.bzl): deadline.sh runs its service_test_binary //a:test_service with the words after the
    deadline, the service holds them as well, and its runner //a:test_run runs bazel/go/wrapper.sh."""
    run_env = [{"key": "SERVICE_TEST_INNER", "value": "$(rlocationpath //bazel/go:wrapper.sh)"}]
    records = (
        {"name": A, "ruleClass": "timed_service_test", "attribute": [
            {"name": "tags", "stringListValue": ["go-case-cap"]},
            {"name": "args", "stringListValue": ["600", "$(rootpath :test_service)", *args]},
            {"name": "service", "stringValue": "//a:test_service"}]},
        {"name": "//a:test_service", "ruleClass": "service_test_binary", "attribute": [
            {"name": "tags", "stringListValue": ["ci-service-inner"]}, {"name": "args", "stringListValue": list(args)},
            {"name": "data", "stringListValue": ["//a:test_inner"]}, {"name": "test", "stringValue": "//a:test_run"}]},
        {"name": "//a:test_run", "ruleClass": "sh_binary", "attribute": [
            {"name": "srcs", "stringListValue": ["//bazel/go:service-test-run.sh"]},
            {"name": "data", "stringListValue": ["//a:test_inner", "//bazel/go:wrapper.sh"]},
            {"name": "env", "stringDictValue": run_env}]},
    )
    return RuleGraph([*(json.dumps({"type": "RULE", "rule": record}) for record in records),
                      wrapped().rules["//a:test_inner"].line])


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

    def test_only_one_of_four_cases_can_keep_the_removed_cases_cap(self):
        origin = f'[{json.dumps(A)},"go",{OLD}]'
        replacements = [
            row(B, f'["TestMoved{index}"]', origin=origin) for index in range(4)
        ]
        for entries, count in ((replacements[:1], 0), (replacements, 3)):
            with self.subTest(replacements=len(entries)):
                problems = []
                compare(rows(*entries), rows(row()), {B: 122}, problems)
                self.assertEqual(len(problems), count, problems)
                for problem in problems:
                    self.assertIn("source already moved", problem)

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
                    "other test selects the fragment",
                    A,
                    reference,
                    label,
                    label,
                    f"{B}: cap fragment must be //bazel/casecap/fragments:b/test.tsv",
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
                            test_rule(B, cap=reference if reader else "default", fragment=reader),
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
                json.dumps({"Label": json.loads(line)["Label"], "Names": runs[json.loads(line)["Label"]]}) + "\n"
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
            base = commit_base(root, {"a/a_test.go": "package a\n" + "".join(
                f"func {name}(t *testing.T) {{}}\n" for name in [*removed, "TestKept"]
            )})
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
                    mock.patch.object(stale.subprocess, "check_output", return_value=(json.dumps({"Label": A, "Names": names}) + "\n") * 2),
                ):
                    problems, warnings = [], []
                    stale.check_go(
                        RuleGraph([test_rule(A)]), root, head,
                        {"a/a_test.go": "M"}, {A}, {}, problems, warnings,
                        base=base, before=retained,
                    )
                    self.assertEqual(len(warnings), expected_warnings, warnings)
                    self.assertEqual(len(problems), int(reuse), problems)
                    if problems:
                        self.assertIn("TestReused", problems[0])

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
                problems, warnings = [], []
                with (
                    mock.patch.object(stale, "go_census_request", return_value={"Label": A, "Files": ["b/b_test.go"]}),
                    mock.patch.object(stale.subprocess, "check_output", return_value=(json.dumps({"Label": A, "Names": ["TestKept"]}) + "\n") * 2),
                ):
                    stale.check_go(
                        RuleGraph([test_rule(A)]), root, retained,
                        {"b/b_test.go": "M"}, {A}, {}, problems, warnings,
                        base=base, before=retained,
                    )
                self.assertEqual(warnings, [])
                self.assertEqual(len(problems), want, problems)

    def test_a_target_of_many_shards_reads_its_exported_test_file_once(self):
        exported = "b/" + "exported" * 25 + "_test.go"
        retained = rows(row(case='["TestKept"]', limit=300))
        owners = {f"{A}_shard_{i}": A for i in range(2, 20_000)}
        with TemporaryDirectory() as temp:
            root = Path(temp)
            base = commit_base(root, {exported: "package b\nfunc TestKept(t *testing.T) {}\n"})
            problems, warnings = [], []
            with (
                mock.patch.object(stale, "go_census_request", return_value={"Label": A, "Files": [exported]}),
                mock.patch.object(
                    stale.subprocess, "check_output",
                    lambda argv, *, input, **kwargs: (json.dumps({"Label": A, "Names": ["TestKept"]}) + "\n") * len(input.splitlines()),
                ),
            ):
                stale.check_go(
                    RuleGraph([test_rule(A)]), root, retained,
                    {exported: "M"}, {A}, owners, problems, warnings,
                    base=base, before=retained,
                )
        self.assertEqual((problems, warnings), ([], []))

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

    def test_cap_inputs_include_launches_and_fragments(self):
        self.assertFalse(cap_inputs_changed({"a/test.ts": "M"}))
        for path, status in (
            ("a/test.ts", "A"),
            ("a/BUILD.bazel", "M"),
            ("bazel/casecap/fragments/a/test.tsv", "M"),
            ("bazel/test-case-exceptions.tsv", "M"),
        ):
            with self.subTest(path=path, status=status):
                self.assertTrue(cap_inputs_changed({path: status}))

    def test_missing_base_is_instrumentation_failure(self):
        with (
            TemporaryDirectory() as temp,
            self.assertRaisesRegex(ValueError, "comparison UNKNOWN"),
        ):
            trusted_rows("0" * 40, Path(temp))

    def test_go_census_request_reads_quoted_selectors_and_reports_bad_quotes(self):
        graph = wrapped(
            INNER,
            "-test.run", r"'^TestA$$/^a_rerun'\''s_STEP\.INFO$$'",
            "-test.skip", r"'^TestB$$/^#note$$'",
        )
        req = go_request(graph, A, [A, "//a:test_inner"], "amd64")
        self.assertEqual(req["Run"], r"^TestA$/^a_rerun's_STEP\.INFO$")
        self.assertEqual(req["Skip"], r"^TestB$/^#note$")

        bad_graph = wrapped(INNER, "-test.run", "'^TestA")
        with self.assertRaisesRegex(ValueError, rf"{re.escape(A)}: Bazel cannot tokenize its args:"):
            go_request(bad_graph, A, [A, "//a:test_inner"], "amd64")

        problems, warnings = [], []
        stale.check_go(
            bad_graph, Path("."), rows(row()), {"a/a_test.go": "M"}, {A}, {}, problems, warnings,
        )
        self.assertEqual(warnings, [])
        self.assertEqual(len(problems), 1, problems)
        self.assertIn(f"{A}: Bazel cannot tokenize its args:", problems[0])

    def test_go_census_request_reads_the_one_test_a_wrapper_names(self):
        for args, run in (
            (("--test", "TestA", INNER), "^TestA$"),
            ((INNER, "-test.run", "^TestB$$"), "^TestB$"),
            (("--test", "TestA", INNER, "-test.run", "^TestB$$"), "^TestB$"),
            ((INNER, "--test", "TestC"), ""),
            (("--test", "TestA", INNER, "--test", "TestC"), "^TestA$"),
            ((INNER,), ""),
        ):
            with self.subTest(args=args):
                req = go_request(wrapped(*args), A, [A, "//a:test_inner"], "amd64")
                self.assertEqual(req["Run"], run)

    def test_go_census_request_reads_double_dash_test_flags_as_go_does(self):
        for args, run, skip in (
            ((INNER, "--test.skip=^TestA$$"), "", "^TestA$"),
            ((INNER, "--test.run", "^TestB$$", "--test.skip", "^TestC$$"), "^TestB$", "^TestC$"),
            ((INNER, "-test.skip=^TestA$$", "--test.skip=^TestD$$"), "", "^TestD$"),
        ):
            with self.subTest(args=args):
                req = go_request(wrapped(*args), A, [A, "//a:test_inner"], "amd64")
                self.assertEqual((req["Run"], req["Skip"]), (run, skip))

    def test_go_census_request_reads_the_ordinary_tests_of_a_fuzzing_target(self):
        for args, run in (
            ((INNER, "-test.fuzz=^FuzzA$$"), ""),
            ((INNER, "-test.run", "^$$", "-test.fuzz", "^FuzzA$$"), "^$"),
        ):
            with self.subTest(args=args):
                req = go_request(wrapped(*args), A, [A, "//a:test_inner"], "amd64")
                self.assertIsNotNone(req)
                self.assertEqual(req["Run"], run)

    def test_go_census_request_reads_the_tags_of_the_build_outside_a_configuration(self):
        for printed, built in (
            (("smoke", "testhooks", "testhooks"), ["testhooks"]),
            (("smoke", "testhooks"), ["smoke", "testhooks"]),
            (("smoke",), ["smoke"]),
        ):
            with self.subTest(printed=printed):
                req = go_request(wrapped(INNER, gotags=printed), A, [A, "//a:test_inner"], "amd64")
                self.assertEqual(req["Tags"], built)

    def test_go_census_request_reads_only_a_shard_that_the_wrapper_runs(self):
        """The bounds are bazel/go/wrapper.sh's: lines 49-52 read `--shard <index> <count>`, and a later --shard
        replaces an earlier one; valid_shard, lines 108-112, takes a count of digits with no leading 0 that `[ -ge 2 ]`
        reads, and an index of digits with no leading 0 but "0" that `[ -lt <count> ]` reads. Its /bin/sh (dash, as
        bash) reads a whole number up to 2^63 - 1 and refuses a larger one with exit 2."""
        for operands, read in ((("1", "3"), (1, 3)), (("0", str(2**63 - 1)), (0, 2**63 - 1)),
                               ((str(2**63 - 2), str(2**63 - 1)), (2**63 - 2, 2**63 - 1))):
            with self.subTest(operands=operands):
                req = go_request(wrapped("--shard", *operands, INNER), A, [A, "//a:test_inner"], "amd64")
                self.assertEqual((req["Shard"], req["Shards"]), read)
        for operands in (("1",), ("0", "0"), ("0", "1"), ("2", "2"), ("00", "2"), ("0", "02"), ("-1", "2"),
                         ("1", "x"), ("0", str(2**63)), ("0", "9" * 20)):
            with self.subTest(operands=operands), self.assertRaisesRegex(ValueError, "which bazel/go/wrapper.sh refuses"):
                go_request(wrapped(INNER, "--shard", *operands), A, [A, "//a:test_inner"], "amd64")
        for args in (("--shard", "0", "2", "--shard", "1", "2", INNER), ("--shard", "0", "2", INNER, "--shard", "1", "2")):
            with self.subTest(args=args), self.assertRaisesRegex(ValueError, "--shard 2 ways, and the census reads one"):
                go_request(wrapped(*args), A, [A, "//a:test_inner"], "amd64")

    def test_go_census_request_reads_the_shard_of_a_timed_service_test_whose_chain_gives_it_twice(self):
        graph = timed("--shard", "1", "3", INNER, "-test.v")
        chain = route(graph, A)
        self.assertEqual(chain, [A, "//a:test_service", "//a:test_run"])
        self.assertEqual((go_request(graph, A, chain, "amd64")["Shard"], launched_binary(graph, A)), (1, "//a:test_inner"))
        with self.assertRaisesRegex(ValueError, "--shard 2 ways, and the census reads one"):
            go_request(timed("--shard", "1", "3", "--shard", "2", "3", INNER), A, chain, "amd64")

    def test_the_launched_binary_is_the_inner_that_the_wrappers_option_loop_reads(self):
        """bazel/go/wrapper.sh lines 43-63: --tagged takes three operands, --shard two, --check and --native one, and
        the first other word is the inner. A word that its options take, or one after the inner, launches nothing."""
        options = ("--tagged", "$(rootpath //tools/tagged-tests)", "smoke", "a", "--shard", "0", "2", "--check",
                   "$(rootpath //bazel/casecap:check)", "--native", "adapter")
        for args, launched in (
            ((INNER,), "//a:test_inner"),
            ((*options, INNER, "-test.v"), "//a:test_inner"),
            (("--check", INNER), None),
            (("--check", INNER, "$(rootpath :other)"), None),
            (("--shard", "0", INNER), None),
            (("--tagged", "tagged", "smoke", INNER), None),
            (("--native", INNER), None),
            (("-test.v", INNER), None),
            ((), None),
        ):
            with self.subTest(args=args):
                self.assertEqual(launched_binary(wrapped(*args), A), launched)

    def test_go_census_request_reads_only_a_model_whose_run_is_a_string(self):
        model = {"MODELS_GO_TEST_BINARY": '{"run": "^TestA$$"}'}
        self.assertEqual(go_request(wrapped(INNER, env=model), A, [A, "//a:test_inner"], "amd64")["Run"], "^TestA$")
        for text in ("[1]", '{"run": 3}'):
            with self.subTest(text=text), self.assertRaisesRegex(ValueError, "which is no JSON object whose run is a"):
                go_request(wrapped(INNER, env={"MODELS_GO_TEST_BINARY": text}), A, [A, "//a:test_inner"], "amd64")


if __name__ == "__main__":
    unittest.main()
