"""Millisecond graph-control fixtures; no Bazel process or real test runs."""

import contextlib
import hashlib
import io
import json
import re
import subprocess
import unittest
import zlib
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest import mock

from bazel_patterns import RuleGraph
from casecap import stale
from casecap.go_census import go_request
from casecap.graph import (
    HEADER,
    cap_inputs_changed,
    check,
    compare,
    declarations,
    read_rows,
    trusted_rows,
)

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
    """Write files below root and commit them as root's one commit, returning its id.

    The objects are written here, as git writes them, so no git process starts: the check under
    test reads them with git, and starting git several times per fixture was most of this test's
    time.
    """
    def put(kind, body):
        data = f"{kind} {len(body)}\0".encode() + body
        oid = hashlib.sha1(data).hexdigest()
        path = root / ".git/objects" / oid[:2] / oid[2:]
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(zlib.compress(data))
        return oid

    def tree(entries):
        body = b""
        # Git orders a tree's entries by name, a directory's name as if it ended in "/".
        for name in sorted(entries, key=lambda name: name + "/" if isinstance(entries[name], dict) else name):
            entry = entries[name]
            mode, oid = ("40000", tree(entry)) if isinstance(entry, dict) else ("100644", put("blob", entry))
            body += f"{mode} {name}\0".encode() + bytes.fromhex(oid)
        return put("tree", body)

    nested = {}
    for path, text in files.items():
        (root / path).parent.mkdir(parents=True, exist_ok=True)
        (root / path).write_text(text)
        *directories, name = path.split("/")
        node = nested
        for directory in directories:
            node = node.setdefault(directory, {})
        node[name] = text.encode()
    signature = "Fixture <fixture@example.invalid> 0 +0000"
    commit = put("commit", f"tree {tree(nested)}\nauthor {signature}\ncommitter {signature}\n\nbase\n".encode())
    (root / ".git/refs/heads").mkdir(parents=True, exist_ok=True)
    (root / ".git/refs/heads/main").write_text(commit + "\n")
    (root / ".git/HEAD").write_text("ref: refs/heads/main\n")
    return commit


def wrapped(label, srcs, *, shards=1, args=(), gotags=(), fragment=False):
    """A capped Go test as Bazel's query prints it: its public test and each shard run the case cap
    wrapper over one inner Go test, which compiles srcs. With fragment, each declares the target's
    cap fragment, as the go_test macro does."""
    inner = label + "_inner"
    data = [inner]
    env = []
    if fragment:
        package, _, target = label[2:].partition(":")
        cap = f"//bazel/casecap/fragments:{package}/{target}.tsv"
        data += ["//bazel/casecap:check", cap]
        env = [
            {"key": "LEGION_CASE_CAP_TARGET", "value": label},
            {"key": "LEGION_CASE_CAPS", "value": f"$(rlocationpath {cap})"},
        ]
    lines = [
        json.dumps({"type": "RULE", "rule": {
            "name": name,
            "ruleClass": "sh_test",
            "ruleInput": ["//bazel/go:wrapper.sh", *data],
            "attribute": [
                {"name": "srcs", "stringListValue": ["//bazel/go:wrapper.sh"]},
                {"name": "data", "stringListValue": data},
                {"name": "tags", "stringListValue": ["go-case-cap"]},
                {"name": "args", "stringListValue": [f"$(rootpath {inner})", *args]},
                {"name": "env", "stringDictValue": env},
            ],
        }})
        for name in (label, *(f"{label}_shard_{index}" for index in range(2, shards + 1)))
    ]
    lines.append(json.dumps({"type": "RULE", "rule": {
        "name": inner,
        "ruleClass": "go_test",
        "ruleInput": list(srcs),
        "attribute": [
            {"name": "srcs", "stringListValue": list(srcs)},
            {"name": "tags", "stringListValue": ["ci-inner", "manual"]},
            {"name": "gotags", "stringListValue": list(gotags)},
        ],
    }}))
    return lines


