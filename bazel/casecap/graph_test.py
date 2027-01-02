"""Millisecond graph-control fixtures; no Bazel process or real test runs."""

import contextlib
import io
import json
import os
import re
import shlex
import shutil
import subprocess
import unittest
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest import mock

from bazel_patterns import RuleGraph
from casecap.go_census import go_request
from casecap import graph as case_graph
from casecap import stale
from casecap.graph import (
    cap_inputs_changed,
    compare,
    declarations,
    read_rows,
    trusted_rows,
)

# The Bazel target names the built Go census by its runfiles path; the fixtures run it from their
# own directories, so the path is made absolute. Without it, the fixtures `go run` its source.
if os.environ.get("LEGION_CASECAP_CENSUS") and not os.path.isabs(os.environ["LEGION_CASECAP_CENSUS"]):
    os.environ["LEGION_CASECAP_CENSUS"] = str(
        Path(__file__).resolve().parents[2] / os.environ["LEGION_CASECAP_CENSUS"]
    )

A = "//a:test"
B = "//b:test"
OLD = '["TestOld"]'
NEW = '["TestNew"]'


INNER = "$(rootpath :test_inner)"


def wrapped(*args, gotags=(), srcs=("//a:a_test.go",), data=()):
    """The graph of a test, A, that gives args to a wrapper of one Go test binary, INNER, whose
    gotags a flattened query prints as given, which compiles srcs and reads data."""
    inner = json.dumps({
        "type": "RULE",
        "rule": {
            "name": "//a:test_inner",
            "ruleClass": "go_test",
            "ruleInput": [*srcs, *data],
            "attribute": [
                {"name": "srcs", "stringListValue": list(srcs)},
                {"name": "data", "stringListValue": list(data)},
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
            ],
        },
    })
    return RuleGraph([outer, inner])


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


# The one command that a stale Go row's error prints, run at the repository's root, and its sources
# under bazel/: it reads the table with the inventory's parser.
PRUNE = "python3 bazel/casecap/prune_stale.py"
PRUNE_SOURCES = ("casecap/prune_stale.py", "casecap/graph.py", "bazel_patterns.py", "ratchet_moves.py")
HEADER_LINE = "public_target\trunner\tcase_id\tcap_seconds\tfrom\n"


def go_file(names):
    return 'package a\n\nimport "testing"\n\n' + "".join(f"func {name}(t *testing.T) {{}}\n" for name in names)


def with_census(root, *sources):
    """root holds the Go census, which reads the cases its test files declare, and each source of
    bazel/."""
    for source in ("casecap/census/main.go", *sources):
        (root / "bazel" / source).parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(Path(__file__).resolve().parents[1] / source, root / "bazel" / source)


def stale_error(name):
    return (
        f"{A} go {json.dumps([name])}: stale row: no tracked *_test.go declares {name}; "
        f"remove it with `{PRUNE}`"
    )


RIG = "//r:rig_test"


def rule(name, kind, inputs, outputs=(), **attributes):
    return json.dumps({"type": "RULE", "rule": {
        "name": name,
        "ruleClass": kind,
        "ruleInput": list(inputs),
        "ruleOutput": list(outputs),
        "attribute": [{"name": key, "stringListValue": list(value)} for key, value in attributes.items()],
    }})


def rig_graph(*packages, provider="go_srcs", extra=(), rig=RIG):
    """The graph of rig, a custom rig that builds the Go test binary of each package, whose test file
    is <package>/<package>_test.go, through a go_srcs (or a rig_binaries) over its go_test."""
    inputs = [f"//{package}:compilable_test" for package in packages]
    return RuleGraph([
        rule(rig, "sh_test", ["//r:rig.sh", f"{rig}_sources"], srcs=["//r:rig.sh"], data=[f"{rig}_sources"], tags=[]),
        rule(f"{rig}_sources", provider, inputs),
        *(rule(f"//{package}:compilable_test", "go_test", [f"//{package}:{package}_test.go"],
               srcs=[f"//{package}:{package}_test.go"]) for package in packages),
        *extra,
    ])


def package_file(package, names, text=""):
    return go_file(names).replace("package a", f"package {package}") + text


def cap_error(label, name, cap=300):
    return (
        f"{label} go {json.dumps([name])}: no case at the change base for cap {cap}; "
        f"use at most {stale.DEFAULT} seconds"
    )


