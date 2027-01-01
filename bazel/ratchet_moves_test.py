"""Exercise bazel/ratchet_moves.py without starting Bazel or Go: check_splits, split_report, the Go case census
and the report's command line."""

import contextlib
import io
import json
import os
import re
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import ratchet_moves
from bazel_patterns import RuleGraph
from size_ratchet import public_tests

BASE, HEAD = "a" * 40, "b" * 40
FAMILY = "//pkg:family_test"
FAMILY_PARTS = (FAMILY, FAMILY + "_shard_2", FAMILY + "_shard_3")
READS, WRITES, DEFAULT_BUDGET = "//reads:reads_test", "//writes:writes_test", "//small:small_test"
BASE_CASES = {FAMILY: ["TestA", "TestB"], FAMILY_PARTS[1]: ["TestC", "TestD"], FAMILY_PARTS[2]: ["TestE", "TestF", "TestG"]}
SPLIT_CASES = {FAMILY: ["TestA", "TestB"], FAMILY_PARTS[1]: ["TestC", "TestD"], READS: ["TestE"], WRITES: ["TestF"],
               DEFAULT_BUDGET: ["TestG"]}
MOVES = {(READS, FAMILY_PARTS[2]), (WRITES, FAMILY_PARTS[2])}
HEAD_TESTS = (FAMILY, FAMILY_PARTS[1], READS, WRITES, DEFAULT_BUDGET)
SPLIT_HEAD = [
    f"the family of {FAMILY}:",
    f"  {FAMILY_PARTS[2]} moved to {READS} and {WRITES}",
    f"  members at the change base: {FAMILY}, {FAMILY_PARTS[1]} and {FAMILY_PARTS[2]}",
]
TARGETS = f"  targets at the head: {FAMILY}, {FAMILY_PARTS[1]}, {READS}, {DEFAULT_BUDGET} and {WRITES}"


def git(*args):
    return subprocess.check_output(
        ["git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", *args], text=True,
    ).strip()


def rule(label, kind="sh_test", inputs=None):
    found = {"name": label, "ruleClass": kind, "attribute": [{"name": "tags", "stringListValue": []}]}
    if inputs is not None:
        found["ruleInput"] = inputs
    return json.dumps({"type": "RULE", "rule": found})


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


class Cases:
    """split_report's reader in a fixture. base and head give the cases each target runs at the change base and at
    the head: one list for every mode, a list for each architecture, or the reason the census cannot list it; a
    target that they do not hold runs no Go test binary. groups names the family of the Go test binary that a target
    runs, by label or by (side, label), or an error to raise; by default a target's family is its label without
    _shard_<n>. packages names a target's Go package the same way; by default it is its Bazel package. configured
    holds the targets that the tags of each configuration build, by label or by (side, label). edited holds the
    tests whose Go sources or requests the change edits, or an error to raise."""

    def __init__(self, base, head, *, groups=None, edited=(), packages=None, configured=()):
        self.found, self.groups, self.edited = {"base": base, "head": head}, groups or {}, edited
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
        lists = {}
        for label in labels:
            cases = self.found[side].get(label)
            if isinstance(cases, list):
                cases = dict.fromkeys(ratchet_moves.MODES, cases)
            if isinstance(cases, dict):
                cases = {mode if isinstance(mode, tuple) else (mode, ""): list(names) for mode, names in cases.items()}
            lists[label] = cases
        return lists