def case_ratchet(temp, base_files, head_files):
    """A head tree whose list gives //a:test's TestKept a cap of 300 seconds, with the target's
    fragment; the base commit it changes; and the base files the size ratchet stages."""
    text = HEADER + "\n" + row(case='["TestKept"]', limit=300)
    root, files = Path(temp) / "head", Path(temp) / "base"
    base = commit_base(root, {
        **base_files,
        "bazel/test-case-exceptions.tsv": text,
        "bazel/casecap/fragments/a/test.tsv": '["TestKept"]\t300\n',
    })
    for path, content in head_files.items():
        (root / path).parent.mkdir(parents=True, exist_ok=True)
        (root / path).write_text(content)
    for path, content in (("bazel/casecap/graph.py", ""), ("bazel/test-case-exceptions.tsv", text)):
        (files / path).parent.mkdir(parents=True, exist_ok=True)
        (files / path).write_text(content)
    return root, files, base


def go_file(*names, tag=None):
    constraint = f"//go:build {tag}\n\n" if tag else ""
    return constraint + "package a\n" + "".join(f"func {name}(t *testing.T) {{}}\n" for name in names)


def census(argv, *, input, cwd, **kwargs):
    """A stand-in for bazel/casecap/census: each request's top-level tests in its files below cwd,
    after its build tag and its -test.run and -test.skip."""
    answers = []
    for line in input.splitlines():
        req = json.loads(line)
        names = []
        for file in req["Files"]:
            text = (Path(cwd) / file).read_text()
            tag = re.match(r"//go:build (\w+)\n", text)
            if tag is None or tag[1] in req["Tags"]:
                names += re.findall(r"^func (Test\w*)\(", text, re.MULTILINE)
        answers.append(json.dumps([
            name for name in names
            if re.search(req["Run"], name) and not (req["Skip"] and re.search(req["Skip"], name))
        ]))
    return "".join(answer + "\n" for answer in answers)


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
        graph = RuleGraph(wrapped(A, ["//a:a_test.go"]))
        with TemporaryDirectory() as temp:
            root = Path(temp)
            base = commit_base(root, {"a/a_test.go": go_file(*removed, "TestKept")})
            for names, reuse, expected_warnings in (
                (["TestKept"], False, 18),
                (["TestKept", "TestReused"], True, 18),
                ([*removed, "TestKept"], False, 0),
            ):
                head = retained if reuse else {
                    key: entry for key, entry in retained.items()
                    if key[2] != '["TestReused"]'
                }
                (root / "a/a_test.go").write_text(go_file(*names))
                with (
                    self.subTest(names=names),
                    mock.patch.object(stale.subprocess, "check_output", side_effect=census),
                ):
                    problems, warnings = [], []
                    stale.check_go(
                        graph, root, head, {"a/a_test.go": "M"}, {A}, {}, problems, warnings,
                        base=base, before=retained, base_graph=graph,
                    )
                    self.assertEqual(len(warnings), expected_warnings, warnings)
                    self.assertEqual(len(problems), int(reuse), problems)
                    if problems:
                        self.assertIn("TestReused", problems[0])

    def test_a_capped_case_in_another_packages_test_file_is_found_at_the_base(self):
        retained = rows(row(case='["TestKept"]', limit=300))
        graph = RuleGraph(wrapped(A, ["//b:b_test.go"]))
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
                base = commit_base(root, {path: go_file(*names) for path, names in base_files.items()})
                (root / "b/b_test.go").write_text(go_file("TestKept"))
                problems, warnings = [], []
                with mock.patch.object(stale.subprocess, "check_output", side_effect=census):
                    stale.check_go(
                        graph, root, retained, {"b/b_test.go": "M"}, {A}, {}, problems, warnings,
                        base=base, before=retained, base_graph=graph,
                    )
                self.assertEqual(warnings, [])
                self.assertEqual(len(problems), want, problems)

    def test_a_target_of_many_shards_reads_its_exported_test_file_once(self):
        exported = "b/" + "exported" * 25 + "_test.go"
        retained = rows(row(case='["TestKept"]', limit=300))
        owners = {f"{A}_shard_{i}": A for i in range(2, 20_000)}
        with TemporaryDirectory() as temp:
            root = Path(temp)
            base = commit_base(root, {exported: go_file("TestKept")})
            problems, warnings = [], []
            with (
                mock.patch.object(stale, "go_census_request", return_value={"Label": A, "Files": [exported]}),
                mock.patch.object(
                    stale.subprocess, "check_output",
                    lambda argv, *, input, **kwargs: '["TestKept"]\n' * len(input.splitlines()),
                ),
                mock.patch.object(stale, "write_base_files", wraps=stale.write_base_files) as write,
            ):
                stale.check_go(
                    RuleGraph([test_rule(A)]), root, retained,
                    {exported: "M"}, {A}, owners, problems, warnings,
                    base=base, before=retained,
                    # Each of the base's shards names the file; git is asked for it once.
                    base_graph=RuleGraph(wrapped(A, ["//" + exported.replace("/", ":", 1)], shards=200)),
                )
        self.assertEqual((problems, warnings), ([], []))
        self.assertEqual([call.args[2] for call in write.call_args_list], [[exported]])

    def test_a_case_counts_at_the_base_only_in_a_file_the_base_target_compiled(self):
        # Each old file holds the same case at the base and the head; the base's rule graph alone
        # says whether the label compiled it (INFRA-9882's pair, and #13680's own case).
        retained = rows(row(case='["TestKept"]', limit=300))
        refused = f'{A} go ["TestKept"]: no case at the change base for cap 300; use at most 60 seconds'
        with TemporaryDirectory() as temp:
            root = Path(temp)
            base = commit_base(root, {
                "a/a_test.go": go_file("TestA"),
                "a/old_test.go": go_file("TestKept"),
                "b/old_test.go": go_file("TestKept"),
            })
            for name, old, base_rules, want in (
                ("not compiled, same package", "//a:old_test.go", wrapped(A, ["//a:a_test.go"]), refused),
                ("compiled, same package", "//a:old_test.go", wrapped(A, ["//a:a_test.go", "//a:old_test.go"]), None),
                ("not compiled, exported", "//b:old_test.go", wrapped(A, ["//a:a_test.go"]), refused),
                ("compiled, exported", "//b:old_test.go", wrapped(A, ["//a:a_test.go", "//b:old_test.go"]), None),
                (
                    "another target beside it compiled it",
                    "//a:old_test.go",
                    wrapped(A, ["//a:a_test.go"]) + wrapped("//a:other", ["//a:old_test.go"]),
                    refused,
                ),
            ):
                problems, warnings = [], []
                with (
                    self.subTest(name),
                    mock.patch.object(stale.subprocess, "check_output", side_effect=census),
                ):
                    stale.check_go(
                        RuleGraph(wrapped(A, ["//a:a_test.go", old])), root, retained, {"a/BUILD.bazel": "M"},
                        {A}, {}, problems, warnings, base=base, before=retained, base_graph=RuleGraph(base_rules),
                    )
                    self.assertEqual(warnings, [])
                    self.assertEqual(problems, [want] if want else [])

    def test_a_case_counts_at_the_base_only_where_the_base_target_ran_it(self):
        # The file and its case are the same at the base and the head; the base target's build tags
        # or -test.skip alone decide whether it ran there.
        retained = rows(row(case='["TestKept"]', limit=300))
        refused = f'{A} go ["TestKept"]: no case at the change base for cap 300; use at most 60 seconds'
        files = ["//a:a_test.go", "//a:farm_test.go"]
        with TemporaryDirectory() as temp:
            root = Path(temp)
            base = commit_base(root, {"a/a_test.go": go_file("TestA"), "a/farm_test.go": go_file("TestKept", tag="farm")})
            for name, base_rules, want in (
                ("the base target lacked the build tag", wrapped(A, files), refused),
                ("the base target skipped it", wrapped(A, files, gotags=["farm"], args=["-test.skip", "^TestKept$$"]), refused),
                ("the base target ran it", wrapped(A, files, gotags=["farm"]), None),
            ):
                problems, warnings = [], []
                with (
                    self.subTest(name),
                    mock.patch.object(stale.subprocess, "check_output", side_effect=census),
                ):
                    stale.check_go(
                        RuleGraph(wrapped(A, files, gotags=["farm"])), root, retained, {"a/BUILD.bazel": "M"},
                        {A}, {}, problems, warnings, base=base, before=retained, base_graph=RuleGraph(base_rules),
                    )
                    self.assertEqual(warnings, [])
                    self.assertEqual(problems, [want] if want else [])

    def test_a_target_that_another_packages_build_file_or_macro_changes_is_checked(self):
        # Neither change is in package a, so only the census request that differs from the base's
        # selects //a:test: its files, its build tags or its -test.skip.
        retained = rows(row(case='["TestKept"]', limit=300))
        refused = f'{A} go ["TestKept"]: no case at the change base for cap 300; use at most 60 seconds'
        exported = ["//a:a_test.go", "//b:old_test.go"]
        tagged = ["//a:a_test.go", "//a:farm_test.go"]
        with TemporaryDirectory() as temp:
            root = Path(temp)
            base = commit_base(root, {
                "a/a_test.go": go_file("TestA"),
                "b/old_test.go": go_file("TestKept"),
                "a/farm_test.go": go_file("TestKept", tag="farm"),
            })
            for name, head_rules, base_rules, want, censuses in (
                ("the base target did not compile its file", wrapped(A, exported), wrapped(A, exported[:1]), [refused], 2),
                ("the base target compiled it", wrapped(A, exported), wrapped(A, exported), [], 0),
                ("only its build tags changed", wrapped(A, tagged, gotags=["farm"]), wrapped(A, tagged), [refused], 2),
                (
                    "only its -test.skip changed",
                    wrapped(A, exported),
                    wrapped(A, exported, args=["-test.skip", "^TestKept$$"]),
                    [refused],
                    2,
                ),
            ):
                problems, warnings = [], []
                with (
                    self.subTest(name),
                    mock.patch.object(stale.subprocess, "check_output", side_effect=census) as run,
                ):
                    stale.check_go(
                        RuleGraph(head_rules), root, retained, {"b/BUILD.bazel": "M", "tools/macro.bzl": "M"},
                        set(), {}, problems, warnings, base=base, before=retained, base_graph=RuleGraph(base_rules),
                    )
                    self.assertEqual((problems, warnings), (want, []))
                    self.assertEqual(run.call_count, censuses)

    def test_a_moved_case_is_found_in_the_files_its_source_compiled_at_the_base(self):
        before = rows(row(B, '["TestKept"]', limit=300))
        head = rows(row(A, '["TestKept"]', limit=300, origin=f'[{json.dumps(B)},"go",["TestKept"]]'))
        rig = json.dumps({"type": "RULE", "rule": {
            "name": B, "ruleClass": "sh_test", "ruleInput": ["//b:rig.sh"],
            "attribute": [{"name": "srcs", "stringListValue": ["//b:rig.sh"]}],
        }})
        problem = f'{A} go ["TestKept"]: '
        refused = problem + "no case at the change base for cap 300; use at most 60 seconds"
        cases = (
            ("the source compiled it", wrapped(B, ["//b:one_test.go"]), None),
            (
                "a shard of the source compiled it",
                wrapped(B, ["//b:two_test.go"]) + wrapped(B + "_shard_2", ["//b:one_test.go"]),
                None,
            ),
            ("only another target compiled it", wrapped("//b:other", ["//b:one_test.go"]), refused),
            (
                "only the row's own target ran it at the base",
                wrapped(B, ["//b:two_test.go"]) + wrapped(A, ["//a:a_test.go"]),
                refused,
            ),
            (
                "no base rule graph",
                None,
                problem + "comparison UNKNOWN: no rule graph at the change base names its Go test files",
            ),
            (
                "the source ran no static census",
                [rig],
                problem + f"comparison UNKNOWN: {B} has no static Go census at the change base",
            ),
            (
                "the source compiled a generated file",
                wrapped(B, ["//b:one_test.go", "//b:generated_test.go"]),
                problem + f"comparison UNKNOWN: {B} compiled b/generated_test.go, which is not a file at the change base",
            ),
        )
        with TemporaryDirectory() as temp:
            root = Path(temp)
            base = commit_base(root, {
                "a/a_test.go": go_file("TestKept"),
                "b/one_test.go": go_file("TestKept"),
                "b/two_test.go": go_file("TestOther"),
            })
            for name, base_rules, want in cases:
                problems, warnings = [], []
                with (
                    self.subTest(name),
                    mock.patch.object(stale.subprocess, "check_output", side_effect=census),
                ):
                    stale.check_go(
                        RuleGraph(wrapped(A, ["//a:a_test.go"])), root, head, {"a/a_test.go": "M"}, {A}, {},
                        problems, warnings, base=base, before=before,
                        base_graph=None if base_rules is None else RuleGraph(base_rules),
                    )
                    self.assertEqual(warnings, [])
                    self.assertEqual(problems, [want] if want else [])

    def test_a_census_that_fails_at_the_base_is_unknown_and_names_its_reason(self):
        retained = rows(row(case='["TestKept"]', limit=300))
        graph = RuleGraph(wrapped(A, ["//a:a_test.go"]))
        with TemporaryDirectory() as temp:
            root = Path(temp)
            base = commit_base(root, {"a/a_test.go": go_file("TestKept")})

            def failing_at_the_base(argv, *, input, cwd, **kwargs):
                if Path(cwd) == root:
                    return census(argv, input=input, cwd=cwd)
                # The census names its reason on stderr, which the caller sees only if it took it.
                reason = "//a:test: ambiguous Go case TestKept" if kwargs.get("stderr") == subprocess.PIPE else None
                raise subprocess.CalledProcessError(1, argv, "", reason)

            problems, warnings = [], []
            with mock.patch.object(stale.subprocess, "check_output", side_effect=failing_at_the_base):
                stale.check_go(
                    graph, root, retained, {"a/a_test.go": "M"}, {A}, {}, problems, warnings,
                    base=base, before=retained, base_graph=graph,
                )
        self.assertEqual(warnings, [])
        unknown = (
            f'{A} go ["TestKept"]: comparison UNKNOWN: no census of the change base: '
            "the case census exited 1: //a:test: ambiguous Go case TestKept"
        )
        self.assertEqual(problems, [unknown])

    def test_a_malformed_answer_from_git_is_unknown_not_a_crash(self):
        retained = rows(row(case='["TestKept"]', limit=300))
        graph = RuleGraph(wrapped(A, ["//a:a_test.go"]))
        malformed = subprocess.CompletedProcess([], 0, b"\n", b"")
        with TemporaryDirectory() as temp:
            root = Path(temp)
            base = commit_base(root, {"a/a_test.go": go_file("TestKept")})
            problems, warnings = [], []
            with (
                mock.patch.object(stale.subprocess, "check_output", side_effect=census),
                mock.patch.object(stale.subprocess, "run", return_value=malformed),
            ):
                stale.check_go(
                    graph, root, retained, {"a/a_test.go": "M"}, {A}, {}, problems, warnings,
                    base=base, before=retained, base_graph=graph,
                )
        self.assertEqual(warnings, [])
        self.assertEqual(len(problems), 1, problems)
        self.assertTrue(problems[0].startswith(
            f'{A} go ["TestKept"]: comparison UNKNOWN: no census of the change base: '
            f"cannot parse git cat-file's answer for the change base {base}:"
        ), problems)

    def test_an_unreadable_change_base_is_unknown_not_a_refusal(self):
        retained = rows(row(case='["TestKept"]', limit=300))
        graph = RuleGraph(wrapped(A, ["//a:a_test.go"]))
        with TemporaryDirectory() as temp:
            root = Path(temp)
            commit_base(root, {"a/a_test.go": go_file("TestKept")})
            problems, warnings = [], []
            with mock.patch.object(stale.subprocess, "check_output", side_effect=census):
                stale.check_go(
                    graph, root, retained, {"a/a_test.go": "M"}, {A}, {}, problems, warnings,
                    base="0" * 40, before=retained, base_graph=graph,
                )
        self.assertEqual(warnings, [])
        unknown = (
            f'{A} go ["TestKept"]: comparison UNKNOWN: no census of the change base: '
            f"the change base {'0' * 40} is not a commit in this repository"
        )
        self.assertEqual(problems, [unknown])

    def test_the_case_ratchet_hands_its_base_rule_graph_to_the_go_check(self):
        graph = RuleGraph(wrapped(A, ["//a:a_test.go"]))
        problem = f'{A} go ["TestKept"]: '
        with TemporaryDirectory() as temp:
            root, files, base = case_ratchet(
                temp, {"a/a_test.go": go_file("TestA")}, {"a/a_test.go": go_file("TestA", "TestKept")},
            )
            for name, base_graph, want in (
                ("with the base graph", graph, problem + "no case at the change base for cap 300; use at most 60 seconds"),
                ("without it", None, problem + "comparison UNKNOWN: no rule graph at the change base names its Go test files"),
            ):
                problems, warnings = [], []
                with (
                    self.subTest(name),
                    mock.patch.object(stale.subprocess, "check_output", side_effect=census),
                    contextlib.redirect_stdout(io.StringIO()),
                ):
                    check(
                        graph, root, {A: 300}, base, files, problems, warnings,
                        changes={"a/a_test.go": "M"}, base_graph=base_graph,
                    )
                    self.assertEqual((problems, warnings), ([want], []))

    def test_the_case_ratchet_checks_a_target_when_only_another_packages_build_file_changes(self):
        # A BUILD file is a cap input, so the case ratchet runs the Go check though no Go action of
        # the changed package holds a row; the check then finds //a:test by its census request.
        refused = f'{A} go ["TestKept"]: no case at the change base for cap 300; use at most 60 seconds'
        head = RuleGraph(wrapped(A, ["//a:a_test.go", "//b:old_test.go"], fragment=True))
        with TemporaryDirectory() as temp:
            root, files, base = case_ratchet(
                temp, {"a/a_test.go": go_file("TestA"), "b/old_test.go": go_file("TestKept")}, {},
            )
            for name, base_srcs, want in (
                ("the base target did not compile b's file", ["//a:a_test.go"], [refused]),
                ("the base target compiled it", ["//a:a_test.go", "//b:old_test.go"], []),
            ):
                problems, warnings = [], []
                with (
                    self.subTest(name),
                    mock.patch.object(stale.subprocess, "check_output", side_effect=census),
                    contextlib.redirect_stdout(io.StringIO()),
                ):
                    check(
                        head, root, {A: 300}, base, files, problems, warnings,
                        changes={"b/BUILD.bazel": "M"}, base_graph=RuleGraph(wrapped(A, base_srcs, fragment=True)),
                    )
                    self.assertEqual((problems, warnings), (want, []))

    def test_a_case_added_to_a_compiled_go_file_that_is_no_test_file_is_checked(self):
        # helper.go is in //a:test's srcs at both commits; a modified .go file is no cap input.
        refused = f'{A} go ["TestKept"]: no case at the change base for cap 300; use at most 60 seconds'
        graph = RuleGraph(wrapped(A, ["//a:a_test.go", "//a:helper.go"]))
        for name, base_helper, changes, want, censuses in (
            ("the head adds the case to helper.go", go_file(), {"a/helper.go": "M"}, [refused], 2),
            ("helper.go held the case at the base", go_file("TestKept"), {"a/helper.go": "M"}, [], 2),
            ("only a Go file the target does not compile changes", go_file(), {"a/other.go": "M"}, [], 0),
        ):
            with TemporaryDirectory() as temp:
                root, files, base = case_ratchet(
                    temp,
                    {"a/a_test.go": go_file("TestA"), "a/helper.go": base_helper, "a/other.go": go_file()},
                    {"a/helper.go": go_file("TestKept")},
                )
                problems, warnings = [], []
                with (
                    self.subTest(name),
                    mock.patch.object(stale.subprocess, "check_output", side_effect=census) as run,
                    contextlib.redirect_stdout(io.StringIO()),
                ):
                    check(
                        graph, root, {A: 300}, base, files, problems, warnings,
                        changes=changes, base_graph=graph,
                    )
                    self.assertEqual((problems, warnings), (want, []))
                    self.assertEqual(run.call_count, censuses)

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
        def wrapped(run_arg, skip_arg=None):
            args = ["-test.run", run_arg]
            if skip_arg is not None:
                args.extend(["-test.skip", skip_arg])
            inner = json.dumps({
                "type": "RULE",
                "rule": {
                    "name": "//a:test_inner",
                    "ruleClass": "go_test",
                    "ruleInput": ["//a:a_test.go"],
                    "attribute": [
                        {"name": "srcs", "stringListValue": ["//a:a_test.go"]},
                        {"name": "tags", "stringListValue": ["ci-inner", "manual"]},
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
                        {"name": "args", "stringListValue": ["$(rootpath :test_inner)", *args]},
                    ],
                },
            })
            return RuleGraph([outer, inner])

        graph = wrapped(
            r"'^TestA$$/^a_rerun'\''s_STEP\.INFO$$'",
            r"'^TestB$$/^#note$$'",
        )
        req = go_request(graph, A, [A, "//a:test_inner"], "amd64")
        self.assertEqual(req["Run"], r"^TestA$/^a_rerun's_STEP\.INFO$")
        self.assertEqual(req["Skip"], r"^TestB$/^#note$")

        bad_graph = wrapped("'^TestA")
        with self.assertRaisesRegex(ValueError, rf"{re.escape(A)}: Bazel cannot tokenize its args:"):
            go_request(bad_graph, A, [A, "//a:test_inner"], "amd64")

        problems, warnings = [], []
        stale.check_go(
            bad_graph, Path("."), rows(row()), {"a/a_test.go": "M"}, {A}, {}, problems, warnings,
        )
        self.assertEqual(warnings, [])
        self.assertEqual(len(problems), 1, problems)
        self.assertIn(f"{A}: Bazel cannot tokenize its args:", problems[0])


if __name__ == "__main__":
    unittest.main()