def rig_check(graph, root, head, changes, base, before, base_graph):
    """check_go's problems and warnings for a change from base, and the UNKNOWN lines it prints."""
    problems, warnings, shown = [], [], io.StringIO()
    with contextlib.redirect_stdout(shown):
        stale.check_go(
            graph, root, head, changes, set(), {}, problems, warnings,
            base=base, before=before, base_graph=base_graph,
        )
    return problems, warnings, [line for line in shown.getvalue().splitlines() if "UNKNOWN" in line]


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
        for first in (A, f"{A}_shard_1"):
            with self.subTest(first=first):
                self.fragment_of_shards(first)

    def fragment_of_shards(self, first):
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
                *([("first shard row", first, reference, label, None, f"key them by {A}")] if first != A else []),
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
                                first, cap=reference, fragment=label, tags=["go-case-cap"]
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
                        {first: 122, shard: 122, B: 60},
                        rows(row(keyed)),
                        root,
                        errors,
                    )
                    if want:
                        self.assertIn(want, "\n".join(errors))
                    else:
                        self.assertEqual(errors, [])

    def test_stale_rows_take_the_union_of_a_tests_shards(self):
        for first, suited in ((A, False), (f"{A}_shard_1", False), (f"{A}_shard_1", True)):
            with self.subTest(first=first, suited=suited):
                self.stale_rows_of_shards(first, suited)

    def stale_rows_of_shards(self, first, suited):
        shard = A + "_shard_2"
        runs = {first: [], shard: ["TestOld"]}

        def census(argv, *, input, **kwargs):
            return "".join(
                json.dumps({"Label": json.loads(line)["Label"], "Names": runs[json.loads(line)["Label"]]}) + "\n"
                for line in input.splitlines()
            )

        suite = [json.dumps({"type": "RULE", "rule": {"name": A, "ruleClass": "test_suite"}})] if suited else []
        owner = {first: A} if first != A else {}
        # TestOld is declared and runs in the other shard; TestGone is declared by no test file.
        gone = stale_error("TestGone")
        for name, owners, changed, want in (
            ("union", owner | {shard: A}, {shard}, []),
            ("one shard alone", owner, {first}, [f"{A} go {OLD}: stale row: remove it"]),
        ):
            with (
                self.subTest(name=name),
                TemporaryDirectory() as temp,
            ):
                root = Path(temp)
                commit_base(root, {"a/a_test.go": go_file(["TestOld"])})
                with_census(root)
                with (
                    mock.patch.object(
                        stale,
                        "go_census_request",
                        lambda graph, root, label: {"Label": label, "Files": ["a/a_test.go"]},
                    ),
                    mock.patch.object(stale.subprocess, "check_output", census),
                ):
                    errors, warnings = [], []
                    stale.check_go(
                        RuleGraph([*suite, test_rule(first), test_rule(shard)]),
                        root,
                        rows(row(), row(case='["TestGone"]')),
                        {},
                        changed,
                        owners,
                        errors,
                        warnings,
                    )
                self.assertEqual(errors, [gone])
                self.assertEqual(warnings, want)

    def test_a_deleted_go_case_whose_row_stays_fails_and_a_reused_stale_case_still_errors(self):
        removed = [f"TestRemoved{i:02}" for i in range(18)]
        retained = rows(*(row(case=json.dumps([case])) for case in [*removed, "TestKept", "TestReused"]))
        with TemporaryDirectory() as temp:
            root = Path(temp)
            base = commit_base(root, {"a/a_test.go": go_file([*removed, "TestKept"])})
            with_census(root)
            for names, reuse, stale_names in (
                (["TestKept"], False, removed),
                (["TestKept", "TestReused"], True, removed),
                ([*removed, "TestKept"], False, []),
            ):
                head = retained if reuse else {
                    key: entry for key, entry in retained.items()
                    if key[2] != '["TestReused"]'
                }
                # The change deletes from a/a_test.go the cases its census no longer runs.
                (root / "a/a_test.go").write_text(go_file(names))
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
                    self.assertEqual(warnings, [])
                    reused = [problem for problem in problems if "TestReused" in problem]
                    self.assertEqual(len(reused), int(reuse), problems)
                    self.assertEqual(
                        [problem for problem in problems if problem not in reused],
                        [stale_error(name) for name in stale_names],
                    )

    def test_a_stale_row_fails_when_the_declared_cases_cannot_be_read(self):
        with TemporaryDirectory() as temp:
            root = Path(temp)
            # A tracked test file does not parse, so the cases that its test files declare cannot be read.
            commit_base(root, {"a/a_test.go": go_file(["TestKept"]), "a/broken_test.go": "package a\n\nfunc TestGone(\n"})
            with_census(root)
            with (
                mock.patch.object(stale, "go_census_request", return_value={"Label": A, "Files": ["a/a_test.go"]}),
                mock.patch.object(stale.subprocess, "check_output", return_value=(json.dumps({"Label": A, "Names": ["TestKept"]}) + "\n") * 2),
            ):
                problems, warnings = [], []
                stale.check_go(
                    RuleGraph([test_rule(A)]), root, rows(row(case='["TestKept"]'), row(case='["TestGone"]')),
                    {"a/a_test.go": "M"}, {A}, {}, problems, warnings,
                )
        self.assertEqual(warnings, [])
        self.assertEqual(len(problems), 1, problems)
        self.assertTrue(
            problems[0].startswith(f'{A} go ["TestGone"]: stale row check failed: declared Go cases UNKNOWN'),
            problems,
        )

    def test_the_printed_command_removes_the_stale_rows_and_the_check_then_passes(self):
        removed = [f"TestRemoved{i:02}" for i in range(18)]
        names = [*removed, "TestKept"]
        table = HEADER_LINE + "".join(
            sorted(row(case=json.dumps([name]), limit=300) for name in names)
        )
        fragment = "".join(sorted(f'{json.dumps([name])}\t300\n' for name in names))
        with TemporaryDirectory() as temp:
            root = Path(temp)
            base = commit_base(root, {
                "a/a_test.go": go_file(names),
                "bazel/test-case-exceptions.tsv": table,
                "bazel/casecap/fragments/a/test.tsv": fragment,
            })
            with_census(root, *PRUNE_SOURCES)
            # The change deletes the 18 cases and keeps their rows.
            (root / "a/a_test.go").write_text(go_file(["TestKept"]))

            def check():
                head = read_rows((root / "bazel/test-case-exceptions.tsv").read_bytes(), "head")
                problems, warnings = [], []
                with (
                    mock.patch.object(stale, "go_census_request", return_value={"Label": A, "Files": ["a/a_test.go"]}),
                    mock.patch.object(stale.subprocess, "check_output", return_value=(json.dumps({"Label": A, "Names": ["TestKept"]}) + "\n") * 2),
                ):
                    stale.check_go(
                        RuleGraph([test_rule(A)]), root, head,
                        {"a/a_test.go": "M"}, {A}, {}, problems, warnings,
                        base=base, before=read_rows(table.encode(), "base"),
                    )
                return problems, warnings

            problems, warnings = check()
            self.assertEqual(problems, [stale_error(name) for name in removed])
            self.assertEqual(warnings, [])
            commands = {re.search(r"`([^`]+)`", problem)[1] for problem in problems}
            self.assertEqual(commands, {PRUNE})

            result = subprocess.run(
                shlex.split(PRUNE), cwd=root, capture_output=True, text=True, check=False,
            )
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertEqual(check(), ([], []))
            self.assertEqual(
                (root / "bazel/test-case-exceptions.tsv").read_text(),
                HEADER_LINE + row(case='["TestKept"]', limit=300),
            )
            self.assertEqual(
                (root / "bazel/casecap/fragments/a/test.tsv").read_text(), '["TestKept"]\t300\n',
            )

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

    def test_a_selected_target_without_a_census_fails_for_a_case_no_test_file_declares(self):
        # A custom rig selects its cases when it runs, so no census says which it runs; a case that
        # no tracked test file declares runs in none, and one that a file declares may run.
        retained = rows(row(case='["TestGone"]', limit=300), row(case='["TestKept"]', limit=300))
        with TemporaryDirectory() as temp:
            root = Path(temp)
            commit_base(root, {"a/a_test.go": go_file(["TestKept"])})
            with_census(root)
            problems, warnings = [], []
            with mock.patch.object(stale, "go_census_request", return_value=None):
                stale.check_go(
                    RuleGraph([test_rule(A)]), root, retained,
                    {"a/a_test.go": "M"}, {A}, {}, problems, warnings,
                )
        self.assertEqual((problems, warnings), ([stale_error("TestGone")], []))

    def test_a_custom_rigs_row_for_a_case_that_only_a_package_it_does_not_build_declares_warns(self):
        # The rig builds package a alone, and only package b declares TestReused, at both revisions, so
        # the rig runs no TestReused: the row is stale for the rig, though another file declares it.
        retained = rows(row(RIG, '["TestKept"]', 300), row(RIG, '["TestReused"]', 300))
        with TemporaryDirectory() as temp:
            root = Path(temp)
            base = commit_base(root, {
                "a/a_test.go": go_file(["TestKept"]),
                "b/b_test.go": package_file("b", ["TestReused"]),
            })
            with_census(root)
            # The change adds another case to package a.
            (root / "a/a_test.go").write_text(go_file(["TestKept", "TestNew"]))
            problems, warnings = [], []
            stale.check_go(
                rig_graph("a"), root, retained, {"a/a_test.go": "M"}, set(), {}, problems, warnings,
                base=base, before=retained, base_graph=rig_graph("a"),
            )
        self.assertEqual((problems, warnings), ([], [f'{RIG} go ["TestReused"]: stale row: remove it']))

    def test_a_change_to_a_test_file_that_a_custom_rig_is_given_selects_the_rig(self):
        for provider in ("go_srcs", "rig_binaries"):
            with self.subTest(provider):
                graph = rig_graph("a", provider=provider)
                self.assertEqual(stale.changed_go_actions(graph, {RIG: {"TestOld"}}, {"a/a_test.go": "M"}), {RIG})

    def test_a_custom_rig_cannot_give_a_stale_rows_cap_to_a_case_it_adds_back(self):
        # No census says which cases a custom rig runs, so the check reads the test files that the rig
        # is given. A case that none of them declared at the change base ran in the rig under no cap.
        retained = rows(row(RIG, '["TestKept"]', 300), row(RIG, OLD, 300))
        raw = 'const text = `\nfunc TestOld(t *testing.T) {}\n`\n'
        for name, packages, base_files, head_files, want in (
            ("no test file that the rig is given declares the case at the base", ("a",),
             {"a/a_test.go": go_file(["TestKept"])}, {"a/a_test.go": go_file(["TestKept", "TestOld"])},
             ([cap_error(RIG, "TestOld")], [])),
            ("a test file that the rig is given declares it at the base", ("a",),
             {"a/a_test.go": go_file(["TestKept", "TestOld"])},
             {"a/a_test.go": go_file(["TestKept", "TestOld"]) + "\nfunc TestNew(t *testing.T) {}\n"}, ([], [])),
            ("a package that the rig does not build declares it at the base", ("a",),
             {"a/a_test.go": go_file(["TestKept"]), "b/b_test.go": package_file("b", ["TestOld"])},
             {"a/a_test.go": go_file(["TestKept", "TestOld"])}, ([cap_error(RIG, "TestOld")], [])),
            ("another package that the rig builds declares it at the base", ("a", "b"),
             {"a/a_test.go": go_file(["TestKept"]), "b/b_test.go": package_file("b", ["TestOld"])},
             {"a/a_test.go": go_file(["TestKept", "TestOld"]), "b/b_test.go": package_file("b", [])}, ([], [])),
            ("a comment between func and the name at the base", ("a",),
             {"a/a_test.go": go_file(["TestKept"]) + "\nfunc /* note */ TestOld(t *testing.T) {}\n"},
             {"a/a_test.go": go_file(["TestKept", "TestOld"])}, ([], [])),
            ("a comment between func and the name now, and no case at the base", ("a",),
             {"a/a_test.go": go_file(["TestKept"])},
             {"a/a_test.go": go_file(["TestKept"]) + "\nfunc /* note */ TestOld(t *testing.T) {}\n"},
             ([cap_error(RIG, "TestOld")], [])),
            ("a raw string at the base", ("a",),
             {"a/a_test.go": go_file(["TestKept"]) + raw}, {"a/a_test.go": go_file(["TestKept", "TestOld"])},
             ([cap_error(RIG, "TestOld")], [])),
            ("a raw string now, and no case at the base", ("a",),
             {"a/a_test.go": go_file(["TestKept"])}, {"a/a_test.go": go_file(["TestKept"]) + raw},
             ([f"{RIG} go {OLD}: stale row: no tracked *_test.go declares TestOld; remove it with `{PRUNE}`"], [])),
            ("only a package that the rig does not build declares it now", ("a",),
             {"a/a_test.go": go_file(["TestKept"]), "b/b_test.go": package_file("b", ["TestOther"])},
             {"a/a_test.go": go_file(["TestKept", "TestNew"]), "b/b_test.go": package_file("b", ["TestOld"])},
             ([], [f"{RIG} go {OLD}: stale row: remove it"])),
        ):
            with self.subTest(name), TemporaryDirectory() as temp:
                root = Path(temp)
                base = commit_base(root, base_files)
                with_census(root)
                for path, text in head_files.items():
                    (root / path).parent.mkdir(parents=True, exist_ok=True)
                    (root / path).write_text(text)
                problems, warnings = [], []
                # Only a test file changes, so the rig is selected through the go_srcs it reads.
                stale.check_go(
                    rig_graph(*packages), root, retained, {"a/a_test.go": "M"}, set(), {}, problems, warnings,
                    base=base, before=retained, base_graph=rig_graph(*packages),
                )
                self.assertEqual((problems, warnings), want)

    def test_a_custom_rig_given_no_test_file_keeps_a_cap_only_for_a_case_a_test_file_declared_at_the_base(self):
        # A rig given no test file may run any case, so any tracked test file at the change base counts.
        rig = "//r:rig_test"
        retained = rows(row(rig, '["TestKept"]', 300), row(rig, OLD, 300))
        for name, base_files, head, want in (
            ("no test file declares the case at the base", {"a/a_test.go": go_file(["TestKept"])},
             ["TestKept", "TestOld"], [cap_error(rig, "TestOld")]),
            ("another package's test file declares it at the base",
             {"a/a_test.go": go_file(["TestKept"]), "b/b_test.go": package_file("b", ["TestOld"])},
             ["TestKept", "TestOld"], []),
            ("a raw string declares it at the base",
             {"a/a_test.go": go_file(["TestKept"]) + 'const text = `\nfunc TestOld(t *testing.T) {}\n`\n'},
             ["TestKept", "TestOld"], [cap_error(rig, "TestOld")]),
        ):
            with self.subTest(name), TemporaryDirectory() as temp:
                root = Path(temp)
                base = commit_base(root, base_files)
                with_census(root)
                (root / "a/a_test.go").write_text(go_file(head))
                problems, warnings = [], []
                stale.check_go(
                    RuleGraph([test_rule(rig, source="//r:rig.sh")]), root, retained,
                    {"a/a_test.go": "M"}, {rig}, {}, problems, warnings,
                    base=base, before=retained, base_graph=RuleGraph([test_rule(rig, source="//r:rig.sh")]),
                )
                self.assertEqual((problems, warnings), (want, []))

    def test_a_custom_rig_keeps_a_moved_cap_only_for_a_case_that_the_source_target_had_at_the_base(self):
        # The change removes //a:native_test's row for TestOld and gives its cap to the rig's TestNew.
        # Only b/b_test.go, which //a:native_test does not build, declared TestOld at the base.
        native = "//a:native_test"
        before = rows(row(native, OLD, 300))
        head = rows(row(RIG, NEW, 300, f'[{json.dumps(native)},"go",{OLD}]'))
        native_rule = rule(native, "go_test", ["//a:a_test.go"], srcs=["//a:a_test.go"])
        for name, a_file, extra, want in (
            ("the source target's test file lacks the case", go_file(["TestKept"]), (native_rule,),
             [cap_error(RIG, "TestNew")]),
            ("the source target's test file declares the case", go_file(["TestKept", "TestOld"]), (native_rule,), []),
            ("the change deletes the source target, whose package lacks the case", go_file(["TestKept"]), (),
             [cap_error(RIG, "TestNew")]),
        ):
            with self.subTest(name), TemporaryDirectory() as temp:
                root = Path(temp)
                base = commit_base(root, {"a/a_test.go": a_file, "b/b_test.go": package_file("b", ["TestOld"])})
                with_census(root)
                (root / "c").mkdir()
                (root / "c/c_test.go").write_text(package_file("c", ["TestNew"]))
                problems, warnings = [], []
                stale.check_go(
                    rig_graph("c", extra=extra), root, head, {"c/c_test.go": "A"}, set(), {}, problems, warnings,
                    base=base, before=before, base_graph=rig_graph("c", extra=(native_rule,)),
                )
                self.assertEqual((problems, warnings), (want, []))

    def test_a_custom_rig_reads_the_test_files_that_its_build_compiled_at_the_change_base(self):
        # The rule graph at the change base says which test files the build of the row's source target
        # compiled then, whichever files its build compiles now.
        old_rig = "//r:old_rig_test"
        moved = rows(row(RIG, NEW, 300, f'[{json.dumps(old_rig)},"go",{OLD}]'))
        for name, base_graph, graph, base_files, head_files, head, before, want in (
            ("the rig's test file moved from a to b with the case", rig_graph("a"), rig_graph("b"),
             {"a/a_test.go": go_file(["TestKept", "TestOld"])},
             {"b/b_test.go": package_file("b", ["TestKept", "TestOld"])},
             rows(row(RIG, OLD, 300)), rows(row(RIG, OLD, 300)), []),
            ("the rig compiled a, and only b declared the case, at the base", rig_graph("a"), rig_graph("b"),
             {"a/a_test.go": go_file(["TestKept"]), "b/b_test.go": package_file("b", ["TestOld"])},
             {"b/b_test.go": package_file("b", ["TestOld", "TestNew"])},
             rows(row(RIG, OLD, 300)), rows(row(RIG, OLD, 300)), [cap_error(RIG, "TestOld")]),
            ("the row moved from a deleted rig whose compiled file declared the case at the base",
             rig_graph("a", rig=old_rig), rig_graph("c"),
             {"a/a_test.go": go_file(["TestKept", "TestOld"])}, {"c/c_test.go": package_file("c", ["TestNew"])},
             moved, rows(row(old_rig, OLD, 300)), []),
            ("the row moved from a deleted rig whose compiled file lacked the case at the base",
             rig_graph("a", rig=old_rig), rig_graph("c"),
             {"a/a_test.go": go_file(["TestKept"]), "c/c_test.go": package_file("c", ["TestOld"])},
             {"c/c_test.go": package_file("c", ["TestNew"])},
             moved, rows(row(old_rig, OLD, 300)), [cap_error(RIG, "TestNew")]),
        ):
            with self.subTest(name), TemporaryDirectory() as temp:
                root = Path(temp)
                base = commit_base(root, base_files)
                with_census(root)
                for path, text in head_files.items():
                    (root / path).parent.mkdir(parents=True, exist_ok=True)
                    (root / path).write_text(text)
                changes = {path: "M" if path in base_files else "A" for path in head_files}
                self.assertEqual(rig_check(graph, root, head, changes, base, before, base_graph), (want, [], []))

    def test_a_custom_rig_keeps_no_cap_for_a_case_that_only_a_file_its_build_does_not_compile_declares(self):
        # A go_test compiles its srcs: a test file beside them, or in its data, adds no case.
        graph = RuleGraph([
            rule(RIG, "sh_test", ["//r:rig.sh", "//r:go_sources"], srcs=["//r:rig.sh"], data=["//r:go_sources"]),
            rule("//r:go_sources", "go_srcs", ["//a:compilable_test"]),
            rule("//a:compilable_test", "go_test", ["//a:used_test.go", "//d:fixture_test.go"],
                 srcs=["//a:used_test.go"], data=["//d:fixture_test.go"]),
        ])
        retained = rows(row(RIG, OLD, 300))
        for name, base_files, head_text, want in (
            ("a test file beside the compiled one declared the case at the base",
             {"a/used_test.go": go_file(["TestKept"]), "a/unused_test.go": go_file(["TestOld"])},
             go_file(["TestKept", "TestOld"]), ([cap_error(RIG, "TestOld")], [], [])),
            ("the compiled test file declared the case at the base",
             {"a/used_test.go": go_file(["TestKept", "TestOld"])},
             go_file(["TestKept", "TestOld", "TestNew"]), ([], [], [])),
            ("only a test file in the data of the go_test declares the case",
             {"a/used_test.go": go_file(["TestKept"]), "d/fixture_test.go": package_file("d", ["TestOld"])},
             go_file(["TestKept", "TestNew"]), ([], [f"{RIG} go {OLD}: stale row: remove it"], [])),
        ):
            with self.subTest(name), TemporaryDirectory() as temp:
                root = Path(temp)
                base = commit_base(root, base_files)
                with_census(root)
                (root / "a/used_test.go").write_text(head_text)
                self.assertEqual(
                    rig_check(graph, root, retained, {"a/used_test.go": "M"}, base, retained, graph), want,
                )

    def test_a_custom_rig_whose_launcher_picks_its_cases_keeps_a_cap_and_says_why(self):
        # A launcher that picks cases by name could have left the case out at the change base, which no
        # file list shows, so the cap stays and one line says why.
        retained = rows(row(RIG, OLD, 300))
        picks = 'exec "$1" -test.run "$2"\n'
        for name, launcher, base_cases, want, shown in (
            ("the launcher picks cases", picks, ["TestKept", "TestOld"], [], 1),
            ("the launcher runs every case", 'exec "$1"\n', ["TestKept", "TestOld"], [], 0),
            ("the launcher picks cases, and no compiled file declared the case", picks, ["TestKept"],
             [cap_error(RIG, "TestOld")], 0),
        ):
            with self.subTest(name), TemporaryDirectory() as temp:
                root = Path(temp)
                base = commit_base(root, {"r/rig.sh": launcher, "a/a_test.go": go_file(base_cases)})
                with_census(root)
                (root / "a/a_test.go").write_text(go_file(["TestKept", "TestOld", "TestNew"]))
                problems, warnings, lines = rig_check(
                    rig_graph("a"), root, retained, {"a/a_test.go": "M"}, base, retained, rig_graph("a"),
                )
                self.assertEqual((problems, warnings, len(lines)), (want, [], shown), lines)
                if shown:
                    self.assertIn(f"{RIG} go {OLD} keeps its cap", lines[0])
                    self.assertIn("r/rig.sh can pick the cases it runs", lines[0])

    def test_a_change_to_a_custom_rigs_launcher_alone_selects_the_rig_for_the_case_check(self):
        graph, base_graph = rig_graph("a"), rig_graph("a")
        self.assertEqual(stale.changed_go_actions(graph, {RIG: {"TestOld"}}, {"r/rig.sh": "M"}), {RIG})
        with TemporaryDirectory() as temp:
            root, files = Path(temp) / "head", Path(temp) / "base"
            for side in (root, files):
                (side / "bazel/casecap").mkdir(parents=True)
                (side / "bazel/test-case-exceptions.tsv").write_text(HEADER_LINE + row(RIG, OLD, 300))
            (files / "bazel/casecap/graph.py").write_text("")
            with mock.patch.object(stale, "check_go") as check_go:
                case_graph.check(
                    graph, root, {RIG: 300}, "base", files, [], [], changes={"r/rig.sh": "M"}, base_graph=base_graph,
                )
        self.assertIsNotNone(check_go.call_args)
        self.assertEqual(check_go.call_args.args[4], {RIG})
        self.assertIs(check_go.call_args.kwargs["base_graph"], base_graph)

    def test_a_custom_rig_that_compiles_a_generated_go_file_may_run_any_case_of_its_rows(self):
        # No file list shows the cases of a generated file: the rig's row stays, one line says why, and
        # its cap is held to the base.
        def graph(*srcs):
            return RuleGraph([
                rule(RIG, "sh_test", ["//r:rig.sh", "//r:go_sources"], srcs=["//r:rig.sh"], data=["//r:go_sources"]),
                rule("//r:go_sources", "go_srcs", ["//a:compilable_test"]),
                rule("//a:compilable_test", "go_test", list(srcs), srcs=list(srcs)),
                rule("//a:generate", "genrule", [], outputs=["//a:generated_test.go"]),
            ])
        plain, generated = graph("//a:a_test.go"), graph("//a:a_test.go", "//a:generated_test.go")
        retained = rows(row(RIG, OLD, 300))
        for name, base_graph, want, shown in (
            ("the change adds the generated file, and no compiled file declared the case at the base",
             plain, [cap_error(RIG, "TestOld")], 1),
            ("the rig compiled the generated file at the base too", generated, [], 2),
        ):
            with self.subTest(name), TemporaryDirectory() as temp:
                root = Path(temp)
                base = commit_base(root, {
                    "a/a_test.go": go_file(["TestKept"]), "b/b_test.go": package_file("b", ["TestOld"]),
                })
                with_census(root)
                (root / "a/a_test.go").write_text(go_file(["TestKept", "TestNew"]))
                problems, warnings, lines = rig_check(
                    generated, root, retained, {"a/a_test.go": "M", "a/BUILD.bazel": "M"}, base, retained, base_graph,
                )
                self.assertEqual((problems, warnings, len(lines)), (want, [], shown), lines)
                self.assertIn("//a:generated_test.go", lines[0])

    def test_a_change_to_a_go_srcs_selects_a_custom_rig_but_not_a_test_with_a_census_that_reads_it_as_data(self):
        graph = RuleGraph([
            rule(A, "sh_test", ["//bazel/go:wrapper.sh", "//p:go_sources"],
                 srcs=["//bazel/go:wrapper.sh"], data=["//p:go_sources"]),
            rule(RIG, "sh_test", ["//r:rig.sh", "//p:go_sources"], srcs=["//r:rig.sh"], data=["//p:go_sources"]),
            rule("//p:go_sources", "go_srcs", ["//p:compilable_test"]),
            rule("//p:compilable_test", "go_test", ["//p:p_test.go"], srcs=["//p:p_test.go"]),
        ])
        self.assertEqual(
            stale.changed_go_actions(graph, {A: {"TestKept"}, RIG: {"TestOld"}}, {"p/p_test.go": "M"}), {RIG},
        )

    def test_a_case_that_only_a_data_file_declared_at_the_base_keeps_no_cap(self):
        # At the change base //a:test compiled a generated source, which the base commit lacks, and
        # read b/b_test.go as data. Only b/b_test.go declared TestReused, so no case of the target ran
        # under the row's cap. The change adds TestReused to a/a_test.go under that row.
        retained = rows(row(case='["TestKept"]', limit=300), row(case='["TestReused"]', limit=300))
        graph = wrapped(INNER, srcs=("//a:a_test.go", "//a:gen.go"), data=("//b:b_test.go",))
        with TemporaryDirectory() as temp:
            root = Path(temp)
            base = commit_base(root, {
                "a/a_test.go": go_file(["TestKept"]),
                "b/b_test.go": go_file(["TestReused"]).replace("package a", "package b"),
            })
            with_census(root)
            (root / "a/a_test.go").write_text(go_file(["TestKept", "TestReused"]))
            (root / "a/gen.go").write_text("package a\n")
            problems, warnings = [], []
            with mock.patch.object(
                stale.subprocess, "check_output",
                lambda argv, *, input, **kwargs: (
                    json.dumps({"Label": A, "Names": ["TestKept", "TestReused"]}) + "\n"
                ) * len(input.splitlines()),
            ):
                stale.check_go(
                    graph, root, retained, {"a/a_test.go": "M"}, {A}, {}, problems, warnings,
                    base=base, before=retained,
                )
        self.assertEqual(warnings, [])
        self.assertEqual(problems, [
            f'{A} go ["TestReused"]: no case at the change base for cap 300; use at most {stale.DEFAULT} seconds',
        ])

    def test_a_target_of_many_shards_reads_its_exported_test_file_once(self):
        exported = "b/" + "exported" * 25 + "_test.go"
        retained = rows(row(case='["TestKept"]', limit=300))
        first = f"{A}_shard_1"
        owners = {f"{A}_shard_{i}": A for i in range(1, 20_000)}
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
                    RuleGraph([test_rule(first)]), root, retained,
                    {exported: "M"}, {first}, owners, problems, warnings,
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

    def test_the_row_of_a_split_test_finds_its_parts_at_the_change_base(self):
        retained = rows(row())
        for base_tests, count in (
            ({A}, 0),
            ({A + "_shard_1", A + "_shard_2"}, 0),
            ({B + "_shard_1"}, 1),
        ):
            with self.subTest(base_tests=base_tests):
                problems = []
                compare(retained, retained, {A: 122}, problems, base_tests=base_tests)
                self.assertEqual(len(problems), count, problems)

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


if __name__ == "__main__":
    unittest.main()