class CheckSplitsTest(unittest.TestCase):
    """The gate: several new rows may name one source, where the head holds no rule of it or of an alias of it."""

    SOURCE, ONE, TWO = "//old:old_test", "//one:one_test", "//two:two_test"

    def check(self, base_rules=(), head_rules=(), moves=None, base_tests=None):
        return ratchet_moves.check_splits(
            {self.ONE: self.SOURCE, self.TWO: self.SOURCE} if moves is None else moves,
            {self.SOURCE} if base_tests is None else base_tests, {self.ONE, self.TWO, *head_rules},
            RuleGraph([rule(self.SOURCE), *base_rules]), "L",
        )

    def test_several_rows_may_name_a_source_that_the_head_holds_no_rule_of(self):
        found = self.check()
        self.assertEqual((found.problems, found.sources, found.rows), ([], {self.SOURCE}, {self.ONE, self.TWO}))

    def test_a_source_that_one_row_names_or_that_is_no_test_of_the_change_base_is_the_ledgers(self):
        for name, moves, base_tests in (
            ("one row", {self.ONE: self.SOURCE}, None),
            ("no test of the change base", None, set()),
        ):
            with self.subTest(name=name):
                found = self.check(head_rules={self.SOURCE}, moves=moves, base_tests=base_tests)
                self.assertEqual((found.problems, found.sources, found.rows), ([], set(), set()))

    def test_a_source_that_the_head_keeps_or_keeps_an_alias_of_is_no_split(self):
        kept = "//keep:alias_of_old"
        refused = f"L: {self.SOURCE}, the from of {self.ONE} and {self.TWO}, is no source of a split while the head keeps"
        tail = "as a rule; a split's source is gone from the head, with each alias of it"
        for name, base_rules, head_rules, problem in (
            ("the source itself", (), {self.SOURCE}, f"{refused} {self.SOURCE} {tail}"),
            ("an alias of one branch of a select()", (rule(kept, "alias", ["//x:x_test", self.SOURCE]), rule("//x:x_test")),
             {kept}, f"{refused} {kept}, an alias of it at the change base, {tail}"),
            ("an alias of it at the change base", (rule(kept, "alias", [self.SOURCE]),), {kept},
             f"{refused} {kept}, an alias of it at the change base, {tail}"),
            ("an alias of that alias", (rule(kept, "alias", ["//mid:mid"]), rule("//mid:mid", "alias", [self.SOURCE])),
             {kept}, f"{refused} {kept}, an alias of it at the change base, {tail}"),
            ("an alias of another test", (rule(kept, "alias", ["//x:x_test"]), rule("//x:x_test")), {kept}, None),
            ("an alias of it that the change removes", (rule(kept, "alias", [self.SOURCE]),), set(), None),
        ):
            with self.subTest(name=name):
                found = self.check(base_rules, head_rules)
                self.assertEqual(found.problems, [problem] if problem else [])
                self.assertEqual(found.sources, set() if problem else {self.SOURCE})

    def test_aliases_the_check_cannot_read_make_each_split_unknown(self):
        unknown = (f"L: {self.SOURCE}, the from of {self.ONE} and {self.TWO}, is UNKNOWN as the source of a split, so "
                   "the split is refused: the aliases of the change base cannot be read: ")
        nothing = ("the alias //k:k names //gone:gone_test among its inputs, which is no rule of the graph, no file that "
                   "one makes, and no file that the change base holds")

        def given(inputs):
            """A graph whose alias //k:k holds inputs, which a graph read from a query never holds."""
            graph = RuleGraph([rule(self.SOURCE), rule("//k:k", "alias", ["//x:x"])])
            graph.dependencies["//k:k"] = inputs
            return graph

        def unreadable(path):
            raise ValueError(f"git ls-tree cannot read the tree of {BASE}: fatal: bad object")

        def formless(each):
            shown = ratchet_moves.shown_answer(json.dumps(each))
            return f"the alias //k:k names {shown} among its inputs, which is no label of the form that the check reads"

        def held(path):
            return True

        for name, graph, holds, reason in (
            ("no rule graph", None, None, "no rule graph of the change base"),
            ("inputs that are no list", given(self.SOURCE), None,
             f"the alias //k:k gives its inputs as '\"{self.SOURCE}\"', which is no list of labels that names its "
             "actual"),
            ("no input", RuleGraph([rule(self.SOURCE), rule("//k:k", "alias", [])]), None,
             "the alias //k:k gives its inputs as '[]', which is no list of labels that names its actual"),
            ("no ruleInput", RuleGraph([rule(self.SOURCE), rule("//k:k", "alias")]), None,
             "the alias //k:k gives its inputs as '[]', which is no list of labels that names its actual"),
            ("an input that is no string", given([7]), None, formless(7)),
            ("a blank input", given([""]), None, formless("")),
            ("a relative label", given([":old_test"]), None, formless(":old_test")),
            ("a label with no name", given(["//old:"]), None, formless("//old:")),
            ("a label with a .. part", given(["//old/..:old_test"]), None, formless("//old/..:old_test")),
            ("a backslash, which Bazel refuses, beside a file of that name", given(["//pkg:bad\\name"]), held,
             formless("//pkg:bad\\name")),
            ("a tab", given(["//pkg:bad\tname"]), held, formless("//pkg:bad\tname")),
            ("a space, which Bazel allows", given(["//pkg:bad name"]), held, formless("//pkg:bad name")),
            ("a percent sign, which Bazel allows", given(["//pkg:bad%2Fname"]), held, formless("//pkg:bad%2Fname")),
            ("a letter outside ASCII", given(["//pkg:caf\u00e9"]), held, formless("//pkg:caf\u00e9")),
            ("a space in the repository", given(["@bad repo//:x"]), held, formless("@bad repo//:x")),
            ("a label of no target, and no reader of the change base's tree",
             RuleGraph([rule(self.SOURCE), rule("//k:k", "alias", ["//gone:gone_test"])]), None, nothing),
            ("a label of no target, which the change base's tree does not hold",
             RuleGraph([rule(self.SOURCE), rule("//k:k", "alias", ["//gone:gone_test"])]), lambda path: False, nothing),
            ("a change base's tree that git cannot read",
             RuleGraph([rule(self.SOURCE), rule("//k:k", "alias", ["//gone:gone_test"])]), unreadable,
             f"git ls-tree cannot read the tree of {BASE}: fatal: bad object"),
        ):
            with self.subTest(name=name):
                found = ratchet_moves.check_splits({self.ONE: self.SOURCE, self.TWO: self.SOURCE}, {self.SOURCE},
                                                   {self.ONE, self.TWO}, graph, "L", holds)
                self.assertEqual((found.problems, found.sources), ([unknown + reason], set()))
                one = ratchet_moves.check_splits({self.ONE: self.SOURCE}, {self.SOURCE}, {self.ONE}, graph, "L", holds)
                self.assertEqual(one.problems, [])

    def test_aliases_of_files_of_other_repositories_and_of_select_keys_are_no_aliases_of_the_source(self):
        """The shapes of the repository's aliases, kept at the head: bazel/tools/defs.bzl's linux_tool (a select() of
        two other repositories' files, keyed by @rules_go platforms, //conditions:default among them),
        bazel/clickhouse's (keyed by @platforms CPUs), a canonical @@ label, an alias of a rule of this repository,
        one keyed by a config_setting of this repository, one of a file that a rule makes, which the check reads from
        the graph and not from the change base's tree, and one of a file that the change base holds. None of them
        names the source, so the split stands; an alias of the source written @@// still names it."""
        held = {"README.md"}
        made = {"type": "RULE", "rule": {"name": "//gen:make", "ruleClass": "genrule", "ruleOutput": ["//gen:made.txt"]}}
        shapes = (
            rule("//bazel/tools:jq", "alias", ["@jq_linux_amd64//:jq", "@jq_linux_arm64//:jq",
                                                "@rules_go//go/platform:linux_amd64", "@rules_go//go/platform:linux_arm64",
                                                "//conditions:default"]),
            rule("//bazel/clickhouse:clickhouse", "alias", [
                "@clickhouse_linux_arm64//:usr/bin/clickhouse", "@clickhouse_linux_amd64//:usr/bin/clickhouse",
                "@platforms//cpu:aarch64", "@platforms//cpu:x86_64"]),
            rule("//bazel/tools:nats_server_2_15_4", "alias", ["@@gazelle++go_deps+com_github_nats_io_nats_server_v2//:v2"]),
            rule("//packages/daemon/internal/api:rig_binary", "alias", ["//packages/daemon/internal/api:api_test_inner"]),
            rule("//packages/daemon/internal/api:api_test_inner", "go_test_binary"),
            rule("//k:selected", "alias", ["//cfg:linux", "@ext//:x"]),
            rule("//cfg:linux", "config_setting"),
            json.dumps(made),
            rule("//gen:made", "alias", ["//gen:made.txt"]),
            rule("//:readme", "alias", ["//:README.md"]),
        )
        kept = {"//bazel/tools:jq", "//bazel/clickhouse:clickhouse", "//bazel/tools:nats_server_2_15_4",
                "//packages/daemon/internal/api:rig_binary", "//k:selected", "//gen:made", "//:readme"}
        asked = []

        def holds(path):
            asked.append(path)
            return path in held

        found = ratchet_moves.check_splits({self.ONE: self.SOURCE, self.TWO: self.SOURCE}, {self.SOURCE},
                                           {self.ONE, self.TWO, *kept}, RuleGraph([rule(self.SOURCE), *shapes]), "L",
                                           holds)
        self.assertEqual((found.problems, found.sources, asked), ([], {self.SOURCE}, ["README.md"]))
        back = rule("//k:back", "alias", [f"@@{self.SOURCE}"])
        found = ratchet_moves.check_splits({self.ONE: self.SOURCE, self.TWO: self.SOURCE}, {self.SOURCE},
                                           {self.ONE, self.TWO, *kept, "//k:back"},
                                           RuleGraph([rule(self.SOURCE), *shapes, back]), "L", holds)
        self.assertEqual(found.problems, [
            f"L: {self.SOURCE}, the from of {self.ONE} and {self.TWO}, is no source of a split while the head keeps "
            "//k:back, an alias of it at the change base, as a rule; a split's source is gone from the head, with each "
            "alias of it"])
        held.clear()
        found = ratchet_moves.check_splits({self.ONE: self.SOURCE, self.TWO: self.SOURCE}, {self.SOURCE},
                                           {self.ONE, self.TWO, *kept}, RuleGraph([rule(self.SOURCE), *shapes]), "L",
                                           holds)
        self.assertEqual(found.problems, [
            f"L: {self.SOURCE}, the from of {self.ONE} and {self.TWO}, is UNKNOWN as the source of a split, so the split "
            "is refused: the aliases of the change base cannot be read: the alias //:readme names //:README.md among "
            "its inputs, which is no rule of the graph, no file that one makes, and no file that the change base holds"])


class RuleGraphShapeTest(unittest.TestCase):
    """A rule graph of records of another shape is refused where it is read, so the gate and the inventory print
    UNKNOWN for it."""

    BAD = ("[]", '{"type": "RULE", "rule": []}', '{"type": "RULE", "rule": {"name": "//a:a"}}',
           '{"type": "RULE", "rule": {"name": "//a:a", "ruleClass": "alias", "ruleInput": "//a:b"}}',
           '{"type": "RULE", "rule": {"name": "//a:a", "ruleClass": "alias", "ruleInput": [7]}}',
           '{"type": "RULE", "rule": {"name": "//a:a", "ruleClass": "sh_test", "attribute": [{"stringValue": "x"}]}}',
           '{"type": "RULE", "rule": {"name": "//a:a", "ruleClass": "genrule", "ruleOutput": [7]}}')
    LIST = "list of entries that each hold a string key and a string value"
    PAYLOADS = (
        ({"name": "tags", "stringListValue": 7},
         "its attribute tags gives stringListValue as 7, which is no list of strings"),
        ({"name": "tags", "stringListValue": ["manual", 7]}, 'gives stringListValue as ["manual", 7], which is no list of'),
        ({"name": "size", "stringValue": 7}, "its attribute size gives stringValue as 7, which is no string"),
        ({"name": "size", "stringValue": None}, "gives stringValue as null, which is no string"),
        ({"name": "shard_count", "intValue": "3"}, 'gives intValue as "3", which is no integer'),
        ({"name": "shard_count", "intValue": True}, "gives intValue as true, which is no integer"),
        ({"name": "shard_count", "intValue": 3.0}, "gives intValue as 3.0, which is no integer"),
        ({"name": "local", "booleanValue": "false"}, 'gives booleanValue as "false", which is no boolean'),
        ({"name": "timeout", "explicitlySpecified": 1}, "gives explicitlySpecified as 1, which is no boolean"),
        ({"name": "data", "nodep": "no"}, 'gives nodep as "no", which is no boolean'),
        ({"name": "data", "type": 7}, "gives type as 7, which is no string"),
        ({"name": "data", "sourceAspectName": []}, "gives sourceAspectName as [], which is no string"),
        ({"name": "data", "selectorList": []}, "gives selectorList as [], which is no object"),
        ({"name": "env", "stringDictValue": {"key": "A", "value": "B"}}, f"gives stringDictValue as {{\"key\": \"A\", "
         f"\"value\": \"B\"}}, which is no {LIST}"),
        ({"name": "env", "stringDictValue": [{"key": "A"}]}, f"which is no {LIST}"),
        ({"name": "env", "stringDictValue": [{"key": 1, "value": "B"}]}, f"which is no {LIST}"),
        ({"name": "env", "stringDictValue": [{"key": "A", "value": 2}]}, f"which is no {LIST}"),
        ({"name": "env", "stringDictValue": ["A=B"]}, f"which is no {LIST}"),
        ({"name": "x_defs", "labelKeyedStringDictValue": [{"value": "c"}]}, f"labelKeyedStringDictValue as "
         f"[{{\"value\": \"c\"}}], which is no {LIST}"),
    )
    GOOD = (
        {"name": "tags", "type": "STRING_LIST", "stringListValue": ["manual"], "explicitlySpecified": True,
         "nodep": False},
        {"name": "shard_count", "type": "INTEGER", "intValue": 0},
        {"name": "local", "type": "BOOLEAN", "booleanValue": False, "intValue": 0, "stringValue": "false"},
        {"name": "env", "type": "STRING_DICT", "stringDictValue": [{"key": "A", "value": ""}]},
        {"name": "x_defs", "type": "LABEL_KEYED_STRING_DICT", "labelKeyedStringDictValue": [{"key": "//a:b", "value": "c"}]},
        {"name": "data", "type": "SELECTOR_LIST", "selectorList": {"type": "LABEL_LIST", "elements": []}},
        {"name": "size", "type": "STRING", "stringValue": "small", "sourceAspectName": "x"},
    )

    @staticmethod
    def attributed(*attributes):
        return json.dumps({"type": "RULE", "rule": {"name": "//a:a", "ruleClass": "sh_test", "attribute": attributes}})

    def test_a_record_of_another_shape_is_refused_as_a_value_error(self):
        RuleGraph([rule("//a:a_test"), '{"type": "SOURCE_FILE", "sourceFile": {}}'])
        for line in self.BAD:
            with self.subTest(line=line), self.assertRaisesRegex(ValueError, "which is no record of a query's answer"):
                RuleGraph([rule("//a:a_test"), line])

    def test_each_attribute_payload_that_a_reader_reads_is_of_its_type(self):
        graph = RuleGraph([rule("//a:a_test"), self.attributed(*self.GOOD)])
        self.assertEqual(graph.values("//a:a", "tags"), ("manual",))
        for attribute, reason in self.PAYLOADS:
            with self.subTest(attribute=attribute), self.assertRaises(ValueError) as refused:
                RuleGraph([rule("//a:a_test"), self.attributed(*self.GOOD, attribute)])
            self.assertIn("which is no record of a query's answer: ", str(refused.exception))
            self.assertIn(reason, str(refused.exception))

    def test_a_string_that_is_no_unicode_text_or_a_label_that_bazel_refuses_is_refused(self):
        """Bazel prints no label that holds a backslash or a control character, and no string that UTF-8 cannot write,
        escaped or not. A letter outside ASCII, a % sign and a pair of surrogate escapes, which it can print, are read."""
        def record(name="//a:a", inputs=(), srcs=()):
            return json.dumps({"type": "RULE", "rule": {"name": name, "ruleClass": "sh_test", "ruleInput": list(inputs),
                                                        "attribute": [{"name": "srcs", "stringListValue": list(srcs)}]}})

        graph = RuleGraph([record("//a:caf\u00e9", ["//a:%7Bid%7D.json"], ["\ud83d\ude00"])])
        self.assertEqual(graph.values("//a:caf\u00e9", "srcs"), ("\U0001f600",))
        bad = "it names {}, which holds a character that Bazel refuses in a label"
        for line, reason in (
            (record(inputs=["//pkg:bad\\name"]), bad.format(json.dumps("//pkg:bad\\name"))),
            (record(inputs=["//pkg:bad\x7fname"]), bad.format(json.dumps("//pkg:bad\x7fname"))),
            (record(name="//a:a\x07"), bad.format(json.dumps("//a:a\x07"))),
            (json.dumps({"type": "RULE", "rule": {"name": "//a:a", "ruleClass": "genrule", "ruleOutput": ["//a:\nb"]}}),
             bad.format(json.dumps("//a:\nb"))),
            (record(srcs=["\ud800"]), "it holds a string that is no Unicode text"),
            (record(srcs=["\udc80\ud800"]), "it holds a string that is no Unicode text"),
            ('{"type": "RULE", "rule": {"name": "//a:\udc80", "ruleClass": "sh_test"}}',
             "it holds a string that is no Unicode text"),
        ):
            with self.subTest(line=ascii(line)), self.assertRaises(ValueError) as refused:
                RuleGraph([rule("//a:a_test"), line])
            self.assertIn(f"which is no record of a query's answer: {reason}", str(refused.exception))

    INVENTORY_FILES = ("test-inventory.sh", "bazel_patterns.py", "ratchet_moves.py", "size_ratchet.py", "slow_tests.py",
                       "casecap/bun_timeouts.py", "casecap/go_census.py", "casecap/graph.py", "casecap/stale.py",
                       "go/go_build_tags.py", "go/go_name_lists.py")

    @classmethod
    def inventory_tree(cls, top):
        """A git repository at top that holds bazel/test-inventory.sh and the files that it reads, copied from the test's
        own runfiles, so one missing from its data fails."""
        here = Path(ratchet_moves.__file__).parent
        for each in cls.INVENTORY_FILES:
            (Path(top) / "bazel" / each).parent.mkdir(parents=True, exist_ok=True)
            (Path(top) / "bazel" / each).write_bytes((here / each).read_bytes())
        git("-C", top, "init", "-q")

    def test_the_inventory_prints_unknown_for_a_saved_graph_that_it_cannot_read(self):
        """bazel/test-inventory.sh run on saved graphs that it cannot read: a record that is no object, tags of 7, a srcs
        label that is no Unicode text, an alias input with a backslash, and JSON nested past Python's recursion limit,
        which raises no ValueError. Each gives no traceback, an UNKNOWN, exit 1."""
        sevens = json.dumps({"type": "RULE", "rule": {"name": "//a:a_test", "ruleClass": "sh_test", "attribute": [
            {"name": "tags", "stringListValue": 7}]}})
        surrogate = json.dumps({"type": "RULE", "rule": {"name": "//a:c_test", "ruleClass": "sh_test", "attribute": [
            {"name": "srcs", "stringListValue": ["\ud800"]}]}})
        bad_label = "//pkg:bad\\name"
        answer = "which is no record of a query's answer: "
        for name, text, reason in (
                ("a record that is no object", "[]", answer + "it is no object"),
                ("tags of 7", sevens, answer + "its attribute tags gives stringListValue as 7, which is no list of strings"),
                ("a srcs label that is no Unicode text", surrogate, answer + "it holds a string that is no Unicode text"),
                ("an alias input with a backslash", rule("//pkg:alias", "alias", [bad_label]),
                 f"{answer}it names {json.dumps(bad_label)}, which holds a character that Bazel refuses in a label"),
                ("JSON nested past the recursion limit", "[" * 100000 + "]" * 100000, "maximum recursion depth exceeded")):
            with self.subTest(name=name), tempfile.TemporaryDirectory() as top:
                self.inventory_tree(top)
                rules = Path(top).resolve() / "bad.rules"
                rules.write_text(f"{rule('//a:b_test')}\n{text}\n")
                shown = subprocess.run(["bash", "bazel/test-inventory.sh", "--rules", str(rules)], cwd=top,
                                       capture_output=True, text=True, check=False, timeout=60)
                self.assertEqual(shown.returncode, 1, shown.stdout + shown.stderr)
                self.assertNotIn("Traceback", shown.stdout + shown.stderr)
                self.assertIn(f"::error::the rule graph {rules} is UNKNOWN", shown.stderr)
                self.assertIn(reason, shown.stderr)

    def test_the_inventory_prints_unknown_for_a_saved_change_base_graph_that_it_cannot_read(self):
        """bazel/test-inventory.sh run with --base-rules on JSON nested past Python's recursion limit: the slow tests'
        comparison prints UNKNOWN, and the inventory's own script raises no traceback. The tree holds only the check's
        files, so bazel/go/go_name_lists.py, which reads files that the tree lacks, fails in a process of its own."""
        with tempfile.TemporaryDirectory() as top:
            self.inventory_tree(top)
            rules, base_rules = Path(top).resolve() / "head.rules", Path(top).resolve() / "base.rules"
            rules.write_text(f"{rule('//a:b_test')}\n")
            base_rules.write_text("[" * 100000 + "]" * 100000 + "\n")
            git("-C", top, "add", "-A")
            git("-C", top, "commit", "-q", "-m", "base")
            env = {**os.environ, "LEGION_BASE_SHA": git("-C", top, "rev-parse", "HEAD")}
            env.pop("GITHUB_ACTIONS", None)
            command = ["bash", "bazel/test-inventory.sh", "--rules", str(rules), "--base-rules", str(base_rules)]
            shown = subprocess.run(command, cwd=top, capture_output=True, text=True, check=False, timeout=60, env=env)
            self.assertNotEqual(shown.returncode, 0, shown.stdout + shown.stderr)
            self.assertNotIn('File "<string>"', shown.stdout + shown.stderr)
            self.assertIn("::error::slow tests: comparison UNKNOWN: maximum recursion depth exceeded",
                          shown.stdout + shown.stderr)


class TreeEntryTest(unittest.TestCase):
    def test_a_commit_holds_a_file_a_link_a_directory_or_nothing_at_a_path_read_literally(self):
        """git reads a path that starts with : as pathspec magic: :x as x, and :/pkg/a.txt as pkg/a.txt. tree_entry
        reads each path as the name of one entry."""
        with tempfile.TemporaryDirectory() as top, contextlib.chdir(top):
            git("init", "-q")
            Path("pkg").mkdir()
            Path("x").mkdir()
            Path("pkg/README.md").write_text("x\n")
            Path("pkg/a.txt").write_text("x\n")
            Path("pkg/link").symlink_to("README.md")
            Path(":x").write_text("x\n")
            Path("x/y").write_text("x\n")
            git("add", "-A")
            git("commit", "-q", "-m", "fixture")
            commit = git("rev-parse", "HEAD")
            for path, entry in (("pkg/README.md", "blob"), ("pkg/link", "blob"), ("pkg", "tree"), ("pkg/missing", None),
                                ("pkg/[ab].txt", None), ("pkg/*.txt", None), (":x", "blob"), (":/pkg/a.txt", None)):
                with self.subTest(path=path):
                    self.assertEqual(ratchet_moves.tree_entry(commit, path), entry)
            with self.assertRaisesRegex(ValueError, f"git ls-tree cannot read the tree of {'f' * 40}: "):
                ratchet_moves.tree_entry("f" * 40, "pkg")


class ReportTest(unittest.TestCase):
    """split_report over a fixture's lists: one family of three targets at the change base, two kept and the third
    moved to two new rows and a new target on the default budget, unless the case changes it."""

    def report(self, *, base_cases=None, head_cases=None, moves=MOVES, base=(), head=(), reader=None, **options):
        cases = reader or Cases(BASE_CASES if base_cases is None else base_cases,
                                SPLIT_CASES if head_cases is None else head_cases, **options)
        return ratchet_moves.split_report(moves, (*FAMILY_PARTS, *base), (*HEAD_TESTS, *head), cases)

    def test_a_split_that_keeps_each_case_shows_each_move_and_equal_counts(self):
        self.assertEqual(self.report(), [
            *SPLIT_HEAD, TARGETS,
            "  amd64: 7 cases at the change base, 7 cases at the head",
            "  arm64: 7 cases at the change base, 7 cases at the head",
            f"  moved in amd64 and arm64: TestE: from {FAMILY_PARTS[2]} to {READS}",
            f"  moved in amd64 and arm64: TestF: from {FAMILY_PARTS[2]} to {WRITES}",
            f"  moved in amd64 and arm64: TestG: from {FAMILY_PARTS[2]} to {DEFAULT_BUDGET}",
        ])

    def test_a_plain_move_shows_its_cases_moved(self):
        lines = ratchet_moves.split_report({(READS, FAMILY)}, (FAMILY,), (READS,), Cases({FAMILY: ["TestA"]},
                                                                                     {READS: ["TestA"]}))
        self.assertEqual(lines, [
            f"the family of {FAMILY}:", f"  {FAMILY} moved to {READS}", f"  members at the change base: {FAMILY}",
            f"  targets at the head: {READS}", "  amd64: 1 case at the change base, 1 case at the head",
            "  arm64: 1 case at the change base, 1 case at the head",
            f"  moved in amd64 and arm64: TestA: from {FAMILY} to {READS}",
        ])

    def test_a_lost_case_shows_in_the_differences(self):
        for name, cases, lines in (
            ("in every mode", {DEFAULT_BUDGET: ["TestH"]}, [
                f"  targets at the head: {FAMILY}, {FAMILY_PARTS[1]}, {READS} and {WRITES}",
                "  amd64: 7 cases at the change base, 6 cases at the head",
                "  arm64: 7 cases at the change base, 6 cases at the head",
                f"  lost in amd64 and arm64: TestG: 0 of 1 runs; the members ran it in {FAMILY_PARTS[2]}",
                f"  moved in amd64 and arm64: TestE: from {FAMILY_PARTS[2]} to {READS}",
                f"  moved in amd64 and arm64: TestF: from {FAMILY_PARTS[2]} to {WRITES}",
            ]),
            ("in one mode", {DEFAULT_BUDGET: {"amd64": ["TestG"], "arm64": ["TestH"]}}, [
                TARGETS,
                "  amd64: 7 cases at the change base, 7 cases at the head",
                "  arm64: 7 cases at the change base, 7 cases at the head",
                f"  lost in arm64: TestG: 0 of 1 runs; the members ran it in {FAMILY_PARTS[2]}",
                f"  added in arm64: TestH in {DEFAULT_BUDGET}",
                f"  moved in amd64 and arm64: TestE: from {FAMILY_PARTS[2]} to {READS}",
                f"  moved in amd64 and arm64: TestF: from {FAMILY_PARTS[2]} to {WRITES}",
                f"  moved in amd64: TestG: from {FAMILY_PARTS[2]} to {DEFAULT_BUDGET}",
            ]),
        ):
            with self.subTest(name=name):
                self.assertEqual(self.report(head_cases=SPLIT_CASES | cases), [*SPLIT_HEAD, *lines])

    def test_a_doubled_case_shows_in_the_differences(self):
        for name, cases, doubled in (
            ("in two targets", {WRITES: ["TestF", "TestG"]},
             f"TestG: 2 runs, 1 at the change base; the head runs it in {DEFAULT_BUDGET} and {WRITES}"),
            ("twice in one list", {WRITES: ["TestF", "TestF"]},
             f"TestF: 2 runs, 1 at the change base; the head runs it in {WRITES} and {WRITES}"),
        ):
            with self.subTest(name=name):
                lines = self.report(head_cases=SPLIT_CASES | cases)
                self.assertIn("  amd64: 7 cases at the change base, 8 cases at the head", lines)
                self.assertIn(f"  doubled in amd64 and arm64: {doubled}", lines)

    def test_an_added_case_shows_in_the_differences(self):
        lines = self.report(head_cases=SPLIT_CASES | {READS: ["TestE", "TestNew"]})
        self.assertIn("  arm64: 7 cases at the change base, 8 cases at the head", lines)
        self.assertIn(f"  added in amd64 and arm64: TestNew in {READS}", lines)

    def test_a_family_that_read_no_case_prints_unknown_never_0(self):
        empty_head = {FAMILY: [], FAMILY_PARTS[1]: [], READS: [], WRITES: []}
        for name, base_cases, head_cases, reason in (
            ("every list empty", dict.fromkeys(FAMILY_PARTS, []), empty_head, "lists no case in amd64 and arm64"),
            ("no list read", dict.fromkeys(FAMILY_PARTS), SPLIT_CASES,
             "runs no Go test binary whose cases the census reads"),
            ("no mode read", dict.fromkeys(FAMILY_PARTS, {}), empty_head, "runs in neither amd64 nor arm64"),
        ):
            with self.subTest(name=name):
                [line] = self.report(base_cases=base_cases, head_cases=head_cases)
                self.assertTrue(line.startswith(f"the family of {FAMILY}: UNKNOWN: " + "; ".join(
                    f"{label} at the change base {reason}" for label in FAMILY_PARTS)), line)
                self.assertNotRegex(line, r"\b0 cases?\b")

    def test_a_mode_in_which_the_report_read_no_case_prints_unknown_never_0(self):
        amd64 = {label: {"amd64": cases} for label, cases in BASE_CASES.items()}
        head = {label: {"amd64": cases} for label, cases in SPLIT_CASES.items()} | {DEFAULT_BUDGET: ["TestG"]}
        lines = self.report(base_cases=amd64, head_cases=head)
        self.assertIn("  amd64: 7 cases at the change base, 7 cases at the head", lines)
        self.assertIn("  arm64: UNKNOWN (no case read) at the change base, 1 case at the head", lines)
        self.assertIn(f"  added in arm64: TestG in {DEFAULT_BUDGET}", lines)
        self.assertFalse(any(re.search(r"\b0 cases?\b", line) for line in lines), lines)

    def test_a_family_whose_lists_cannot_be_read_prints_unknown_with_each_reason(self):
        smoke = {(arch, "smoke"): [] for arch in ratchet_moves.MODES}
        for name, base_cases, head_cases, options, reason in (
            ("empty in one configuration at the head", BASE_CASES,
             SPLIT_CASES | {WRITES: {**{(arch, ""): ["TestF"] for arch in ratchet_moves.MODES}, **smoke}}, {},
             f"{WRITES} at the head lists no case in amd64 under --config=smoke and arm64 under --config=smoke"),
            ("empty in one mode", BASE_CASES, SPLIT_CASES | {WRITES: {"amd64": ["TestF"], "arm64": []}}, {},
             f"{WRITES} at the head lists no case in arm64"),
            ("unread", BASE_CASES, {key: value for key, value in SPLIT_CASES.items() if key != WRITES}, {},
             f"{WRITES} at the head runs no Go test binary whose cases the census reads"),
            ("an added target that the census cannot read", BASE_CASES,
             SPLIT_CASES | {DEFAULT_BUDGET: "the census cannot follow it"}, {},
             f"{DEFAULT_BUDGET} at the head: the census cannot follow it, so the report cannot tell whether it runs a "
             "case of the family"),
            ("edited Go sources that cannot be read", BASE_CASES, SPLIT_CASES,
             {"edited": ValueError("git diff failed: no repository")},
             "the Go sources that the change edits cannot be read: git diff failed: no repository"),
            ("a member whose family cannot be named", BASE_CASES | {"//pkg:other_test": ["TestO"]}, SPLIT_CASES,
             {"groups": {"//pkg:other_test": ValueError("the census cannot follow it")}},
             "//pkg:other_test at the change base: the census cannot follow it; so the report cannot tell whether it is "
             "a member"),
        ):
            with self.subTest(name=name):
                base = ("//pkg:other_test",) if "groups" in options else ()
                self.assertEqual(self.report(base_cases=base_cases, head_cases=head_cases, base=base, **options),
                                 [f"the family of {FAMILY}: UNKNOWN: {reason}"])

    def test_a_census_that_fails_prints_unknown_with_its_reason(self):
        cases = Cases({}, {})

        def failing(side, labels):
            raise ValueError("the Go case census failed: no go")

        cases.lists = failing
        self.assertEqual(self.report(reader=cases),
                         [f"the family of {FAMILY}: UNKNOWN: the Go case census failed: no go"])

    def test_a_source_whose_family_cannot_be_named_or_that_is_no_test_prints_why(self):
        lines = self.report(moves=MOVES | {("//x:x_test", "//gone:gone_test"), ("//y:y_test", "//pkg:odd_test")},
                            base=("//pkg:odd_test",), groups={"//pkg:odd_test": ValueError("two binaries")})
        self.assertEqual(lines[:2], [
            "//gone:gone_test, the from of //x:x_test, is no test of the change base, so no family holds its cases",
            "the family of //pkg:odd_test, the from of //y:y_test: UNKNOWN: //pkg:odd_test at the change base: two "
            "binaries",
        ])
        self.assertEqual(lines[2], f"the family of {FAMILY}: UNKNOWN: //pkg:odd_test at the change base: two binaries; so "
                                   "the report cannot tell whether it is a member")

    def test_a_case_that_a_target_of_both_commits_ran_as_its_own_stands_in_for_no_lost_case(self):
        for name, packages, lost in (
            ("in the same Go package", {}, True),
            ("in a Go package that the change moves it from", {("base", DEFAULT_BUDGET): "old/small"}, False),
        ):
            with self.subTest(name=name):
                lines = self.report(base=(DEFAULT_BUDGET,), base_cases=BASE_CASES | {DEFAULT_BUDGET: ["TestG"]},
                                    edited={DEFAULT_BUDGET}, packages=packages)
                self.assertEqual(f"  lost in amd64 and arm64: TestG: 0 of 1 runs; the members ran it in {FAMILY_PARTS[2]}"
                                 in lines, lost, lines)

    def test_a_case_that_two_members_ran_must_run_twice_at_the_head(self):
        alone = "//pkg:family_alone_test"
        groups = {label: "pkg/family" for label in (*FAMILY_PARTS, alone)}
        for name, head, lost in (("both runs kept", (alone,), False), ("one run dropped", (), True)):
            with self.subTest(name=name):
                lines = self.report(base=(alone,), head=head, base_cases=BASE_CASES | {alone: ["TestA"]},
                                    head_cases=SPLIT_CASES | {alone: ["TestA"]}, groups=groups)
                self.assertEqual(f"  lost in amd64 and arm64: TestA: 1 of 2 runs; the members ran it in {alone} and "
                                 f"{FAMILY}, and the head runs it in {FAMILY}" in lines, lost, lines)

    def test_a_case_missing_in_one_configuration_of_one_architecture_shows_and_a_configured_list_is_unknown(self):
        modes = [(arch, config) for arch in ratchet_moves.MODES for config in ("", "smoke")]
        base = {mode: ["TestE", "TestF", "TestG", *(["TestS"] if mode[1] else [])] for mode in modes}
        head = {mode: ["TestG", *(["TestS"] if mode[1] and mode != ("arm64", "smoke") else [])] for mode in modes}
        lines = self.report(base_cases=BASE_CASES | {FAMILY_PARTS[2]: base}, head_cases=SPLIT_CASES | {DEFAULT_BUDGET: head})
        self.assertIn(f"  lost in arm64 under --config=smoke: TestS: 0 of 1 runs; the members ran it in {FAMILY_PARTS[2]}",
                      lines)
        self.assertEqual(self.report(base_cases=BASE_CASES | {FAMILY_PARTS[2]: base},
                                     head_cases=SPLIT_CASES | {DEFAULT_BUDGET: head}, configured={READS}), [
            f"the family of {FAMILY}: UNKNOWN: {READS} at the head sets no build tags of its own, so --config=smoke "
            "builds it with that configuration's tags, which the census does not read",
        ])

    def test_a_target_that_runs_cases_of_two_families_is_shared_and_counts_each_family_its_own(self):
        other_parts, moved_a, moved_b = ("//other:other_test", "//other:other_test_shard_2"), "//a:a_test", "//b:b_test"
        lines = ratchet_moves.split_report(
            MOVES | {(moved_a, other_parts[1]), (moved_b, other_parts[1])}, (*FAMILY_PARTS, *other_parts),
            (*HEAD_TESTS, other_parts[0], moved_a, moved_b),
            Cases(BASE_CASES | {other_parts[0]: ["TestP"], other_parts[1]: ["TestQ", "TestR"]},
                  SPLIT_CASES | {other_parts[0]: ["TestP"], moved_a: ["TestQ"], moved_b: ["TestR", "TestG"]}),
        )
        self.assertIn(f"  shared: {moved_b} runs cases of this family and of the family of {other_parts[0]}; here it "
                      "counts each case of no other family", lines)
        self.assertIn(f"  shared: {moved_b} runs cases of this family and of the family of {FAMILY}; here it counts "
                      "each case of no other family", lines)
        self.assertIn(f"  doubled in amd64 and arm64: TestG: 2 runs, 1 at the change base; the head runs it in {moved_b} "
                      f"and {DEFAULT_BUDGET}", lines)
        self.assertIn(f"  moved in amd64 and arm64: TestR: from {other_parts[1]} to {moved_b}", lines)
        self.assertIn("  amd64: 7 cases at the change base, 8 cases at the head", lines)
        self.assertIn("  amd64: 3 cases at the change base, 3 cases at the head", lines)
        self.assertFalse(any(line.startswith("  added") for line in lines), lines)

    def test_a_new_test_of_new_cases_is_no_target_of_the_family(self):
        fresh = "//fresh:fresh_test"
        for name, cases, targeted in (("new cases alone", ["TestAdded"], False),
                                      ("a case of the family too", ["TestAdded", "TestG"], True)):
            with self.subTest(name=name):
                lines = self.report(head=(fresh,), head_cases=SPLIT_CASES | {fresh: cases})
                self.assertEqual(any(fresh in line for line in lines), targeted, lines)
                self.assertEqual(f"  added in amd64 and arm64: TestAdded in {fresh}" in lines, targeted, lines)

    def test_an_existing_target_whose_go_sources_change_counts_for_the_family(self):
        for name, before, after, doubled in (
            ("a case moved into it", ["TestS"], {DEFAULT_BUDGET: ["TestS", "TestG"]}, False),
            ("a case that it runs twice", ["TestS"], {DEFAULT_BUDGET: ["TestS", "TestG"], WRITES: ["TestF", "TestG"]}, True),
            ("a case of its own with a member's name stays its own", ["TestG"],
             {DEFAULT_BUDGET: ["TestG"], WRITES: ["TestF", "TestG"]}, False),
        ):
            with self.subTest(name=name):
                lines = self.report(base=(DEFAULT_BUDGET,), base_cases=BASE_CASES | {DEFAULT_BUDGET: before},
                                    head_cases=SPLIT_CASES | after, edited={DEFAULT_BUDGET})
                self.assertEqual(any(line.startswith("  doubled") for line in lines), doubled, lines)


class GoCasesTest(unittest.TestCase):
    """ratchet_moves.Census and plan, with each `go run` of the census answered here."""

    GO, OTHER, SH = "//a:a_test", "//b:b_test", "//sh:sh_test"
    BOTH = {"amd64": ["TestA"], "arm64": ["TestA"]}

    def setUp(self):
        self.root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.base_root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.enterContext(contextlib.chdir(self.root))
        for path in ("a/a_test.go", "b/b_test.go"):
            for root in (self.root, self.base_root):
                (root / path).parent.mkdir(exist_ok=True)
                (root / path).write_text("package a\n")
        self.calls = []

    def graph(self, *extra, **options):
        return RuleGraph([*wrapped_go_test(self.GO, "a_test.go", **options), rule(self.SH), *extra])

    def census(self, head, base=None, commits=None):
        return ratchet_moves.Census({"head": head, "base": base}, {"head": self.root, "base": self.base_root},
                                    {"base": BASE, "head": HEAD} if commits is None else commits)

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
        with self.answered({"amd64": ["TestA", "TestB"], "arm64": ["TestA"]}):
            lists = self.census(self.graph()).lists("head", {self.GO, self.SH})
        self.assertEqual(
            lists, {self.GO: {("amd64", ""): ["TestA", "TestB"], ("arm64", ""): ["TestA"]}, self.SH: None}
        )
        [(argv, cwd, env, requests)] = self.calls
        self.assertEqual(argv, ["go", "run", str(Path("bazel/casecap/census/main.go").resolve())])
        self.assertEqual((cwd, env["GOWORK"], env["GO111MODULE"]), (self.root, "off", "off"))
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
                    lists = self.census(self.graph(**options)).lists("head", {self.GO})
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
        census = self.census(self.graph(
            runs("//a:a_test_shard_2", inner), runs("//a:a_part_test", inner),
            *wrapped_go_test("//a:a_plain_test", "a_test.go"), runs("//a:a_two_test", inner, "//a:a_plain_test_inner"),
        ))
        for label, expected in (
            (self.GO, self.GO), ("//a:a_test_shard_2", self.GO), ("//a:a_part_test", self.GO),
            ("//a:a_plain_test", "//a:a_plain_test"), (self.SH, None),
        ):
            with self.subTest(label=label):
                self.assertEqual(census.family("head", label), expected)
        self.assertEqual(census.package("head", "//a:a_part_test"), "a")
        with self.assertRaisesRegex(ValueError, "cannot identify the canonical test binary"):
            census.family("head", "//a:a_two_test")
        with self.assertRaisesRegex(ValueError, "no rule graph of the change base"):
            census.family("base", self.GO)

    def test_a_target_whose_cases_the_census_cannot_read_gives_its_reason_and_asks_nothing(self):
        generated = json.dumps({"type": "RULE", "rule": {
            "name": "//a:generate", "ruleClass": "genrule", "ruleOutput": ["//a:generated_test.go"], "attribute": [],
        }})
        shard = (f"the census cannot read its request: {self.GO}: its args give --shard {{}}, which bazel/go/wrapper.sh "
                 "refuses: the count is a whole number from 2 to 9223372036854775807, and the index one from 0 to the count "
                 "less one")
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
            ("a --shard that its args cut short", self.graph(args=["--shard", "1"]), shard.format("['1']")),
            ("a --shard of no shard", self.graph(args=["--shard", "0", "0"]), shard.format("['0', '0']")),
        ):
            with self.subTest(name=name):
                self.calls = []
                self.assertEqual(ratchet_moves.plan(graph, self.GO).reason, reason)
                with self.answered(self.BOTH):
                    self.assertEqual(self.census(graph).lists("head", {self.GO}), {self.GO: reason})
                self.assertEqual(self.calls, [])

    def test_each_answer_is_matched_by_its_label_and_mode_and_read_whole(self):
        census = self.census(self.graph())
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
            ("a line that is no JSON object", {"reply": lambda answers: ["[1]", *answers]}, once),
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
            lists = self.census(graph).lists("head", {self.GO, self.OTHER})
        self.assertEqual(lists, {
            self.GO: {("amd64", ""): ["TestA"], ("arm64", ""): ["TestA"]},
            self.OTHER: "the Go case census failed: no go",
        })
        self.assertEqual([[request["Label"] for request in requests] for _, _, _, requests in self.calls], [
            [f"{self.GO} amd64", f"{self.GO} arm64", f"{self.OTHER} amd64", f"{self.OTHER} arm64"],
            [f"{self.GO} amd64", f"{self.GO} arm64"],
            [f"{self.OTHER} amd64", f"{self.OTHER} arm64"],
        ])

    def test_each_side_is_read_from_the_files_of_its_own_root(self):
        (self.base_root / "a" / "a_test.go").write_text("package a\n\nfunc TestFromBase(t *testing.T) {}\n")
        (self.root / "a" / "a_test.go").write_text("package a\n\nfunc TestFromHead(t *testing.T) {}\n")
        (self.root / "c").mkdir()
        (self.root / "c" / "c_test.go").write_text("package c\n\nfunc TestNew(t *testing.T) {}\n")
        roots = []

        def census(argv, *, input=None, cwd=None, **_):
            roots.append(Path(cwd))
            answers = []
            for request in map(json.loads, input.splitlines()):
                text = "".join((Path(cwd) / path).read_text() for path in request["Files"])
                answers.append({"Label": request["Label"], "Names": re.findall(r"func (Test\w+)", text), "Absent": []})
            return subprocess.CompletedProcess(argv, 0, "".join(json.dumps(answer) + "\n" for answer in answers), "")

        graph = self.graph(*wrapped_go_test("//c:c_test", "c_test.go"))
        reader = self.census(graph, graph)
        with patch.object(ratchet_moves.subprocess, "run", census):
            self.assertEqual(reader.lists("base", {self.GO, "//c:c_test"}), {
                self.GO: {("amd64", ""): ["TestFromBase"], ("arm64", ""): ["TestFromBase"]},
                "//c:c_test": "its Go source c/c_test.go is no file at the change base",
            })
            self.assertEqual(reader.lists("head", {self.GO}),
                             {self.GO: {("amd64", ""): ["TestFromHead"], ("arm64", ""): ["TestFromHead"]}})
        self.assertEqual(roots, [self.base_root, self.root])

    def test_touched_names_each_go_test_whose_go_sources_differ_between_the_commits(self):
        git("init", "-q")
        git("add", "-A")
        git("commit", "-q", "-m", "base")
        base = git("rev-parse", "HEAD")
        graph = self.graph(*wrapped_go_test(self.OTHER, "b_test.go"))
        labels = {self.GO, self.OTHER, self.SH}
        self.assertEqual(self.census(graph, graph, {"base": base, "head": base}).touched(labels), set())
        (self.root / "a" / "a_test.go").write_text("package a\n\nfunc TestEdited(t *testing.T) {}\n")
        git("commit", "-q", "-am", "edit a")
        edited = git("rev-parse", "HEAD")
        self.assertEqual(self.census(graph, graph, {"base": base, "head": edited}).touched(labels), {self.GO})
        (self.root / "b" / "extra_test.go").write_text("package a\n")
        git("add", "-A")
        git("commit", "-q", "-m", "add b")
        head = self.graph(*wrapped_go_test(self.OTHER, "b_test.go", srcs=["//b:extra_test.go"]))
        self.assertEqual(self.census(head, graph, {"base": base, "head": git("rev-parse", "HEAD")}).touched(labels),
                         {self.GO, self.OTHER})
        self.assertEqual(self.census(graph, graph, {}).touched({self.SH}), set())
        with self.assertRaisesRegex(ValueError, "no commits to compare the Go sources of"):
            self.census(graph, graph, {}).touched(labels)
        with self.assertRaisesRegex(ValueError, "git diff failed"):
            self.census(graph, graph, {"base": base, "head": "0" * 40}).touched(labels)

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
                self.assertEqual(self.census(head, base).touched({self.GO, self.OTHER, self.SH}), touched)

    def test_a_race_auto_target_whose_sources_hold_a_race_constraint_is_unread(self):
        constrained = "//go:build !race\n\npackage a\n\nfunc TestPlain(t *testing.T) {}\n"
        unread = ('its Go source a/a_test.go has a build constraint on race, and race = "auto" follows --config=race, '
                  "which the census does not read")
        for name, race, source, expected in (
            ("race auto, no constraint", None, "package a\n// +build race\n",
             {("amd64", ""): ["TestA"], ("arm64", ""): ["TestA"]}),
            ("race auto, a constraint", None, constrained, unread),
            ("race auto, a constraint after a byte order mark", None, "\ufeff" + constrained, unread),
            ("race on, a constraint", "on", constrained,
             {("amd64", ""): ["TestA under -race"], ("arm64", ""): ["TestA under -race"]}),
        ):
            with self.subTest(name=name):
                (self.root / "a" / "a_test.go").write_text(source)
                with self.answered(self.BOTH):
                    self.assertEqual(self.census(self.graph(race=race)).lists("head", {self.GO}), {self.GO: expected})

    def test_a_case_that_moves_from_a_race_target_to_one_without_race_is_a_case_lost_and_one_added(self):
        family, part, reads, writes = "//a:a_test", "//a:a_test_shard_2", "//r:r_test", "//w:w_test"
        for root in (self.root, self.base_root):
            for path in ("a/a2_test.go", "r/r_test.go", "w/w_test.go"):
                (root / path).parent.mkdir(exist_ok=True)
                (root / path).write_text("package a\n")
        base = RuleGraph([*wrapped_go_test(family, "a_test.go", race="on"),
                          *wrapped_go_test(part, "a2_test.go", race="on")])
        names = {family: ["TestA"], part: ["TestB", "TestC"], reads: ["TestB"], writes: ["TestC"]}

        def census(argv, *, input=None, **_):
            self.assertEqual(argv[0], "go")
            answers = [{"Label": request["Label"], "Names": names[request["Label"].split()[0]], "Absent": []}
                       for request in map(json.loads, input.splitlines())]
            return subprocess.CompletedProcess(argv, 0, "".join(json.dumps(answer) + "\n" for answer in answers), "")

        for name, race, differences in (
            ("race kept", "on", [
                f"  moved in amd64 and arm64: TestB under -race: from {part} to {reads}",
                f"  moved in amd64 and arm64: TestC under -race: from {part} to {writes}",
            ]),
            ("race dropped", "off", [
                f"  lost in amd64 and arm64: TestB under -race: 0 of 1 runs; the members ran it in {part}",
                f"  added in amd64 and arm64: TestB under race=off in {reads}",
                f"  moved in amd64 and arm64: TestC under -race: from {part} to {writes}",
            ]),
        ):
            with self.subTest(name=name):
                head = RuleGraph([*wrapped_go_test(family, "a_test.go", race="on"),
                                  *wrapped_go_test(reads, "r_test.go", race=race),
                                  *wrapped_go_test(writes, "w_test.go", race="on")])
                with (
                    patch.object(ratchet_moves.subprocess, "run", census),
                    patch.object(ratchet_moves, "edited_go_files", return_value=set()),
                ):
                    lines = ratchet_moves.split_report({(reads, part), (writes, part)}, public_tests(base),
                                                       public_tests(head), self.census(head, base))
                self.assertEqual(lines[-len(differences):], differences)


class CommandLineTest(unittest.TestCase):
    """The report's command line: `python3 bazel/ratchet_moves.py report BASE HEAD`."""

    def test_ledger_moves_reads_the_new_rows_of_both_ledgers_between_two_commits(self):
        size_rows = "# label\tsize\ttimeout\tdeadline\n//old:old_test\tmedium\tmoderate\t180\n"
        slow_rows = "# label\tcase\tseconds\tnote\n//old:old_test\t-\t-\tslow\n//old:old_test\tTestSlow\t75\tslow\n"
        with tempfile.TemporaryDirectory() as top, contextlib.chdir(top):
            Path("bazel").mkdir()
            Path("bazel/test-size-exceptions.tsv").write_text(size_rows)
            Path("bazel/slow-tests.tsv").write_text(slow_rows)
            git("init", "-q")
            git("add", "-A")
            git("commit", "-q", "-m", "base")
            base = git("rev-parse", "HEAD")
            Path("bazel/test-size-exceptions.tsv").write_text(
                size_rows + "//a:a_test\tmedium\tmoderate\t180\t//old:old_test\n"
                "//b:b_test\tmedium\tmoderate\t120\t//old:old_test\n//c:c_test\tsmall\tshort\t-\n")
            Path("bazel/slow-tests.tsv").write_text(
                slow_rows + "//d:d_test\t-\t-\tmoved from //old:old_test\n"
                "//d:d_test\tTestSlow\t75\tmoved from //old:old_test TestSlow\n//e:e_test\t-\t-\tslow\n")
            git("commit", "-q", "-am", "head")
            head = git("rev-parse", "HEAD")
            self.assertEqual(ratchet_moves.ledger_moves(base, head), {
                ("//a:a_test", "//old:old_test"), ("//b:b_test", "//old:old_test"), ("//d:d_test", "//old:old_test"),
            })
            self.assertEqual(ratchet_moves.ledger_moves(head, head), set())
            with self.assertRaisesRegex(ValueError, "no commit of this repository"):
                ratchet_moves.ledger_moves(base, "0" * 40)
            Path("bazel/slow-tests.tsv").write_text("not a row\n")
            git("commit", "-q", "-am", "broken")
            with self.assertRaisesRegex(ValueError, "expected label, case, seconds and note"):
                ratchet_moves.ledger_moves(base, git("rev-parse", "HEAD"))

    def test_a_ledger_whose_object_git_cannot_read_is_unknown_and_an_absent_ledger_has_no_row(self):
        slow_rows = "# label\tcase\tseconds\tnote\n//old:old_test\t-\t-\tslow\n"
        with tempfile.TemporaryDirectory() as top, contextlib.chdir(top):
            Path("bazel").mkdir()
            Path("bazel/slow-tests.tsv").write_text(slow_rows)
            git("init", "-q")
            git("add", "-A")
            git("commit", "-q", "-m", "base")
            base = git("rev-parse", "HEAD")
            Path("bazel/slow-tests.tsv").write_text(
                slow_rows + "//a:a_test\t-\t-\tmoved from //old:old_test\n//b:b_test\t-\t-\tmoved from //old:old_test\n")
            git("commit", "-q", "-am", "head")
            head = git("rev-parse", "HEAD")
            self.assertEqual(ratchet_moves.ledger_moves(base, head),
                             {("//a:a_test", "//old:old_test"), ("//b:b_test", "//old:old_test")})
            blob = git("rev-parse", f"{head}:bazel/slow-tests.tsv")
            (Path(".git/objects") / blob[:2] / blob[2:]).unlink()
            with self.assertRaisesRegex(ValueError, f"{head} holds bazel/slow-tests.tsv, and git cannot read it"):
                ratchet_moves.ledger_moves(base, head)
            [line] = ratchet_moves.report(base, head, Path(top) / "scratch")
            self.assertTrue(line.startswith(f"UNKNOWN: the ledgers cannot be read: {head} holds bazel/slow-tests.tsv"),
                            line)

    def test_the_report_reads_each_side_from_a_worktree_of_its_commit(self):
        graphs = {"base": RuleGraph(wrapped_go_test(FAMILY, "family_test.go")),
                  "head": RuleGraph(wrapped_go_test(READS, "reads_test.go"))}
        seen = {}

        @contextlib.contextmanager
        def checkout(commit, tree):
            tree.mkdir()
            (tree / "side").write_text(commit)
            yield tree.resolve()

        def load(**options):
            side = "base" if Path("side").read_text() == BASE else "head"
            seen[side] = options
            return graphs[side]

        def report(moves, base_tests, head_tests, reader):
            seen["report"] = moves, base_tests, head_tests, reader
            return ["the lines"]

        with (
            tempfile.TemporaryDirectory() as scratch,
            patch.object(ratchet_moves, "ledger_moves", return_value={(READS, FAMILY)}),
            patch.object(ratchet_moves, "checkout", checkout),
            patch.object(RuleGraph, "load", staticmethod(load)),
            patch.object(ratchet_moves, "split_report", report),
        ):
            self.assertEqual(ratchet_moves.report(BASE, HEAD, Path(scratch)), ["the lines"])
            moves, base_tests, head_tests, reader = seen["report"]
            self.assertEqual((moves, base_tests, head_tests), ({(READS, FAMILY)}, [FAMILY], [READS]))
            self.assertEqual(reader.graphs, graphs)
            self.assertEqual(reader.roots, {side: (Path(scratch) / side).resolve() for side in ("base", "head")})
            self.assertEqual(reader.commits, {"base": BASE, "head": HEAD})
            self.assertEqual(seen["base"], {"startup_flags": ("--batch", f"--output_base={Path(scratch) / 'base-output'}")})

    def test_the_report_prints_unknown_where_it_cannot_read_a_commit(self):
        def failing(commit, tree):
            raise ValueError(f"cannot check out {commit}: no such commit")

        with tempfile.TemporaryDirectory() as scratch:
            for name, patches, lines in (
                ("the ledgers", {"ledger_moves": patch.object(ratchet_moves, "ledger_moves",
                                                               side_effect=ValueError("BASE is no commit"))},
                 ["UNKNOWN: the ledgers cannot be read: BASE is no commit"]),
                ("no move", {"ledger_moves": patch.object(ratchet_moves, "ledger_moves", return_value=set())},
                 ["no new row of the ledgers names a test as moved from, so no family moved its cases"]),
                ("a worktree", {"ledger_moves": patch.object(ratchet_moves, "ledger_moves", return_value={(READS, FAMILY)}),
                                "checkout": patch.object(ratchet_moves, "checkout", failing)},
                 [f"UNKNOWN: the rule graph of the change base, {BASE}, cannot be read: cannot check out {BASE}: no such "
                  "commit"]),
            ):
                with self.subTest(name=name), contextlib.ExitStack() as stack:
                    for each in patches.values():
                        stack.enter_context(each)
                    self.assertEqual(ratchet_moves.report(BASE, HEAD, Path(scratch)), lines)

    def test_the_command_prints_the_report_never_fails_and_states_its_limits(self):
        output = io.StringIO()
        with patch.object(ratchet_moves, "report", return_value=["the family of //x:x_test: UNKNOWN: why"]):
            with contextlib.redirect_stdout(output):
                self.assertEqual(ratchet_moves.report_main([BASE, HEAD]), 0)
        self.assertEqual(output.getvalue(), "the family of //x:x_test: UNKNOWN: why\n")
        output = io.StringIO()
        with patch.object(ratchet_moves, "report", side_effect=KeyError("//x:x_test")):
            with contextlib.redirect_stdout(output):
                self.assertEqual(ratchet_moves.report_main([BASE, HEAD]), 0)
        self.assertEqual(output.getvalue(), "UNKNOWN: the report stopped: KeyError: '//x:x_test'\n")
        output = io.StringIO()
        with (patch.object(ratchet_moves.tempfile, "TemporaryDirectory", side_effect=OSError("no space left")),
              patch.object(ratchet_moves, "report") as report):
            with contextlib.redirect_stdout(output):
                self.assertEqual(ratchet_moves.report_main([BASE, HEAD]), 0)
        report.assert_not_called()
        self.assertEqual(output.getvalue(), "UNKNOWN: the report stopped: OSError: no space left\n")
        script = Path(ratchet_moves.__file__).resolve()
        shown = subprocess.run([sys.executable, "-I", str(script), "report", "--help"], capture_output=True, text=True,
                               check=False)
        self.assertEqual(shown.returncode, 0, shown.stderr)
        for limit in ("by Bazel directory, not by Go import path", "named by its function name alone",
                      'race = "auto" follows --config=race', "A select() on srcs", "UNKNOWN, never 0",
                      "A usage error, such as a missing BASE or HEAD, exits 2"):
            self.assertIn(limit, " ".join(shown.stdout.split()))
        usage = subprocess.run([sys.executable, "-I", str(script), "report", BASE], capture_output=True, text=True,
                               check=False)
        self.assertEqual(usage.returncode, 2, usage.stderr)


if __name__ == "__main__":
    unittest.main()
