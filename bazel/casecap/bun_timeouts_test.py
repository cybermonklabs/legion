"""Small controls for the Bun syntax and comparison checks; no test bodies are run."""

import contextlib
from copy import deepcopy
import hashlib
import io
import json
import os
import subprocess
from pathlib import Path
from tempfile import TemporaryDirectory
from textwrap import dedent
from unittest import TestCase, main, mock
from uuid import uuid4

from bazel_patterns import RuleGraph
from casecap.bun_timeouts import (
    action_defaults,
    apply_bootstrap_bounds,
    check,
    command_timeout,
    compare_sources,
    config_values,
    graph_commands,
    inherited_default,
    literal_rows,
    parse_sources,
    phase_limits,
    preload_paths,
    registration_scope,
    runtime_findings,
    source_evidence,
    stale_source_rows,
    syntax_inputs,
)
from casecap.capture_bun_registrations_test import write_build_events
from casecap.registrations import compare_target, source_positions, valid_receipt


_PROCESS_PATH = "packages/activity/server/process-row.ts"
_PROCESS_BASE = dedent("""\
    import { test } from "bun:test";
    import { useRowGuard } from "@legion/test-fixtures/deadline";
    export const processRowMs = 20_000;
    export function processRow(name: string, body: () => Promise<void>): void {
      test(name, async () => {
        useRowGuard(processRowMs);
        await body();
      }, processRowMs);
    }
    """)
_PROCESS_FIXTURES = dedent("""\
    import { afterEach, beforeEach, describe } from "bun:test";
    export function processRowWithSetup(name: string, body: () => Promise<void>): void {
      describe("", () => {
        beforeEach(async () => {}, 30_000);
        afterEach(async () => {}, 30_000);
        processRow(name, body);
      });
    }
    """)
_DEPLOYS_PATH = "packages/activity/server/surfaces/overview/deploys.test.ts"
_DEPLOYS_CASE = "leaves a merge whose commit the mirror does not hold not known"
_DEPLOYS_ROW = f'test("{_DEPLOYS_CASE}", async () => {{}});\n'
_DEPLOYS_BASE = 'import { test } from "bun:test";\n' + _DEPLOYS_ROW
_DEPLOYS_FIXTURE = (
    'import { beforeAll, test } from "bun:test";\n'
    "beforeAll(async () => {}, 20_000);\n"
    + _DEPLOYS_ROW
)


def _process_fixture_wrapper(source, *, name="processRowWithSetup"):
    return f"export function {name}() {{\n{source}\n}}\n"


def phase_fixture_graph(target, entry, args):
    package, _, _ = target.partition(":")
    path = Path(entry)
    return RuleGraph([json.dumps({"type": "RULE", "rule": {
        "name": target, "ruleClass": "sh_test", "ruleInput": [f"{package}:{path.name}"],
        "attribute": [{"name": "args", "stringListValue": [
            "$(rlocationpath @bun//:bun)", "members", str(path.parent), "--junit", "--", "bun", "test", *args,
        ]}],
    }})])


class BunTimeoutTest(TestCase):
    def parse(self, sources):
        compiler = (
            Path(os.environ["TEST_SRCDIR"], os.environ["BUN_TIMEOUT_TYPESCRIPT_RUNFILE"])
            if "BUN_TIMEOUT_TYPESCRIPT_RUNFILE" in os.environ
            else Path(os.environ["BUN_TIMEOUT_TYPESCRIPT"])
        )
        return parse_sources(sources, compiler)

    def compare(self, base, head, measured=None, table_bounds=None):
        file = "test/control.test.ts"
        parsed = self.parse({"base": [file, base], "head": [file, head]})
        apply_bootstrap_bounds(file, parsed["base"]["calls"], measured or {})
        problems = parsed["head"]["problems"]
        compare_sources(file, parsed["base"]["calls"], parsed["head"]["calls"], [("//test:control", 120_000, 60_000)], {}, problems, table_bounds=table_bounds)
        return problems

    def compare_activity(self, file, base, head):
        return self.compare_activity_pairs([(file, base, head)])[0]

    def compare_activity_pairs(self, pairs):
        sources = dict.fromkeys(
            (file, source) for file, base, head in pairs for source in (base, head)
        )
        ids = {source: str(index) for index, source in enumerate(sources)}
        parsed = self.parse({key: source for source, key in ids.items()})
        comparisons = []
        for file, base, head in pairs:
            prior = parsed[ids[file, base]]
            current = parsed[ids[file, head]]
            problems = list(current["problems"])
            compare_sources(file, prior["calls"], current["calls"], [], {}, problems)
            comparisons.append((current["calls"], problems))
        return comparisons

    def assert_activity_timeout_refused(self, file, comparison, kind, key):
        calls, problems = comparison
        lines = [call["line"] for call in calls if (call["kind"], call["key"]) == (kind, key)]
        self.assertEqual(len(lines), 1, calls)
        self.assertEqual(len(problems), 1, problems)
        self.assertTrue(problems[0].startswith(f"{file}:{lines[0]}: Bun {kind} {key}:"), problems[0])
        return problems[0]

    def assert_fixture_registrations_refused(self, file, imports, direct, timeout, registrations):
        parsed = self.parse({
            "fresh": [file, imports],
            "prior fixture": [file, imports + direct],
            **{location: [file, imports + source] for location, source in registrations.items()},
        })
        for location in registrations:
            calls = parsed[location]["calls"]
            for state in ("fresh", "prior fixture"):
                with self.subTest(location=location, state=state):
                    self.assertEqual([(call["kind"], call["literal"]) for call in calls], [("hook", timeout)])
                    problems = list(parsed[location]["problems"])
                    compare_sources(file, parsed[state]["calls"], calls, [], {}, problems)
                    self.assertEqual(len(problems), 1, problems)
                    self.assertIn(f"rose from 5000 to {timeout} ms", problems[0])

    def test_activity_accepts_process_fixture_hooks_and_original_behavior_row(self):
        calls, problems = self.compare_activity(_PROCESS_PATH, _PROCESS_BASE, _PROCESS_BASE + _PROCESS_FIXTURES)
        self.assertEqual(
            [(call["kind"], call["key"], call["raw"], call["resolved"]) for call in calls],
            [
                ("row", '["name",1]', "processRowMs", 20_000),
                ("hook", '["","beforeEach",1]', "30_000", 30_000),
                ("hook", '["","afterEach",1]', "30_000", 30_000),
            ],
        )
        self.assertEqual(problems, [])

    def test_activity_accepts_deploys_fixture_and_default_behavior_row(self):
        calls, problems = self.compare_activity(_DEPLOYS_PATH, _DEPLOYS_BASE, _DEPLOYS_FIXTURE)
        self.assertEqual(
            [(call["kind"], call["key"], call["raw"], call["resolved"]) for call in calls],
            [
                ("hook", '["beforeAll",1]', "20_000", 20_000),
                ("row", json.dumps([_DEPLOYS_CASE, 1], separators=(",", ":")), None, None),
            ],
        )
        self.assertEqual(problems, [])

    def test_activity_fixture_rejects_nonliteral_even_at_an_unchanged_site(self):
        source = (
            'import { beforeEach, describe } from "bun:test";\n'
            'const setupMs = 30_000;\n'
            + _process_fixture_wrapper('describe("", () => { beforeEach(async () => {}, setupMs); });')
        )
        comparisons = self.compare_activity_pairs([
            (_PROCESS_PATH, "", source),
            (_PROCESS_PATH, source, source),
        ])
        for state, comparison in zip(("new", "unchanged"), comparisons, strict=True):
            with self.subTest(state=state):
                diagnostic = self.assert_activity_timeout_refused(
                    _PROCESS_PATH, comparison, "hook", '["","beforeEach",1]'
                )
                self.assertIn("literal", diagnostic)
                self.assertIn("setupMs", diagnostic)

    def test_activity_fixture_rejects_a_zero_timeout(self):
        source = 'import { beforeAll } from "bun:test"; beforeAll(async () => {}, 0);'
        comparison = self.compare_activity(_DEPLOYS_PATH, source, source)
        diagnostic = self.assert_activity_timeout_refused(_DEPLOYS_PATH, comparison, "hook", '["beforeAll",1]')
        self.assertIn("positive integer", diagnostic)

    def test_activity_fixture_budget_requires_exact_path_scope_phase_and_ordinal(self):
        imports = 'import { beforeEach, beforeAll, describe } from "bun:test";\n'
        hook = 'describe("", () => { beforeEach(async () => {}, 30_000); });'
        cases = (
            ("path", "packages/activity/server/other/process-row.ts", hook, '["","beforeEach",1]'),
            ("scope", _PROCESS_PATH, hook.replace('""', '"other"'), '["other","beforeEach",1]'),
            ("file scope", _PROCESS_PATH, "beforeEach(async () => {}, 30_000);", '["beforeEach",1]'),
            ("phase", _PROCESS_PATH, hook.replace("beforeEach", "beforeAll"), '["","beforeAll",1]'),
            (
                "ordinal", _PROCESS_PATH,
                hook.replace("beforeEach", "beforeEach(async () => {}, 5_000); beforeEach"),
                '["","beforeEach",2]',
            ),
        )
        pairs = [
            (path, "", imports + (source if change == "file scope" else _process_fixture_wrapper(source)))
            for change, path, source, _ in cases
        ]
        for (change, path, _, key), comparison in zip(cases, self.compare_activity_pairs(pairs), strict=True):
            with self.subTest(change=change):
                self.assert_activity_timeout_refused(path, comparison, "hook", key)

    def test_activity_deploys_hook_must_be_a_file_scope_statement(self):
        imports = 'import { beforeAll, describe } from "bun:test";\n'
        hook = "beforeAll(setup, 20_000);"
        self.assert_fixture_registrations_refused(_DEPLOYS_PATH, imports, hook, 20_000, {
            "named describe": f'function install() {{ {hook} }} describe("other", install);',
            "helper call": f"function install() {{ {hook} }} install();",
            "IIFE": f"(() => {{ {hook} }})();",
            "block": f"{{ {hook} }}",
            "if": f"if (enabled) {hook}",
        })

    def test_activity_process_hook_must_be_a_direct_inline_describe_statement(self):
        imports = 'import { beforeEach, describe } from "bun:test";\n'
        hook = "beforeEach(setup, 30_000);"
        inline = f'describe("", () => {{ {hook} }});'
        registrations = {
            "named callback": f'function install() {{ {hook} }} describe("", install);',
            "aliased callback": f'const install = () => {{ {hook} }}; const alias = install; describe("", alias);',
            "nested helper": f'describe("", () => {{ function install() {{ {hook} }} install(); }});',
            "IIFE": f'describe("", () => {{ (() => {{ {hook} }})(); }});',
            "block": f'describe("", () => {{ {{ {hook} }} }});',
            "if": f'describe("", () => {{ if (enabled) {hook} }});',
            "initializer": 'describe("", () => { const result = beforeEach(setup, 30_000); });',
        }
        self.assert_fixture_registrations_refused(
            _PROCESS_PATH, imports, _process_fixture_wrapper(inline), 30_000,
            {location: _process_fixture_wrapper(source) for location, source in registrations.items()},
        )

    def test_activity_process_inline_describe_requires_the_fixture_wrapper(self):
        imports = 'import { beforeEach, describe } from "bun:test";\n'
        inline = 'describe("", () => { beforeEach(setup, 30_000); });'
        self.assert_fixture_registrations_refused(
            _PROCESS_PATH, imports, _process_fixture_wrapper(inline), 30_000, {
                "file scope": inline,
                "other wrapper": _process_fixture_wrapper(inline, name="otherSetup") + "otherSetup();",
                "same-named method": (
                    f"class Other {{ processRowWithSetup() {{ {inline} }} }} new Other().processRowWithSetup();"
                ),
                "same-named function in a block": f"{{ function processRowWithSetup() {{ {inline} }} processRowWithSetup(); }}",
                "nested wrapper": _process_fixture_wrapper(
                    f"function otherSetup() {{ {inline} }} otherSetup();"
                ),
                "IIFE around the describe": _process_fixture_wrapper(f"(() => {{ {inline} }})();"),
            },
        )

    def test_activity_process_hook_cannot_move_to_a_second_anonymous_suite(self):
        imports = 'import { beforeEach, describe } from "bun:test";\n'
        hook = 'beforeEach(setup, 30_000);'
        listed = _process_fixture_wrapper(f'describe("", () => {{ {hook} }}); describe("", () => {{}});')
        moved = _process_fixture_wrapper(f'describe("", () => {{}}); describe("", () => {{ {hook} }});')
        titled = moved.replace(f'describe("", () => {{ {hook}', f'describe("other", () => {{ {hook}')
        renamed_first = moved.replace('describe("",', 'describe("other",', 1)
        pairs = [
            (_PROCESS_PATH, imports, imports + listed),
            (_PROCESS_PATH, imports, imports + 'describe("", () => {});' + listed),
            (_PROCESS_PATH, imports, imports + moved),
            (_PROCESS_PATH, imports + listed, imports + moved),
            (_PROCESS_PATH, imports + listed, imports + titled),
            (_PROCESS_PATH, imports + listed, imports + renamed_first),
        ]
        for placement, (calls, problems) in zip(
            ("listed", "listed after an unrelated suite", "fresh second", "moved to second",
             "moved to titled suite", "moved with preceding suite renamed"),
            self.compare_activity_pairs(pairs),
            strict=True,
        ):
            with self.subTest(placement=placement):
                self.assertEqual([(call["kind"], call["literal"]) for call in calls], [("hook", 30_000)])
                if placement.startswith("listed"):
                    self.assertEqual(problems, [])
                else:
                    self.assertEqual(len(problems), 1, problems)
                    self.assertIn("rose from 5000 to 30000 ms", problems[0])

    def test_activity_fixture_rejects_ambiguous_placements_for_a_hook_phase(self):
        process_imports = 'import { beforeEach, describe } from "bun:test";\n'
        deploys_imports = 'import { beforeAll } from "bun:test";\n'
        setup = 'describe("", () => { beforeEach(setup, 30_000); });'
        substitute = 'describe("", () => { beforeEach(otherSetup, 30_000); });'
        listed_process = process_imports + _process_fixture_wrapper(setup)
        listed_deploys = deploys_imports + "beforeAll(setup, 20_000);"
        both_deploys = listed_deploys + "beforeAll(otherSetup, 20_000);"
        cases = (
            (_PROCESS_PATH, process_imports, process_imports + _process_fixture_wrapper(substitute + setup), 30_000),
            (_PROCESS_PATH, listed_process, process_imports + _process_fixture_wrapper(substitute + setup), 30_000),
            (_PROCESS_PATH, listed_process, process_imports + _process_fixture_wrapper(setup + substitute), 30_000),
            (_DEPLOYS_PATH, deploys_imports, both_deploys, 20_000),
            (_DEPLOYS_PATH, listed_deploys, both_deploys, 20_000),
        )
        pairs = [(file, before, after) for file, before, after, _ in cases]
        for index, ((_, _, _, timeout), (calls, problems)) in enumerate(
            zip(cases, self.compare_activity_pairs(pairs), strict=True)
        ):
            with self.subTest(case=index):
                self.assertEqual([call["literal"] for call in calls], [timeout, timeout])
                self.assertEqual(len(problems), 2, problems)
                for problem in problems:
                    self.assertIn(f"rose from 5000 to {timeout} ms", problem)

    def test_activity_fixture_rejects_one_ms_above_each_ceiling(self):
        hooks = (
            (
                _PROCESS_PATH,
                'import { beforeEach, describe } from "bun:test";\n'
                + _process_fixture_wrapper('describe("", () => { beforeEach(async () => {}, 30_001); });'),
                '["","beforeEach",1]',
            ),
            (
                _PROCESS_PATH,
                'import { afterEach, describe } from "bun:test";\n'
                + _process_fixture_wrapper('describe("", () => { afterEach(async () => {}, 30_001); });'),
                '["","afterEach",1]',
            ),
            (
                _DEPLOYS_PATH,
                'import { beforeAll } from "bun:test";\n'
                "beforeAll(async () => {}, 20_001);",
                '["beforeAll",1]',
            ),
        )
        cases = [
            (file, key, state, base, source)
            for file, source, key in hooks
            for state, base in (("new", ""), ("over ceiling at base", source))
        ]
        pairs = [(file, base, source) for file, _, _, base, source in cases]
        for (file, key, state, _, _), comparison in zip(cases, self.compare_activity_pairs(pairs), strict=True):
            with self.subTest(file=file, key=key, state=state):
                self.assert_activity_timeout_refused(file, comparison, "hook", key)

    def test_activity_process_fixture_does_not_raise_behavior_row_budget(self):
        base = _PROCESS_BASE + _PROCESS_FIXTURES
        raised = base.replace("}, processRowMs);", "}, 20_001);")
        comparison = self.compare_activity(_PROCESS_PATH, base, raised)
        self.assert_activity_timeout_refused(_PROCESS_PATH, comparison, "row", '["name",1]')

    def test_activity_row_cannot_use_a_hook_budget_with_the_same_key(self):
        source = (
            'import { describe, test } from "bun:test";'
            + _process_fixture_wrapper('describe("", () => { test("beforeEach", async () => {}, 30_000); });')
        )
        comparison = self.compare_activity(_PROCESS_PATH, "", source)
        self.assert_activity_timeout_refused(_PROCESS_PATH, comparison, "row", '["","beforeEach",1]')

    def test_activity_deploys_fixture_does_not_raise_default_behavior_row_budget(self):
        at_default = _DEPLOYS_FIXTURE.replace(_DEPLOYS_ROW, _DEPLOYS_ROW.replace("});", "}, 5_000);"))
        raised = at_default.replace("5_000", "5_001")
        accepted, refused = self.compare_activity_pairs([
            (_DEPLOYS_PATH, _DEPLOYS_FIXTURE, at_default),
            (_DEPLOYS_PATH, at_default, raised),
        ])
        self.assertEqual(accepted[1], [])
        key = json.dumps([_DEPLOYS_CASE, 1], separators=(",", ":"))
        self.assert_activity_timeout_refused(_DEPLOYS_PATH, refused, "row", key)

    def test_activity_fixture_reduction_cannot_be_raised_again_below_the_ceiling(self):
        reduced = _DEPLOYS_FIXTURE.replace("20_000", "19_998")
        raised = reduced.replace("19_998", "19_999")
        accepted, refused = self.compare_activity_pairs([
            (_DEPLOYS_PATH, _DEPLOYS_FIXTURE, reduced),
            (_DEPLOYS_PATH, reduced, raised),
        ])
        self.assertEqual(accepted[1], [])
        self.assert_activity_timeout_refused(_DEPLOYS_PATH, refused, "hook", '["beforeAll",1]')

    def test_unrelated_helper_keeps_the_stale_grant_check(self):
        path = "test/control.test.ts"
        imports = 'import { test } from "bun:test";\n'
        sources = {
            "before": 'test("retired", () => {});',
            "plain replacement": 'test("another case", () => {});',
            "helper replacement": 'function register() { test("another case", () => {}); } register();',
            "table replacement": 'test.each([1, 2])("%i", () => {});',
        }
        parsed = self.parse({name: [path, imports + text] for name, text in sources.items()})
        grant = (path, "retired")
        previous = parsed["before"]["staticRows"]
        self.assertEqual(previous, [list(grant)])
        self.assertEqual(stale_source_rows(previous, previous, [grant]), [])
        table_rows = literal_rows(parsed["table replacement"])
        self.assertIsNone(table_rows)
        self.assertEqual(stale_source_rows(previous, table_rows, [grant]), [])
        for case in ("plain replacement", "helper replacement"):
            with self.subTest(case=case):
                current = parsed[case]["staticRows"]
                self.assertEqual(stale_source_rows(previous, current, [grant]), [grant])
                self.assertEqual(current, [[path, "another case"]])

    def test_new_unrelated_row_preserves_opaque_helper_comparison(self):
        imports = 'import { test } from "bun:test";\n'
        helper = '(() => { test("legacy", () => {}, 20_000); })();'
        head = imports + 'test("another case", () => {});\n' + helper
        calls, problems = self.compare_activity("test/control.test.ts", imports + helper, head)
        self.assertEqual([(call["kind"], call["literal"]) for call in calls], [("row", None), ("row", 20_000)])
        self.assertEqual(problems, [])

    def test_unrelated_suite_insertion_preserves_existing_row_timeout(self):
        path = "test/control.test.ts"
        imports = 'import { describe, test } from "bun:test";\n'
        row = 'test("one", () => {}, 20_000);'
        unrelated = 'describe("new", () => { test("two", () => {}); });'
        pairs = []
        for declaration, registration in (
            ("", row),
            (f"function register() {{ {row} }}", "register();"),
            ("const limit = 20_000;", row.replace("20_000", "limit")),
        ):
            prefix = imports + declaration
            suite = f'describe("a", () => {{ {registration} }});'
            pairs.extend((
                (path, prefix + suite, prefix + unrelated + suite),
                (path, prefix + suite, prefix + suite + unrelated),
            ))
        for index, (calls, problems) in enumerate(self.compare_activity_pairs(pairs)):
            with self.subTest(case=index):
                self.assertCountEqual([call["resolved"] for call in calls], [None, 20_000])
                self.assertEqual(problems, [])

    def test_unrelated_suite_insertion_preserves_opaque_call(self):
        path = "test/control.test.ts"
        prefix = """
            import { describe, test } from "bun:test";
            export function publish(name: string) { test(name, () => {}, 20_000); }
            const actions = Object.assign({}, { publish });
        """
        suite = 'describe("shipping", () => { actions.publish("high"); test("low", () => {}, 5_000); });'
        earlier = 'describe("earlier", () => {});'
        parsed = self.parse({"base": [path, prefix + suite], "head": [path, prefix + earlier + suite]})
        before, after = parsed["base"], parsed["head"]
        problems = list(after["problems"])
        compare_sources(
            path, before["calls"], after["calls"], [("", 30_000, 30_000)], {}, problems,
        )
        self.assertEqual([call["literal"] for call in after["calls"]], [20_000, 5_000])
        self.assertEqual(problems, [])

    def test_unrelated_row_removal_preserves_exported_computed_row(self):
        path = "test/control.test.ts"
        retained = """
            import { test } from "bun:test";
            export function row(name: string) { test(name, () => {}, 20_000); }
            row("kept");
        """
        retired = 'test("retired", () => {}, 1_000);'
        parsed = self.parse({"base": [path, retained + retired], "head": [path, retained]})
        before, after = parsed["base"], parsed["head"]
        problems = list(after["problems"])
        compare_sources(
            path, before["calls"], after["calls"], [], {}, problems,
        )
        self.assertEqual([call["literal"] for call in after["calls"]], [20_000])
        self.assertEqual(problems, [])

    def test_unrelated_suite_removal_preserves_computed_row(self):
        path = "test/control.test.ts"
        imports = 'import { describe, test } from "bun:test";\n'
        helper = 'export function register(name: string) { test(name, () => {}, 20_000); }\n'
        retired = 'describe("retired", () => { test("low", () => {}, 1_000); });'
        sources = {}
        for name, setup, call in (
            ("known", "", 'register("one");'),
            ("unresolved", "const actions = Object.assign({}, { register });", 'actions.register("one");'),
        ):
            prefix = imports + helper + setup
            retained = f'describe("retained", () => {{ {call} }});'
            sources[name + " base"] = [path, prefix + retired + retained]
            sources[name + " head"] = [path, prefix + retained]
        parsed = self.parse(sources)
        for name in ("known", "unresolved"):
            with self.subTest(caller=name):
                before, after = parsed[name + " base"], parsed[name + " head"]
                problems = list(after["problems"])
                compare_sources(
                    path, before["calls"], after["calls"], [], {}, problems,
                )
                self.assertEqual([call["literal"] for call in after["calls"]], [20_000])
                self.assertEqual(problems, [])

    def test_opaque_describe_callback_preserves_the_prototype_literal_census(self):
        path = "test/control.test.ts"
        imports = 'import { describe, test } from "bun:test";\n'
        previous = imports + 'describe("suite", () => { test("case", () => {}); });'
        current = imports + """
            import { install } from "./shared.js";
            describe("suite", install);
            test("another case", () => {});
        """
        parsed = self.parse({"base": [path, previous], "head": [path, current]})
        case = (path, "suite", "case")
        self.assertEqual(parsed["base"]["staticRows"], [list(case)])
        self.assertEqual([call["kind"] for call in parsed["head"]["calls"]], ["row"])
        self.assertEqual(parsed["head"]["staticRows"], [[path, "another case"]])
        self.assertEqual(stale_source_rows(parsed["base"]["staticRows"], parsed["head"]["staticRows"], [case]), [case])

    def test_cli_literal_and_toml_types(self):
        self.assertEqual(command_timeout(["--timeout", "20000"]), 20_000)
        for args in (["--timeout=61000"], ["--timeout=$WAIT"], ["--rerun-each", "2"], ["--retry=1"]):
            with self.assertRaises(ValueError):
                command_timeout(args)
        with self.assertRaisesRegex(ValueError, "integer literal"):
            dict(config_values({"bunfig.toml": '[test]\ntimeout="20000"'}))

    def test_timed_service_command_checks_the_public_arguments(self):
        public, service, runner = ("//pkg:rows", "//pkg:rows_service", "//pkg:rows_run")
        for timeout in ("60000", "60001"):
            with self.subTest(timeout=timeout):
                args = ["$(rlocationpath @bun//:bun)", "members", "pkg",
                        "--junit", "--", "bun", "test", f"--timeout={timeout}"]
                records = [
                    (public, "timed_service_test", [("args", args), ("service", [service])]),
                    (service, "service_test_binary", [("args", [*args[:-1], "--timeout=50000"]), ("test", [runner])]),
                    (runner, "sh_binary", []),
                ]
                graph = RuleGraph(json.dumps({"type": "RULE", "rule": {
                    "name": name, "ruleClass": kind, "attribute": [
                        {"name": key, "stringListValue": values} for key, values in attributes
                    ],
                }}) for name, kind, attributes in records)
                problems = []
                label, directory, words = next(iter(graph_commands(graph, {}, problems)))
                self.assertEqual((label, directory, problems), (public, "pkg", []))
                if timeout == "60000":
                    self.assertEqual(command_timeout(words), 60_000)
                else:
                    with self.assertRaisesRegex(ValueError, "exceeds 60000"):
                        command_timeout(words)

    def test_graph_launch_uses_bazel_argv_words(self):
        args = ["$(rlocationpath @bun//:bun)", "members", "pkg", "--junit", "--"]
        words = ["-t\t'one case'", r'"^a\w+ `(x)` #literal$$"', r"one\'s", "''", "line\nbreak"]
        expected = ["-t", "one case", r"^a\w+ `(x)` #literal$", "one's", "", "line\nbreak"]
        manifest = {"pkg/package.json": '{"scripts":{"rows":"bun test ./phase.test.ts"}}'}

        def commands(records):
            graph = RuleGraph(json.dumps({"type": "RULE", "rule": {
                "name": label, "ruleClass": "sh_test",
                "attribute": [{"name": "args", "stringListValue": [*args, *command]}],
            }}) for label, command in records)
            problems = []
            return list(graph_commands(graph, manifest, problems)), problems

        for command, prefix in ((["bun", "test"], []), (["bun", "run", "rows"], ["./phase.test.ts"])):
            with self.subTest(command=command):
                self.assertEqual(commands([("//pkg:valid", [*command, *words])]),
                                 ([("//pkg:valid", "pkg", [*prefix, *expected])], []))

        for operand in ("'open", "incomplete\\", "$(location //pkg:filter)"):
            with self.subTest(operand=operand):
                result, problems = commands([
                    ("//pkg:invalid", ["bun", "test", "-t", operand]),
                    ("//pkg:valid", ["bun", "test", "./phase.test.ts"]),
                ])
                self.assertEqual(result, [("//pkg:valid", "pkg", ["./phase.test.ts"])])
                self.assertEqual(len(problems), 1, problems)
                self.assertTrue(problems[0].startswith("UNKNOWN:"))
                self.assertIn("//pkg:invalid", problems[0])

    def test_row_alias_and_restored_default(self):
        imports = 'import {test as row} from "bun:test";'
        base = imports + "row('legacy', () => {}, {timeout: 1000});"
        self.assertEqual(self.compare(base, "\n\n" + base), [])
        for operand in ("", ", 2000", ", delay()", ", {retry: 1}"):
            self.assertTrue(self.compare(base, imports + f"row('legacy', () => {{}}{operand});"))

    def test_literal_on_a_direct_dynamic_import(self):
        source = 'const { test: row } = await import("bun:test"); row("legacy", () => {}, 5000);'
        self.assertEqual(self.compare(source, source), [])
        self.assertIn("timeout rose from 5000 to 6000", self.compare(source, source.replace("5000", "6000"))[0])

    def test_default_and_namespace_hook(self):
        imports = 'import * as runner from "bun:test";'
        hook = "runner.beforeAll(() => {}"
        base = imports + hook + "); runner.setDefaultTimeout(5000);"
        clean = imports + hook + ", 120_000); runner.setDefaultTimeout(4000);"
        self.assertEqual(self.compare(base, clean), [])
        self.assertIn("rose", self.compare(base, clean.replace("120_000", "120_001"))[0])
        self.assertIn("rose", self.compare(base, clean.replace("4000", "6000"))[0])
        self.assertIn("literal", self.compare(base, clean.replace("4000", "guard"))[0])

    def test_options_first_and_bootstrap_measurement(self):
        imports = 'import {test as row} from "bun:test";'
        base = imports + "row('legacy', {timeout: external()}, () => {});"
        clean = base.replace("external()", "90000")
        measured = {("test/control.test.ts", "row", "external()"): 90_000}
        self.assertIn("rose", self.compare(base, clean)[0])
        self.assertEqual(self.compare(base, clean, measured), [])
        self.assertIn("rose", self.compare(base, clean.replace("90000", "90001"), measured)[0])
        self.assertIn("retries", self.compare(base, clean.replace("timeout: 90000", "retry: 1"), measured)[0])

    def test_spread_clock_migrates_without_reidentifying_hook(self):
        base = 'import {beforeAll} from "bun:test"; import {rowWithLimit} from "./test-limit";'
        base += "beforeAll(...rowWithLimit(() => {}, PARSER_BUILD));"
        clean = base.replace("rowWithLimit", "onScenarioClock").replace("...", "")
        clean = clean.replace("PARSER_BUILD));", "PARSER_BUILD), 965_000);")
        measured = {("test/control.test.ts", "hook", "rowWithLimit(PARSER_BUILD)"): 965_000}
        self.assertEqual(self.compare(base, clean, measured), [])
        self.assertIn("rose", self.compare(base, clean.replace("965_000", "965_001"), measured)[0])
        self.assertIn("literal", self.compare(clean, base)[0])

    def test_hook_body_edit_keeps_its_position_and_budget(self):
        imports = 'import { beforeAll, describe } from "bun:test";'
        base = imports + "describe('suite', () => {beforeAll(setup, 730_000); beforeAll(warm, 2000);});"
        edited = base.replace("beforeAll(setup,", "beforeAll(() => { record(); setup(); },")
        self.assertEqual(self.compare(base, edited), [])
        self.assertIn("rose", self.compare(base, edited.replace("730_000", "730_001"))[0])

    def test_table_literal_preserves_but_cannot_raise_old_timeout(self):
        imports = 'import { test as row } from "bun:test";'
        old = imports + "row.each([{name: 'one'}, {name: 'two'}])('$name', () => {});"
        bounded = old.replace("() => {}", "() => {}, 120_000")
        self.assertEqual(self.compare(old, bounded), [])
        raised = bounded.replace("120_000", "120_001")
        self.assertIn("rose", self.compare(bounded, raised)[0])
        self.assertIn("rose", self.compare(imports, bounded)[0])

    def test_first_comparison_uses_exact_audited_table_site_and_ceiling(self):
        imports = 'import { test } from "bun:test";'
        base = imports + "test.each([{name: 'one'}])('old $name', () => {});"
        bounded = base.replace("old $name", "case $name").replace("() => {}", "() => {}, 266_000")
        measured = {("case $name", "each", 1): 266_000}
        self.assertEqual(self.compare(base, bounded, table_bounds=measured), [])
        self.assertIn("rose", self.compare(base, bounded.replace("266_000", "266_001"), table_bounds=measured)[0])
        self.assertIn("rose", self.compare(base, bounded.replace("case $name", "other $name"), table_bounds=measured)[0])
        helper = imports + f'function install() {{ {bounded.removeprefix(imports)} }} install();'
        problems = self.compare(base, helper, table_bounds=measured)
        self.assertEqual(len(problems), 1, problems)
        self.assertIn("rose", problems[0])
        tightened = bounded.replace("266_000", "265_000")
        self.assertIn("rose", self.compare(tightened, bounded)[0])

    def test_unrelated_shadowed_function_is_not_a_test(self):
        imports = 'import {test as row} from "bun:test";'
        source = imports + "function f(row: Function) { row('unrelated', () => {}, external()); }"
        self.assertEqual(self.compare(imports, source), [])

    def test_worker_default_from_command_preloads(self):
        directory = "packages/pi-legion"
        config = {f"{directory}/bunfig.toml": '[test]\npreload=["./worker-clock.ts"]'}
        paths = preload_paths(directory, ["--parallel=4", "--preload=./extra.ts"], config, {})
        self.assertEqual(paths, (f"{directory}/worker-clock.ts", f"{directory}/extra.ts"))
        source = 'import {isParallelWorker as worker} from "@legion/test-fixtures/deadline";'
        source += 'import {setDefaultTimeout} from "bun:test"; if (worker()) { setDefaultTimeout(60000); }'
        compiler = (
            Path(os.environ["TEST_SRCDIR"], os.environ["BUN_TIMEOUT_TYPESCRIPT_RUNFILE"])
            if "BUN_TIMEOUT_TYPESCRIPT_RUNFILE" in os.environ
            else Path(os.environ["BUN_TIMEOUT_TYPESCRIPT"])
        )
        scanned = parse_sources({"p": [paths[0], source]}, compiler)
        problems = []
        self.assertEqual(inherited_default(["--parallel=4"], 5_000, paths, {paths[0]: "p"}, scanned, problems), 60_000)
        self.assertEqual(inherited_default([], 5_000, paths, {paths[0]: "p"}, scanned, problems), 5_000)
        self.assertEqual(inherited_default(["--parallel=4"], 5_000, (), {paths[0]: "p"}, scanned, problems), 5_000)
        self.assertEqual(problems, [])
        changed = source.replace("60000", "60001")
        self.assertNotEqual(changed, source)
        self.assertIn("rose", self.compare(source, changed)[0])

        imports = 'import {setDefaultTimeout} from "bun:test"; '
        branches = (
            ("if ((true)) { setDefaultTimeout(55000); }", 55_000),
            ("if (false) { setDefaultTimeout(55000); }", 5_000),
            ("if (false) {} else { setDefaultTimeout(55000); }", 55_000),
            ("if (true) {} else { setDefaultTimeout(55000); }", 5_000),
            ('if (process.env.USE_LONG_TIMEOUT) { setDefaultTimeout(55000); }', 5_000),
        )
        for branch, expected in branches:
            with self.subTest(branch=branch):
                scanned = parse_sources({"p": [paths[0], imports + branch]}, compiler)
                self.assertEqual(
                    inherited_default(["--parallel=4"], 5_000, paths, {paths[0]: "p"}, scanned, problems),
                    expected,
                )
        self.assertEqual(problems, [])

    def test_candidate_keeps_only_selected_unchanged_legacy_preload_defaults(self):
        path = "packages/pi-legion/worker-clock.ts"
        prior = 'import {setDefaultTimeout} from "bun:test"; const bound = 300000; setDefaultTimeout(bound);'
        changed = prior.replace("300000", "400000")
        conditional = prior.replace("setDefaultTimeout(bound);", "if (flag) { setDefaultTimeout(bound); }")
        self.assertNotEqual(changed, prior)
        self.assertNotEqual(conditional, prior)
        compiler = (
            Path(os.environ["TEST_SRCDIR"], os.environ["BUN_TIMEOUT_TYPESCRIPT_RUNFILE"])
            if "BUN_TIMEOUT_TYPESCRIPT_RUNFILE" in os.environ
            else Path(os.environ["BUN_TIMEOUT_TYPESCRIPT"])
        )
        words, preloads = ["--parallel=4"], [path]
        for candidate, previously_selected, expected in (
            (prior, True, 300_000),
            (changed, True, 5_000),
            (prior, False, 5_000),
            (conditional, False, 5_000),
        ):
            with self.subTest(candidate=candidate, previously_selected=previously_selected):
                inputs, before, after = syntax_inputs({path}, {path: prior}, {path: candidate})
                scanned = parse_sources(inputs, compiler)
                problems = []
                self.assertEqual(inherited_default(words, 5_000, preloads, before, scanned, problems, historical=True), 300_000)
                self.assertEqual(
                    inherited_default(
                        words, 5_000, preloads, after, scanned, problems, base_preload_ids=before if previously_selected else {},
                    ),
                    expected,
                )
                expected_problem = f"{path}:1: Bun preload timeout must be a positive integer literal, got bound"
                self.assertEqual(problems, [expected_problem] if expected == 5_000 else [])

    def test_new_or_changed_computed_defaults_still_require_literals(self):
        imports = 'import {setDefaultTimeout} from "bun:test";'
        prior = imports + "const bound = 300000; setDefaultTimeout(bound);"
        self.assertEqual(self.compare(prior, prior), [])
        for base, head in ((imports, prior), (prior, prior.replace("300000", "400000"))):
            with self.subTest(base=base, head=head):
                self.assertNotEqual(base, head)
                problems = self.compare(base, head)
                self.assertEqual(len(problems), 1, problems)
                self.assertIn("timeout must be a positive integer literal", problems[0])

    def test_source_only_comparison_uses_base_target_preload_selection(self):
        compiler = (
            Path(os.environ["TEST_SRCDIR"], os.environ["BUN_TIMEOUT_TYPESCRIPT_RUNFILE"])
            if "BUN_TIMEOUT_TYPESCRIPT_RUNFILE" in os.environ
            else Path(os.environ["BUN_TIMEOUT_TYPESCRIPT"])
        ).resolve()
        target, path = "//test:control", "test/control.test.ts"
        args = ["$(rlocationpath @bun//:bun)", "members", "test", "--junit", "--", "bun", "test", "--parallel=4"]

        def command_graph(command, label=target):
            return RuleGraph([json.dumps({"type": "RULE", "rule": {
                "name": label, "ruleClass": "sh_test", "ruleInput": ["//test:control.test.ts"],
                "attribute": [{"name": "args", "stringListValue": command}],
            }})])

        def findings(candidate, previous, *, base="HEAD"):
            problems = []
            check(candidate, base, previous, problems)
            return problems

        def replace_source(name, text):
            file = Path(name)
            self.assertNotEqual(file.read_text(), text)
            file.write_text(text)

        old_graph = command_graph(args)
        preload_args = ["--preload=./conditional-clock.ts", "--preload=./worker-clock.ts"]
        graph = command_graph([*args, *preload_args])
        with (
            TemporaryDirectory(dir=os.environ.get("TEST_TMPDIR")) as directory,
            contextlib.chdir(directory),
            mock.patch.dict(os.environ, {"GITHUB_ACTIONS": "false"}),
        ):
            local_compiler = Path("node_modules/typescript/lib/typescript.js")
            local_compiler.parent.mkdir(parents=True)
            local_compiler.symlink_to(compiler)
            files = {
                "bazel/casecap/bun_timeouts.py": "",
                "bazel/test-case-exceptions.tsv": "",
                "test/BUILD.bazel": (
                    'bun_test(name="control", script="", bun_args=["--parallel=4"] + '
                    '(["--preload=./conditional-clock.ts", "--preload=./worker-clock.ts"] '
                    'if glob(["enable-clock.txt"], allow_empty=True) else []) + '
                    '(["--preload=./literal-clock.ts"] if glob(["enable-literal-clock.txt"], allow_empty=True) else []))\n'
                ),
                "test/bunfig.toml": '[test]\npreload = ["./setup.ts"]\n',
                "test/worker-clock.ts": 'import {setDefaultTimeout} from "bun:test"; const bound = 300000; setDefaultTimeout(bound);',
                "test/conditional-clock.ts": (
                    'import {setDefaultTimeout} from "bun:test"; const bound = 50_000;'
                    'if (true) { setDefaultTimeout(bound); }'
                ),
                "test/literal-clock.ts": 'import {setDefaultTimeout} from "bun:test"; if (true) { setDefaultTimeout(55_000); }',
                "test/setup.ts": "export const fixture = 1;\n",
                path: 'import {test} from "bun:test";\ntest("existing row", () => {});\n',
            }
            for name, contents in files.items():
                file = Path(name)
                file.parent.mkdir(parents=True, exist_ok=True)
                file.write_text(contents)
            subprocess.run(["git", "init", "-q", "--template="], check=True)
            subprocess.run(["git", "add", "--", *files], check=True)
            commit = [
                "git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
                "-c", "core.hooksPath=/dev/null", "commit", "-qm", "comparison base", "--no-gpg-sign",
            ]
            subprocess.run(commit, check=True)
            literal_enable = Path("test/enable-literal-clock.txt")
            literal_enable.touch()
            subprocess.run(["git", "add", "--", literal_enable], check=True)
            literal_graph = command_graph([*args, "--preload=./literal-clock.ts"])
            self.assertNotEqual(literal_graph.values(target, "args"), old_graph.values(target, "args"))
            self.assertEqual(
                subprocess.check_output(["git", "diff", "--name-only", "HEAD", "--"], text=True).splitlines(),
                [literal_enable.as_posix()],
            )
            with self.subTest(case="constant-true literal preload"):
                self.assertIn(
                    f"{target}: inherited Bun default rose from 5000 to 55000 ms",
                    findings(literal_graph, old_graph),
                )
            literal_enable.unlink()
            subprocess.run(["git", "add", "-u", "--", literal_enable], check=True)

            enable = "test/enable-clock.txt"
            Path(enable).touch()
            subprocess.run(["git", "add", "--", enable], check=True)

            self.assertNotEqual(graph.values(target, "args"), old_graph.values(target, "args"))
            self.assertEqual(
                subprocess.check_output(["git", "diff", "--name-only", "HEAD", "--"], text=True).splitlines(),
                [enable],
            )
            errors = findings(graph, old_graph)
            self.assertIn(
                "test/worker-clock.ts:1: Bun preload timeout must be a positive integer literal, got bound",
                errors,
            )
            self.assertIn(
                "test/conditional-clock.ts:1: Bun preload timeout must be a positive integer literal, got bound",
                errors,
            )

            replace_source(path, files[path] + 'test("new row", () => {}, 55000);\n')
            self.assertIn("timeout rose from 5000 to 55000 ms", "\n".join(findings(graph, old_graph)))

            build = Path("test/BUILD.bazel")
            replace_source(build, files[build.as_posix()].replace('name="control"', 'name="renamed"'))
            replace_source(path, files[path].replace('() => {});', '() => {}, 55000);'))
            renamed_graph = command_graph([*args, *preload_args], "//test:renamed")
            self.assertIn('["existing row",1]: timeout rose from 5000 to 55000 ms',
                          "\n".join(findings(renamed_graph, old_graph)))

            replace_source(build, 'bun_test(name="renamed", script="", bun_args=["--parallel=4", "--timeout=55000"])\n')
            replace_source(path, files[path].replace('"existing row"', '"fresh row"'))
            numeric_graph = command_graph([*args, "--timeout=55000"], "//test:renamed")
            output = io.StringIO()
            with contextlib.redirect_stdout(output):
                self.assertEqual(findings(numeric_graph, old_graph), [])
            self.assertIn("compared 1 commands and 4 registration sources", output.getvalue())

            build.write_text(files[build.as_posix()])

            subprocess.run(commit, check=True)
            Path(path).write_text(files[path])
            with self.subTest(case="local run without a comparison graph"):
                subprocess.run(["git", "diff", "--exit-code", "HEAD", "--"], check=True)
                output = io.StringIO()
                with contextlib.redirect_stdout(output):
                    self.assertEqual(findings(graph, None, base=None), [])
                self.assertIn("compared 1 commands and 4 registration sources", output.getvalue())
                replace_source(path, files[path] + 'const limit = 55000; test("unreviewed row", () => {}, limit);\n')
                self.assertIn('["unreviewed row",1]: timeout must be a positive integer literal, got limit',
                              "\n".join(findings(graph, None, base=None)))

            replace_source(path, files[path] + 'test("new row", () => {}, 55000);\n')
            output = io.StringIO()
            with contextlib.redirect_stdout(output):
                self.assertEqual(findings(graph, graph), [])
            self.assertIn("compared 1 commands and 1 changed registration sources", output.getvalue())
            replace_source("test/setup.ts", "export const fixture = 2;\n")
            output = io.StringIO()
            with contextlib.redirect_stdout(output):
                self.assertEqual(findings(graph, graph), [])
            self.assertIn("compared 1 commands and 4 registration sources", output.getvalue())

            preload = Path("test/worker-clock.ts")
            replace_source(preload, files[preload.as_posix()].replace("300000", "400000"))
            errors = "\n".join(findings(graph, graph))
            self.assertIn("test/worker-clock.ts:1: Bun default", errors)
            self.assertIn("timeout must be a positive integer literal, got bound", errors)
            self.assertIn("timeout rose from 50000 to 55000 ms", errors)

    def test_replay_receipts_use_the_trusted_parallel_worker_default(self):
        compiler = (
            Path(os.environ["TEST_SRCDIR"], os.environ["BUN_TIMEOUT_TYPESCRIPT_RUNFILE"])
            if "BUN_TIMEOUT_TYPESCRIPT_RUNFILE" in os.environ
            else Path(os.environ["BUN_TIMEOUT_TYPESCRIPT"])
        ).resolve()
        package = "packages/pi-legion"
        target = f"//{package}:bun_test_replay"
        entry = "scripts/skill-scenarios/replay-writes.test.ts"
        path = f"{package}/{entry}"
        second = "scripts/skill-scenarios/second.test.ts"
        second_path = f"{package}/{second}"
        arguments = ["--parallel=4", entry, second]
        preload = f"{package}/test-timeout-preload.ts"
        graph = RuleGraph([json.dumps({"type": "RULE", "rule": {
            "name": target, "ruleClass": "sh_test", "ruleInput": [f"//{package}:{name}" for name in (entry, second)],
            "attribute": [{"name": "args", "stringListValue": [
                "$(rlocationpath @bun//:bun)", "members", package, "--junit", "--",
                "bun", "test", *arguments,
            ]}],
        }})])
        original = 'import {test} from "bun:test";\ntest("existing replay", () => {});\n'
        recorder = {
            "bazel/bun/registration-mode.sh": "#!/usr/bin/env bash\n",
            "bazel/bun/registrations.ts": "export {};\n",
        }
        files = {
            "bazel/casecap/bun_timeouts.py": "",
            "bazel/test-case-exceptions.tsv": "",
            f"{package}/bunfig.toml": '[test]\npreload = ["./test-timeout-preload.ts"]\n',
            preload: (
                'import {setDefaultTimeout} from "bun:test";\n'
                'import {isParallelWorker} from "@legion/test-fixtures/deadline";\n'
                'const GUARD_MS = 300_000;\nif (isParallelWorker()) setDefaultTimeout(GUARD_MS);\n'
            ),
            path: original,
            second_path: 'import {test} from "bun:test";\ntest("second replay", () => {});\n',
            **recorder,
        }
        recorder_digest = hashlib.sha256(b"\0".join(text.encode() for text in recorder.values())).hexdigest()
        label_digest = hashlib.sha256(target.encode()).hexdigest()

        def revision(ref):
            return subprocess.check_output(["git", "rev-parse", ref], text=True).strip()

        def commit():
            subprocess.run(["git", "add", "--", *files], check=True)
            subprocess.run([
                "git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
                "-c", "core.hooksPath=/dev/null", "commit", "-qm", "replay rows", "--no-gpg-sign",
            ], check=True)

        def bind(side, ref, rows):
            relative = f"{side}/{label_digest}.json"
            (bundle / side).mkdir(exist_ok=True)
            records = [
                {"entry": path, "kind": "row", "name": name, "suite": [], "occurrence": 1,
                 "site": [path, line, 1], "caller": None, "operand": operand, "default": 300_000,
                 "timeout": timeout, "preload": False}
                for line, name, operand, timeout in rows
            ]
            records.append({**records[0], "entry": second_path, "name": "second replay", "site": [second_path, 2, 1]})
            launch = {"target": target, "bun": "1.4.4", "directory": package, "arguments": arguments,
                      "entries": [path, second_path]}
            defaults = [{"entry": name, "worker": True,
                         "setters": [{"site": [preload, 4, 25], "preload": True, "timeout": 300_000, "position": 0}]}
                        for name in launch["entries"]]
            content = json.dumps({**launch, "format": 2, "scopes": [], "rows": records, "defaults": defaults}).encode()
            (bundle / relative).write_bytes(content)
            tree = revision(f"{ref}^{{tree}}")
            discovery = json.dumps({**launch, "format": 1}).encode()
            selected = f"{side}/{label_digest}.discovery.json"
            (bundle / selected).write_bytes(discovery)
            invocation = str(uuid4())
            registration = str(uuid4())
            discovery_binding = {"file": selected, "digest": hashlib.sha256(discovery).hexdigest(),
                                 "side": side, "snapshot": tree, "invocation": invocation}
            write_build_events(
                bundle / f"{side}.discovery.bep.json", invocation, bundle,
                {target: {"name": "test.outputs/discovery.json", "digest": discovery_binding["digest"]}},
                metadata={"LEGION_BUN_DISCOVERY": json.dumps([side, tree, registration, None],
                                                             sort_keys=True, separators=(",", ":"))},
            )
            return {"snapshot": tree, "side": side, "invocation": registration,
                    "discovery_invocation": invocation, "recorder_digest": recorder_digest,
                    "targets": {target: {"file": relative, "digest": hashlib.sha256(content).hexdigest(),
                                         "discovery": discovery_binding}}}

        with TemporaryDirectory(dir=os.environ.get("TEST_TMPDIR")) as directory, contextlib.chdir(directory):
            bundle = Path(directory, "receipts")
            bundle.mkdir()
            local_compiler = Path("node_modules/typescript/lib/typescript.js")
            local_compiler.parent.mkdir(parents=True)
            local_compiler.symlink_to(compiler)
            for name, text in files.items():
                fixture = Path(name)
                fixture.parent.mkdir(parents=True, exist_ok=True)
                fixture.write_text(text)
            subprocess.run(["git", "init", "-q", "--template="], check=True)
            commit()
            base = revision("HEAD")
            existing = (2, "existing replay", None, 300_000)
            before = bind("base", base, [existing])
            for argument, operand, timeout, expected in (
                ("", None, 300_000, []),
                (", 300_001", 300_001, 300_001,
                 [f"{path}:3: Bun case new replay in {target}: timeout rose from 300000 to 300001 ms"]),
            ):
                with self.subTest(operand=operand):
                    Path(path).write_text(original + f'test("new replay", () => {{}}{argument});\n')
                    commit()
                    after = bind("head", "HEAD", [existing, (3, "new replay", operand, timeout)])
                    (bundle / "manifest.json").write_text(json.dumps({"format": 2, "base": before, "head": after}))
                    problems = []
                    output = io.StringIO()
                    with mock.patch.dict(os.environ, {
                        "GITHUB_ACTIONS": "false", "LEGION_BUN_RECEIPTS": str(bundle),
                        "LEGION_BUN_RECEIPT_SIDE": "head",
                    }), contextlib.redirect_stdout(output):
                        os.environ.pop("LEGION_BUN_RECEIPT_PACKAGES", None)
                        check(graph, base, graph, problems)
                    self.assertIn("compared 1 base and 1 head receipts", output.getvalue(), problems)
                    self.assertEqual(problems, expected)

    def test_default_changes_bind_source_phase_and_new_rows_use_its_prior_limit(self):
        entries = ["pkg/first.test.ts", "pkg/second.test.ts"]
        preload = "pkg/prepare.ts"
        target = "//pkg:test"
        arguments = ["--parallel=2", "./first.test.ts", "./second.test.ts"]
        sources = {entry: 'import {test} from "bun:test";\ntest("current", () => {});\n'
                   for entry in entries}
        sources[preload] = dedent("""\
            import { beforeAll, afterEach, setDefaultTimeout } from "bun:test";
            beforeAll(() => {}, 5000);
            setDefaultTimeout(300000);
            """)
        after = dict(sources)
        after[preload] = sources[preload].replace("setDefaultTimeout(", "afterEach(() => {}, 20000);\nsetDefaultTimeout(")
        after[preload] += "afterEach(() => {}, 20000);\n"
        after[entries[0]] += 'test("new inherited", () => {});\n'

        def registration(entry, kind, name, site, preload_row, default, operand=None):
            return {"entry": entry, "kind": kind, "name": name, "site": site, "caller": None, "suite": [],
                    "occurrence": 1, "preload": preload_row, "default": default, "operand": operand,
                    "timeout": default if operand is None else operand}

        def observe(head):
            rows, defaults = [], []
            for entry in entries:
                rows.append(registration(entry, "hook", "beforeAll", [preload, 2, 1], True, 5000, 5000))
                if head:
                    rows.append(registration(entry, "hook", "afterEach", [preload, 3, 1], True, 5000, 20000))
                    late = registration(entry, "hook", "afterEach", [preload, 5, 1], True, 300000, 20000)
                    rows.append({**late, "occurrence": 2})
                rows.append(registration(entry, "row", "current", [entry, 2, 1], False, 300000))
                if head and entry == entries[0]:
                    rows.append(registration(entry, "row", "new inherited", [entry, 3, 1], False, 300000))
                defaults.append({"entry": entry, "worker": True, "setters": [{
                    "site": [preload, 4 if head else 3, 1], "preload": True, "timeout": 300000,
                    "position": 2 if head else 1,
                }]})
            return {"format": 2, "target": target, "bun": "1.4.4", "directory": "pkg", "arguments": arguments,
                    "entries": entries, "scopes": [], "rows": rows, "defaults": defaults}

        before, head = observe(False), observe(True)
        inputs, before_ids, after_ids = syntax_inputs(sources.keys(), sources, after)
        scanned = self.parse(inputs)

        def timeline(receipt, ids):
            self.assertTrue(valid_receipt(receipt, target))
            return action_defaults(receipt, ("pkg", arguments), [preload], ids, scanned)

        prior = timeline(before, before_ids)
        current = timeline(head, after_ids)
        limits = phase_limits(prior, current, head)
        findings = compare_target(before, head, 300000, 300000, {}, {}, fallback_limits=limits)
        self.assertEqual(findings, [f"{preload}:3: Bun hook afterEach in {target}: timeout rose from 5000 to 20000 ms"])

        for location in (None, [preload, 6, 1]):
            with self.subTest(location=location):
                forged = deepcopy(head)
                forged["rows"][1].update(site=location, default=300000)
                forged["defaults"][0]["setters"][0]["position"] = 1
                with self.assertRaisesRegex(ValueError, "cannot establish registration order"):
                    timeline(forged, after_ids)

        with self.subTest(wrong_operand=True):
            forged = deepcopy(head)
            forged["rows"][1].update(operand=21000, timeout=21000)
            with self.assertRaisesRegex(ValueError, "registration operand"):
                timeline(forged, after_ids)

        for omitted in (False, True):
            with self.subTest(omitted=omitted):
                forged = deepcopy(head)
                forged["defaults"][0]["setters"][0]["position"] = 1
                if omitted:
                    forged["rows"].pop(1)
                    forged["rows"][1]["occurrence"] = 1
                else:
                    forged["rows"][1].update(site=[preload, 5, 1], default=300000)
                with self.assertRaisesRegex(ValueError, "committed hook registrations"):
                    timeline(forged, after_ids)

        for side, receipt, ids in (("base", before, before_ids), ("head", head, after_ids)):
            for change in ("omit", "insert", "site", "phase", "value", "position", "forged row default"):
                with self.subTest(side=side, change=change):
                    forged = deepcopy(receipt)
                    events = forged["defaults"][0]["setters"]
                    if change == "omit":
                        events.clear()
                    elif change == "insert":
                        events.append({**events[0], "site": [preload, 1, 1], "timeout": 42000})
                    elif change == "site":
                        events[0]["site"] = [preload, 1, 1]
                    elif change == "phase":
                        events[0]["preload"] = False
                    elif change == "value":
                        events[0]["timeout"] = 42000
                    elif change == "position":
                        events[0]["position"] = 0
                    else:
                        forged["rows"][0]["default"] = 42000
                    if change in {"omit", "insert", "value"}:
                        new_default = events[-1]["timeout"] if events else 5000
                        for row in forged["rows"]:
                            if row["entry"] == entries[0] and not row["preload"]:
                                row["default"] = row["timeout"] = new_default
                    with self.assertRaisesRegex(ValueError, "Bun default|different phase or order"):
                        timeline(forged, ids)

    def test_imported_leading_default_proves_one_phase_for_later_wrapped_rows(self):
        target, entry, helper = "//pkg:control", "pkg/phase.test.ts", "pkg/phase-default.ts"
        args = ["./phase.test.ts"]
        test_source = dedent("""\
            import { test } from "bun:test";
            import { configure, limit } from "./phase-default";
            configure(limit);
            function register() {
              test("retained", () => {});
            }
            register();
            """)
        helper_source = dedent("""\
            import { beforeEach, setDefaultTimeout } from "bun:test";
            export const limit = 30_000;
            export function configure(bound: number) {
              setDefaultTimeout(bound);
              let marker: number;
              beforeEach(() => { marker = 1; });
            }
            """)
        event = {"site": [helper, 4, 3], "position": 0, "preload": False, "timeout": 30000}
        hook = {"entry": entry, "site": [helper, 6, 3], "caller": [entry, 3, 1], "kind": "hook",
                "name": "beforeEach", "suite": [], "occurrence": 1, "preload": False,
                "operand": None, "default": 30000, "timeout": 30000}
        case = {**hook, "site": [entry, 5, 3], "caller": [entry, 7, 1], "kind": "row", "name": "retained"}
        observed = {"format": 2, "target": target, "bun": "1.4.4", "directory": "pkg", "arguments": args,
                    "entries": [entry], "scopes": [], "rows": [hook, case],
                    "defaults": [{"entry": entry, "worker": False, "setters": [event]}]}

        def phase_graph(include_helper):
            members = ["//pkg:phase.test.ts"]
            if include_helper:
                members.append("//pkg:phase-default.ts")
            return RuleGraph([json.dumps({"type": "RULE", "rule": {
                "name": target, "ruleClass": "sh_test", "ruleInput": members, "attribute": [],
            }})])

        def compare(source, module, receipt, *, include_helper=True):
            prior, head = {target: observed}, {target: receipt}
            before = {entry: test_source, helper: helper_source}
            current = {entry: source, helper: module}
            inputs, old_ids, new_ids = syntax_inputs(before.keys(), before, current,
                                                     positions=source_positions(prior, head))
            launch = {target: (("pkg", args), ())}
            return list(runtime_findings((prior, head), {target: (5000, 5000)}, (old_ids, launch), (new_ids, launch),
                                         self.parse(inputs), graphs=(phase_graph(True), phase_graph(include_helper))))

        self.assertEqual(compare(test_source, helper_source, deepcopy(observed)), [])
        for statement, include_helper, column in (
            ("configure(limit);", False, 1),
            ("if (process.env.ENABLE) configure(limit);", True, 25),
            ("configure(Number(process.env.LIMIT));", True, 1),
        ):
            with self.subTest(statement=statement, include_helper=include_helper):
                current = deepcopy(observed)
                current["rows"][0]["caller"] = [entry, 3, column]
                findings = compare(test_source.replace("configure(limit);", statement), helper_source, current,
                                   include_helper=include_helper)
                self.assertEqual(len(findings), 1, findings)
                self.assertTrue(findings[0].startswith(f"UNKNOWN: head {target}:"))
        later = helper_source.replace("  setDefaultTimeout(bound);\n", "").replace(
            "  beforeEach(() => { marker = 1; });", "  beforeEach(() => { marker = 1; });\n  setDefaultTimeout(bound);")
        reordered = deepcopy(observed)
        reordered["defaults"][0]["setters"][0].update(site=[helper, 6, 3], position=1)
        reordered["rows"][0].update(site=[helper, 5, 3], default=5000, timeout=5000)
        findings = compare(test_source, later, reordered)
        self.assertEqual(len(findings), 1, findings)
        self.assertTrue(findings[0].startswith(f"UNKNOWN: head {target}:"))

        competing = test_source.replace("{ test }", "{ test, setDefaultTimeout }").replace(
            "configure(limit);\n", "configure(limit);\nsetDefaultTimeout(10000);\n")
        current = deepcopy(observed)
        current["defaults"][0]["setters"].append(
            {"site": [entry, 4, 1], "position": 1, "preload": False, "timeout": 10000})
        current["rows"][1].update(site=[entry, 6, 3], caller=[entry, 8, 1], default=10000, timeout=10000)
        findings = compare(competing, helper_source, current)
        self.assertEqual(len(findings), 1, findings)
        self.assertTrue(findings[0].startswith(f"UNKNOWN: head {target}:"))

    def test_committed_source_preserves_only_proved_prior_registrations(self):
        target, entry = "//pkg:control", "pkg/phase.test.ts"
        args = ["./phase.test.ts"]
        graph = phase_fixture_graph(target, entry, args)
        launch = {target: (("pkg", args), ())}
        imports = 'import { describe, setDefaultTimeout, test } from "bun:test";\n'
        helper = 'let helper = "a";\n'
        statement = 'test("opaque", () => console.log(helper, "x"), 20000);\n'
        independent = 'test("new", () => {});\n'

        def row(line, name, *, default=5000, operand=None):
            return {"entry": entry, "site": [entry, line, 1], "kind": "row", "name": name, "caller": None,
                    "suite": [], "occurrence": 1, "preload": False, "default": default, "operand": operand,
                    "timeout": default if operand is None else operand}

        def receipt(rows, setters=()):
            return {target: {"format": 2, "target": target, "bun": "1.4.4", "directory": "pkg", "arguments": args,
                             "entries": [entry], "scopes": [], "rows": rows,
                             "defaults": [{"entry": entry, "worker": False, "setters": list(setters)}]}}

        def compare(before, after, prior, head):
            inputs, old_ids, new_ids = syntax_inputs({entry}, {entry: before}, {entry: after},
                                                     positions=source_positions(prior, head))
            return list(runtime_findings((prior, head), {}, (old_ids, launch), (new_ids, launch), self.parse(inputs),
                                         graphs=(graph, graph)))

        source = imports + helper + statement
        prior = receipt([row(3, "opaque", operand=20000)])
        current = receipt([row(3, "new"), row(4, "opaque", operand=20000)])
        for case, head_source, observed, refused in (
            ("identical file", source, deepcopy(prior), None),
            ("one callback byte", source.replace('"x"', '"y"'), deepcopy(prior), 3),
            ("insert a registration", imports + helper + independent + statement, current, None),
            ("edit a helper", imports + helper.replace('"a"', '"b"') + independent + statement, current, 4),
            ("write in an eager argument",
             imports + helper + 'test((helper = "b", "new"), () => {});\n' + statement, current, 4),
            ("write in an each argument",
             imports + helper + 'test.each([helper = "b"])("new", () => {});\n' + statement, current, 4),
            ("write in an eager suite callback",
             imports + helper + 'describe.each(["x"])("suite %s", () => { helper = "b"; });\n' + statement,
             receipt([row(4, "opaque", operand=20000)]), 4),
        ):
            with self.subTest(case=case):
                findings = compare(source, head_source, prior, observed)
                if refused is None:
                    self.assertEqual(findings, [])
                else:
                    self.assertEqual(len(findings), 1, findings)
                    self.assertIn(f"{entry}:{refused}:1: cannot prove prior budget for Bun case 'opaque'", findings[0])

        unbounded = statement.replace(", 20000", "")
        setter = "setDefaultTimeout(30000);\n"
        before = receipt([row(3, "opaque")],
                         [{"site": [entry, 4, 1], "position": 1, "preload": False, "timeout": 30000}])
        after = receipt([row(4, "opaque", default=30000)],
                        [{"site": [entry, 3, 1], "position": 0, "preload": False, "timeout": 30000}])
        self.assertEqual(compare(imports + helper + unbounded + setter, imports + helper + setter + unbounded,
                                 before, after),
                         [f"{entry}:4: Bun case opaque in {target}: timeout rose from 5000 to 30000 ms"])

        hoisted = 'function shared() { return "x"; }\n'
        self.assertEqual(compare(imports + helper + statement + hoisted + independent,
                                 imports + helper + independent + hoisted + statement,
                                 receipt([row(3, "opaque", operand=20000), row(5, "new")]),
                                 receipt([row(3, "new"), row(5, "opaque", operand=20000)])), [])

        shadowed = imports.replace(", test }", ", test as bunTest }")
        local = "const test = (..._args: unknown[]) => {};\n"
        genuine = statement.replace('test(', 'bunTest(')
        findings = compare(shadowed + helper + local + genuine,
                           shadowed + helper + local + independent + genuine,
                           receipt([row(4, "opaque", operand=20000)]),
                           receipt([row(5, "opaque", operand=20000)]))
        self.assertEqual(len(findings), 1, findings)
        self.assertIn("cannot prove prior budget for Bun case 'opaque'", findings[0])

        repeated = imports + 'import { repeats } from "./repeat";\nfor (const unused of repeats)\n' + statement.replace(
            'console.log(helper, "x")', 'console.log("x")',
        )
        one = row(4, "opaque", operand=20000)
        findings = compare(repeated, repeated, receipt([one]), receipt([one, {**one, "occurrence": 2}]))
        self.assertEqual(len(findings), 2, findings)
        self.assertTrue(all("cannot prove prior budget for Bun case 'opaque'" in item for item in findings), findings)

        admitted = 'test("proof", () => { void "proof"; }, 20000);\n'
        barrier = 'const stable = "same";\n'
        original = imports + admitted + barrier
        self.assertEqual(compare(original, original + admitted,
                                 receipt([row(2, "proof", operand=20000)]),
                                 receipt([row(2, "proof", operand=20000),
                                          {**row(4, "proof", operand=20000), "occurrence": 2}])),
                         [f"{entry}:4: Bun case proof in {target}: timeout rose from 5000 to 20000 ms"])

    def test_committed_source_survives_valid_argument_changes_without_callback_carryover(self):
        target, entry = "//pkg:test", "pkg/phase.test.ts"
        old_args = ["-t", "kept", "./phase.test.ts"]
        new_args = ["-t", "^kept$", "./phase.test.ts"]
        old_graph = phase_fixture_graph(target, entry, old_args)
        new_graph = phase_fixture_graph(target, entry, ["-t", "^kept$$", "./phase.test.ts"])
        imports = 'import { test } from "bun:test";\n'

        def launch(graph):
            problems = []
            [(label, directory, words)] = graph_commands(graph, {}, problems)
            self.assertEqual(problems, [])
            return {label: ((directory, words), ())}

        old_launch, new_launch = launch(old_graph), launch(new_graph)
        self.assertEqual(old_launch, {target: (("pkg", old_args), ())})
        self.assertEqual(new_launch, {target: (("pkg", new_args), ())})

        def receipt(args, line):
            return {target: {
                "format": 2, "target": target, "bun": "1.4.4", "directory": "pkg", "arguments": args,
                "entries": [entry], "scopes": [], "defaults": [{"entry": entry, "worker": False, "setters": []}],
                "rows": [{"entry": entry, "site": [entry, line, 1], "kind": "row", "name": "kept",
                          "suite": [], "occurrence": 1, "caller": None, "preload": False,
                          "default": 5000, "operand": 20000, "timeout": 20000}],
            }}

        for label, before, after, line, expected in (
            ("source correspondence", imports + 'test("kept", console.log, 20000);\n',
             imports + 'test("kept", console.log, 20000);\n', 2, []),
            ("callback correspondence only", imports + 'const unrelated = "a";\ntest("kept", () => {}, 20000);\n',
             imports + 'const unrelated = "b";\ntest("kept", () => {}, 20000);\n', 3,
             [f"UNKNOWN: head {target}: {entry}:3:1: cannot prove prior budget for Bun case 'kept' "
              f"in {entry} (suite (), occurrence 1)"]),
        ):
            with self.subTest(case=label):
                base, head = receipt(old_args, line), receipt(new_args, line)
                inputs, before_ids, after_ids = syntax_inputs({entry}, {entry: before}, {entry: after},
                                                              positions=source_positions(base, head))
                scanned = self.parse(inputs)
                findings = runtime_findings((base, head), {}, (before_ids, old_launch), (after_ids, new_launch),
                                            scanned, graphs=(old_graph, new_graph))
                self.assertEqual(list(findings), expected)

    def test_a_hook_cannot_borrow_a_later_default_phases_registration(self):
        entry = "pkg/phase.test.ts"
        target = "//pkg:test"
        args = ["./phase.test.ts"]
        imports = 'import { beforeAll, setDefaultTimeout, test } from "bun:test";\n'
        early = "beforeAll(() => {}, 20000);\n"

        def row(line, kind, name, native, operand, occurrence=1):
            return {"entry": entry, "site": [entry, line, 1], "caller": None, "kind": kind, "name": name,
                    "suite": [], "occurrence": occurrence, "preload": False, "default": native,
                    "operand": operand, "timeout": operand if operand is not None else native}

        def receipt(line, position, rows):
            return {"format": 2, "target": target, "bun": "1.4.4", "directory": "pkg", "arguments": args,
                    "entries": [entry], "scopes": [], "rows": rows,
                    "defaults": [{"entry": entry, "worker": False, "setters": [
                        {"site": [entry, line, 1], "preload": False, "position": position, "timeout": 30000},
                    ]}]}

        for limit in (30000, 40000):
            with self.subTest(retained_hook=limit):
                common = f'setDefaultTimeout(30000);\nbeforeAll(() => {{}}, {limit});\ntest("late", () => {{}});\n'
                before, current = {entry: imports + common}, {entry: imports + early + common}
                base = receipt(2, 0, [row(3, "hook", "beforeAll", 30000, limit),
                                      row(4, "row", "late", 30000, None)])
                head = receipt(3, 1, [row(2, "hook", "beforeAll", 5000, 20000),
                                      row(4, "hook", "beforeAll", 30000, limit, occurrence=2),
                                      row(5, "row", "late", 30000, None)])
                sides = {target: base}, {target: head}
                inputs, before_ids, current_ids = syntax_inputs({entry}, before, current,
                                                               positions=source_positions(*sides))
                launches = {target: (("pkg", args), ())}
                graph = phase_fixture_graph(target, entry, args)
                findings = list(runtime_findings(sides, {target: (5000, 5000)}, (before_ids, launches),
                                                 (current_ids, launches), self.parse(inputs), graphs=(graph, graph)))
                self.assertEqual(findings, [f"{entry}:2: Bun hook beforeAll in {target}: "
                                            "timeout rose from 5000 to 20000 ms"])

    def test_callback_carryover_requires_closed_source_and_exact_registration(self):
        file = "pkg/phase.test.ts"
        imports = 'import { test } from "bun:test";\n'
        unchanged = 'test("row", () => { void marker; }, 40000);'
        sources = {
            "literal": ['const marker = "one";', unchanged],
            "other_literal": ['const marker = "two";', unchanged],
            "quoted_regex": ['const marker = 1;', 'test("row", () => { void /a +/; }, 40000);'],
            "other_regex": ['const marker = 1;', 'test("row", () => { void /a+/; }, 40000);'],
            "call_spacing": ['const marker = "one";', unchanged.replace('test("row"', 'test( "row"')],
            "changed_timeout": ['const marker = "one";', unchanged.replace("40000", "30000")],
            "mutable": ['let marker = "one";', unchanged],
            "evaluated": ['const marker = "one";', unchanged.replace("void marker", 'void eval("marker")')],
            "local_capture": ["if (true) { const marker = 1;", unchanged, "}"],
        }
        evidence = self.parse({key: [file, imports + "\n".join(lines), [(3, 1)]] for key, lines in sources.items()})
        proofs = {key: result["phaseAnchors"].get("3:1") for key, result in evidence.items()}
        self.assertTrue(all(proofs[key] for key in ("literal", "other_literal", "quoted_regex", "other_regex")))
        self.assertNotEqual(proofs["literal"], proofs["other_literal"])
        self.assertNotEqual(proofs["quoted_regex"], proofs["other_regex"])
        self.assertNotEqual(proofs["literal"], proofs["call_spacing"])
        self.assertNotEqual(proofs["literal"], proofs["changed_timeout"])
        self.assertTrue(all(proofs[key] is None for key in ("mutable", "evaluated", "local_capture")), proofs)

    def test_retained_cases_keep_their_prior_budget_when_they_cross_a_setter(self):
        entry = "pkg/phase.test.ts"
        target = "//pkg:test"
        args = ["./phase.test.ts"]
        imports = 'import { setDefaultTimeout, test } from "bun:test";\n'
        setter = "setDefaultTimeout(30000);\n"

        def declaration(name, operand, marker=None):
            timeout = "" if operand is None else f", {operand}"
            body = "" if marker is None else f' void "{marker}"; '
            return f'test("{name}", () => {{{body}}}{timeout});\n'

        def row(line, name, limit, operand=None, occurrence=1):
            return {"entry": entry, "site": [entry, line, 1], "caller": None, "kind": "row", "name": name,
                    "suite": [], "occurrence": occurrence, "preload": False, "default": limit,
                    "operand": operand, "timeout": limit if operand is None else operand}

        def receipt(line, position, rows):
            return {"format": 2, "target": target, "bun": "1.4.4", "directory": "pkg", "arguments": args,
                    "entries": [entry], "scopes": [], "rows": rows,
                    "defaults": [{"entry": entry, "worker": False, "setters": [
                        {"site": [entry, line, 1], "preload": False, "position": position, "timeout": 30000},
                    ]}]}

        def compare(before, after, old, current):
            receipts = {target: old}, {target: current}
            positions = source_positions(*receipts)
            inputs, before_ids, after_ids = syntax_inputs({entry}, {entry: before}, {entry: after}, positions=positions)
            launches = {target: (("pkg", args), ())}
            graph = phase_fixture_graph(target, entry, args)
            return list(runtime_findings(receipts, {target: (5000, 5000)}, (before_ids, launches),
                                         (after_ids, launches), self.parse(inputs), graphs=(graph, graph)))

        def unknown(line, occurrence=1, *, kind="case", name="retained"):
            return (f"UNKNOWN: head {target}: {entry}:{line}:1: cannot prove prior budget for "
                    f"Bun {kind} {name!r} in {entry} (suite (), occurrence {occurrence})")

        for operand, other, occurrence in ((None, "later", 1), (40000, "later", 1), (None, "retained", 2)):
            with self.subTest(operand=operand, other=other):
                first, last = declaration("retained", operand), declaration(other, None)
                old = receipt(3, 1, [row(2, "retained", 5000, operand), row(4, other, 30000, occurrence=occurrence)])
                current = receipt(2, 0, [row(3, "retained", 30000, operand), row(4, other, 30000, occurrence=occurrence)])
                findings = compare(imports + first + setter + last, imports + setter + first + last, old, current)
                if operand is None:
                    self.assertEqual(len(findings), 1, findings)
                    self.assertIn("Bun case retained", findings[0])
                    self.assertIn("timeout rose from 5000 to 30000 ms", findings[0])
                else:
                    self.assertEqual(findings, [])

        early = declaration("retained", None, "early")
        late = declaration("retained", None, "late")
        lowered = declaration("retained", 5000, "late")
        explicit = declaration("retained", 40000, "early")
        normal = declaration("ordinary", None)
        prior = receipt(3, 1, [row(2, "retained", 5000), row(4, "retained", 30000, occurrence=2)])
        for label, moved, head in (
            ("swap", late + setter + early,
             receipt(3, 1, [row(2, "retained", 5000), row(4, "retained", 30000, occurrence=2)])),
            ("lower the other case", setter + early + lowered,
             receipt(2, 0, [row(3, "retained", 30000), row(4, "retained", 30000, 5000, occurrence=2)])),
            ("remove the old late case", setter + early, receipt(2, 0, [row(3, "retained", 30000)])),
        ):
            with self.subTest(shape=label):
                findings = compare(imports + early + setter + late, imports + moved, prior, head)
                self.assertEqual(len(findings), 1, findings)
                self.assertIn("timeout rose from 5000 to 30000 ms", findings[0])
        self.assertEqual(compare(imports + early + setter + late, imports + setter + late,
                                 prior, receipt(2, 0, [row(3, "retained", 30000)])), [])

        callbacks = ('const short = () => { void "short"; };\n'
                     'const long = () => { void "long"; };\n')
        register = 'test("retained", selected);\n'
        prior_source = imports + callbacks + 'let selected = short;\n' + register + setter + 'selected = long;\n' + register
        prior_bound = receipt(6, 1, [row(5, "retained", 5000), row(8, "retained", 30000, occurrence=2)])
        rebound = receipt(5, 0, [row(7, "retained", 30000)])
        for survivor in ("short", "long"):
            with self.subTest(surviving_callback=survivor):
                after = imports + callbacks + 'let selected = short;\n' + setter + f"selected = {survivor};\n" + register
                findings = compare(prior_source, after, prior_bound, rebound)
                self.assertEqual(findings, [unknown(7)])

        with self.subTest(binding="conditional"):
            uncertain = (imports + callbacks + 'let selected = short;\n' + setter +
                         'if (Boolean(process.env.KEEP_LATE)) selected = long;\n' + register)
            findings = compare(prior_source, uncertain, prior_bound, rebound)
            self.assertEqual(len(findings), 1, findings)
            self.assertTrue(findings[0].startswith("UNKNOWN:"), findings)

        def module_callbacks(first, second):
            return (imports + callbacks + f"const one = {first};\nconst two = {second};\n" +
                    'test("retained", () => one());\n' + setter + 'test("retained", () => two());\n')

        with self.subTest(binding="module closure aliases"):
            observed = receipt(7, 1, [row(6, "retained", 5000), row(8, "retained", 30000, occurrence=2)])
            before = module_callbacks("short", "long")
            self.assertEqual(compare(before, before, observed, deepcopy(observed)), [])
            findings = compare(before, module_callbacks("long", "short"), observed, deepcopy(observed))
            self.assertEqual(len(findings), 1, findings)
            self.assertTrue(findings[0].startswith("UNKNOWN:") or "timeout rose from 5000 to 30000 ms" in findings[0],
                            findings)

        direct = 'test("retained", short);\n'
        identity = "const identity = (value: () => void) => value;\n"
        binds = imports + callbacks + identity
        repeated_prior = receipt(7, 1, [row(6, "retained", 5000), row(8, "retained", 30000, occurrence=2)])
        repeated_late = receipt(6, 0, [row(7, "retained", 30000), row(8, "retained", 30000, occurrence=2)])
        for move in (False, True):
            with self.subTest(binding="identity helper", move=move):
                before = binds + "const selected = identity(short);\n" + register + setter + direct
                after = binds + "const selected = short;\n" + (setter + register if move else register + setter) + direct
                findings = compare(before, after, repeated_prior, repeated_late if move else deepcopy(repeated_prior))
                if move:
                    self.assertEqual(findings, [unknown(7), unknown(8, 2)])
                else:
                    self.assertEqual(findings, [])

        binds = imports + callbacks + "const choices = { short, long };\n"
        before = (binds + 'const selected = Reflect.get(choices, process.env.CALLBACK ?? "long");\n' +
                  register + setter + 'test("retained", long);\n')
        for cap in (None, 5000):
            with self.subTest(binding="opaque prior", cap=cap):
                operand = "" if cap is None else ", 5000"
                after = (binds + "const selected = long;\n" + setter + f'test("retained", selected{operand});\n' +
                         f'test("retained", long{operand});\n')
                current = receipt(6, 0, [row(7, "retained", 30000, cap), row(8, "retained", 30000, cap, 2)])
                findings = compare(before, after, repeated_prior, current)
                if cap is None:
                    self.assertEqual(findings, [unknown(7), unknown(8, 2)])
                else:
                    self.assertEqual(findings, [])

        with self.subTest(binding="regex literal spacing"):
            first = 'test("retained", () => { void /a +/.test("a"); });\n'
            second = 'test("retained", () => { void /a+/.test("a"); });\n'
            observed = receipt(3, 1, [row(2, "retained", 5000), row(4, "retained", 30000, occurrence=2)])
            before = imports + first + setter + second
            self.assertEqual(compare(before, before, observed, deepcopy(observed)), [])
            findings = compare(before, imports + second + setter + first, observed, deepcopy(observed))
            self.assertEqual(findings, [f"{entry}:4: Bun case retained in {target}: timeout rose from 5000 to 30000 ms"])

        def scoped(marker, operand=None):
            timeout = "" if operand is None else f", {operand}"
            return (f'if (true) {{\nconst marker = "{marker}";\n'
                    f'test("retained", () => {{ void marker; }}{timeout});\n}}\n')

        early_scope, late_scope = scoped("short"), scoped("long")
        with self.subTest(binding="distinct lexical scopes"):
            observed = receipt(6, 1, [row(4, "retained", 5000), row(9, "retained", 30000, occurrence=2)])
            findings = compare(imports + early_scope + setter + late_scope,
                               imports + late_scope + setter + early_scope, observed, deepcopy(observed))
            self.assertEqual(findings, [unknown(9, 2)])

        with self.subTest(binding="evaluation hides a lexical capture"):
            first = early_scope.replace("void marker", 'void eval("marker")')
            second = late_scope.replace("void marker", 'void eval("marker")')
            observed = receipt(6, 1, [row(4, "retained", 5000), row(9, "retained", 30000, occurrence=2)])
            before = imports + first + setter + second
            after = imports + second + setter + first
            findings = compare(before, after, observed, deepcopy(observed))
            self.assertEqual(len(findings), 1, findings)
            self.assertTrue(findings[0].startswith("UNKNOWN:"), findings)
            capped = after.replace('eval("marker"); });', 'eval("marker"); }, 5000);')
            bounded = receipt(6, 1, [row(4, "retained", 5000, 5000), row(9, "retained", 30000, 5000, 2)])
            self.assertEqual(compare(before, capped, observed, bounded), [])

        with self.subTest(binding="unchanged explicit closure"):
            explicit_scope = scoped("short", 40000)
            before = receipt(10, 2, [row(4, "retained", 5000, 40000), row(8, "retained", 5000, occurrence=2),
                                     row(11, "ordinary", 30000)])
            after = receipt(6, 1, [row(4, "retained", 5000), row(9, "retained", 30000, 40000, occurrence=2),
                                   row(11, "ordinary", 30000)])
            self.assertEqual(compare(imports + explicit_scope + late_scope + setter + normal,
                                     imports + late_scope + setter + explicit_scope + normal, before, after),
                             [unknown(9, 2)])

        def as_hooks(source, recorded):
            converted = deepcopy(recorded)
            for item in converted["rows"]:
                item.update(kind="hook", name="beforeAll")
            converted["rows"].append(row(len(source.splitlines()) + 1, "ordinary", 30000))
            return source.replace("{ setDefaultTimeout, test", "{ beforeAll, setDefaultTimeout, test").replace(
                register, "beforeAll(selected);\n",
            ) + normal, converted

        hook_before, hook_base = as_hooks(prior_source, prior_bound)
        for survivor in ("short", "long"):
            with self.subTest(surviving_hook=survivor):
                source = imports + callbacks + 'let selected = short;\n' + setter + f"selected = {survivor};\n" + register
                hook_after, hook_head = as_hooks(source, rebound)
                findings = compare(hook_before, hook_after, hook_base, hook_head)
                self.assertEqual(findings, [unknown(7, kind="hook", name="beforeAll")])

        renamed_early = declaration("retained", None, "unmatched early callback")
        renamed_late = declaration("retained", None, "unmatched late callback")
        findings = compare(imports + early + setter + late, imports + renamed_early + setter + renamed_late,
                           prior, deepcopy(prior))
        self.assertEqual(findings, [unknown(4, 2)])

        before = receipt(4, 2, [row(2, "retained", 5000, 40000), row(3, "retained", 5000, occurrence=2),
                                row(5, "ordinary", 30000)])
        current = receipt(3, 1, [row(2, "retained", 5000), row(4, "retained", 30000, 40000, occurrence=2),
                                 row(5, "ordinary", 30000)])
        self.assertEqual(compare(imports + explicit + late + setter + normal,
                                 imports + late + setter + explicit + normal, before, current), [])

    def test_default_phase_requires_all_eager_table_rows(self):
        entry = "pkg/phase.test.ts"
        target = "//pkg:test"
        args = ["./phase.test.ts"]
        imports = 'import { setDefaultTimeout, test } from "bun:test";\n'
        common = 'setDefaultTimeout(30000);\ntest("late", () => {});\n'
        table = 'test.each([1, 2])("early %d", () => {}, 20000);\n'

        def row(line, column, name, default, operand=None):
            return {"entry": entry, "site": [entry, line, column], "caller": None, "kind": "row", "name": name,
                    "suite": [], "occurrence": 1, "preload": False, "default": default, "operand": operand,
                    "timeout": default if operand is None else operand}

        def receipt(line, position, rows):
            return {"format": 2, "target": target, "bun": "1.4.4", "directory": "pkg", "arguments": args,
                    "entries": [entry], "scopes": [], "rows": rows,
                    "defaults": [{"entry": entry, "worker": False, "setters": [
                        {"site": [entry, line, 1], "preload": False, "position": position, "timeout": 30000},
                    ]}]}

        before, after = {entry: imports + common}, {entry: imports + table + common}
        inputs, before_ids, after_ids = syntax_inputs({entry}, before, after)
        parsed = self.parse(inputs)
        launches = {target: (("pkg", args), ())}
        prior = receipt(2, 0, [row(3, 1, "late", 30000)])
        expansions = [row(2, 17, "early 1", 5000, 20000), row(2, 17, "early 2", 5000, 20000)]
        late = row(4, 1, "late", 30000)
        for count in (0, 1, 2):
            with self.subTest(observed_expansions=count):
                head = receipt(3, count, [*expansions[:count], late])
                self.assertTrue(valid_receipt(head, target))
                findings = list(runtime_findings(({target: prior}, {target: head}), {target: (5000, 5000)},
                                                 (before_ids, launches), (after_ids, launches), parsed))
                if count == 2:
                    self.assertEqual(findings, [
                        f"{entry}:2: Bun case early 1 in {target}: timeout rose from 5000 to 20000 ms",
                        f"{entry}:2: Bun case early 2 in {target}: timeout rose from 5000 to 20000 ms",
                    ])
                else:
                    self.assertEqual(len(findings), 1, findings)
                    self.assertIn("missing or repeated committed row registrations", findings[0])

    def test_default_phase_checks_source_registrations_absent_from_the_receipt(self):
        entry = "pkg/phase.test.ts"
        target = "//pkg:test"
        args = ["./phase.test.ts"]
        imports = 'import { describe, setDefaultTimeout, test } from "bun:test";\n'
        common = 'setDefaultTimeout(30000);\ntest("late", () => {});\n'
        cases = (
            ("constant true", 'if (true) test("early", () => {}, 20000);\n' + common, 3, 4, True),
            ("constant false", 'if (false) test("early", () => {}, 20000);\n' + common, 3, 4, False),
            ("dynamic branch", 'if (Boolean(process.env.FIXTURE)) test("early", () => {}, 20000);\n' + common, 3, 4, True),
            ("deferred suite", 'describe("scope", () => { test("nested", () => {}, 41000); });\n' + common, 3, 4, True),
            ("later suite", common + 'describe("scope", () => { test("nested", () => {}, 41000); });\n', 2, 3, True),
            ("dynamic table", 'test.each(makeRows())("early %d", () => {}, 20000);\n' + common, 3, 4, True),
        )

        def omitted(setter_line, late_line):
            return {"format": 2, "target": target, "bun": "1.4.4", "directory": "pkg", "arguments": args,
                    "entries": [entry], "scopes": [],
                    "rows": [{"entry": entry, "site": [entry, late_line, 1], "caller": None, "kind": "row",
                              "name": "late", "suite": [], "occurrence": 1, "preload": False, "default": 30000,
                              "operand": None, "timeout": 30000}],
                    "defaults": [{"entry": entry, "worker": False, "setters": [
                        {"site": [entry, setter_line, 1], "preload": False, "position": 0, "timeout": 30000},
                    ]}]}

        clean = omitted(2, 3)
        launches = {target: (("pkg", args), ())}
        for label, changed, setter_line, late_line, refuse in cases:
            with self.subTest(shape=label):
                head = omitted(setter_line, late_line)
                self.assertTrue(valid_receipt(head, target))
                inputs, before_ids, after_ids = syntax_inputs({entry}, {entry: imports + common}, {entry: imports + changed})
                findings = list(runtime_findings(({target: clean}, {target: head}), {target: (5000, 5000)},
                                                 (before_ids, launches), (after_ids, launches), self.parse(inputs)))
                if refuse:
                    self.assertEqual(len(findings), 1, findings)
                    self.assertTrue(findings[0].startswith(f"UNKNOWN: head {target}:"), findings)
                else:
                    self.assertEqual(findings, [])

    def test_only_static_census_rejects_stale_rows(self):
        path = "web/sample.test.ts"
        imports = 'import {describe, test} from "bun:test";'
        sources = {
            "base": [path, imports + "describe('scope', () => { test('removed', () => {}); });"],
            "head": [path, imports + "describe('scope', () => { test('kept', () => {}); });"],
            "table": [path, imports + "test.each([1, 2])('%i', () => {});"],
        }
        parsed = self.parse(sources)
        case = (path, "scope", "removed")
        before = parsed["base"]["staticRows"]
        self.assertEqual(stale_source_rows(before, parsed["head"]["staticRows"], [case]), [case])
        self.assertEqual(stale_source_rows(before, before, [case]), [])
        self.assertTrue(parsed["table"]["computedNames"])
        self.assertEqual(parsed["table"]["staticRows"], [])
        self.assertIsNone(literal_rows(parsed["table"]))
        self.assertEqual(stale_source_rows(before, literal_rows(parsed["table"]), [case]), [])
        self.assertFalse(parsed["base"]["computedNames"])

    def test_a_computed_name_leaves_the_literal_names_of_its_file(self):
        """A file that registers one name the code computes still names the others literally, so
        the census keeps them and says that the file holds a computed name too."""
        path = "web/mixed.test.ts"
        imports = 'import {describe, test} from "bun:test";'
        sources = {
            "mixed": [path, imports + "test('plain', () => {});"
                      + "test(`${label} computed`, () => {});"
                      + "describe('scope', () => { test('nested', () => {}); });"
                      + "describe(`${name}`, () => { test('under a computed describe', () => {}); });"],
        }
        compiler = (
            Path(os.environ["TEST_SRCDIR"], os.environ["BUN_TIMEOUT_TYPESCRIPT_RUNFILE"])
            if "BUN_TIMEOUT_TYPESCRIPT_RUNFILE" in os.environ
            else Path(os.environ["BUN_TIMEOUT_TYPESCRIPT"])
        )
        answer = parse_sources(sources, compiler)["mixed"]
        self.assertTrue(answer["computedNames"])
        self.assertEqual(answer["staticRows"], [[path, "plain"], [path, "scope", "nested"]])
        self.assertIsNone(literal_rows(answer))

    def test_registration_scan_scope(self):
        changed = {"web/list.test.ts", "docs/notes.md"}
        self.assertIsNone(registration_scope(changed, introduced=False))
        self.assertEqual(registration_scope(changed, introduced=True), {"web/list.test.ts"})
        self.assertEqual(registration_scope({"docs/notes.md"}, introduced=True), set())
        for launch in ("web/BUILD.bazel", "web/run.bzl", "web/bunfig.toml", "web/package.json", "bun.lock", "bazel/test-case-exceptions.tsv"):
            with self.subTest(launch=launch):
                self.assertIsNone(registration_scope({*changed, launch}, introduced=True))

    def compare_runtime_hooks(self, path, base, head, before_hooks, after_hooks):
        target = "//pkg:test"

        def receipt(hooks):
            records = [
                {"entry": path, "kind": "hook", "name": "beforeAll", "suite": [], "occurrence": index,
                 "site": [path, line, 1] if line is not None else None, "caller": None,
                 "operand": timeout, "default": 5000, "timeout": timeout, "preload": False}
                for index, (line, timeout) in enumerate(hooks, 1)
            ]
            records.append({"entry": path, "kind": "row", "name": "carrier", "suite": [], "occurrence": 1,
                            "site": None, "caller": None, "operand": None, "default": 5000, "timeout": 5000,
                            "preload": False})
            return {"format": 1, "target": target, "bun": "1.4.4", "entries": [path], "scopes": [], "rows": records}

        before, after = receipt(before_hooks), receipt(after_hooks)
        positions = source_positions({target: before}, {target: after})
        inputs, old_ids, new_ids = syntax_inputs({path}, {path: base}, {path: head}, positions=positions)
        scanned = self.parse(inputs)
        prior_anchors, prior_grants, prior_hooks, _ = source_evidence(old_ids, scanned)
        head_anchors, head_grants, head_hooks, _ = source_evidence(new_ids, scanned)
        return compare_target(before, after, 5000, 5000, prior_anchors, head_anchors, prior_grants, head_grants,
                              before_hooks=prior_hooks, head_hooks=head_hooks)

    def test_runtime_named_hook_budgets_follow_callbacks_across_reorder(self):
        path = "pkg/entry.test.ts"
        imports = 'import { beforeAll } from "bun:test";\n'
        base = imports + "beforeAll(prepare, 20_000);\nbeforeAll(warm, 5_000);\n"
        moved = imports + "beforeAll(warm, 5_000);\nbeforeAll(prepare, 20_000);\n"
        raised = imports + "beforeAll(warm, 20_000);\nbeforeAll(prepare, 5_000);\n"
        self.assertEqual(self.compare_runtime_hooks(path, base, moved, [(2, 20000), (3, 5000)],
                                                    [(2, 5000), (3, 20000)]), [])
        problems = self.compare_runtime_hooks(path, base, raised, [(2, 20000), (3, 5000)],
                                              [(2, 20000), (3, 5000)])
        self.assertEqual(len(problems), 1, problems)
        self.assertIn(f"{path}:2: Bun hook beforeAll", problems[0])
        self.assertIn("5000 to 20000", problems[0])

    def test_runtime_visible_hook_keeps_its_limit_with_a_frameless_tail(self):
        path = "pkg/entry.test.ts"
        base = 'import { beforeAll } from "bun:test";\nbeforeAll(prepare, 20_000);\nbeforeAll(warm, 5_000);\n'
        retained = base.replace("beforeAll(prepare, 20_000);\n", "")
        raised = retained.replace("5_000", "20_000")
        prior_hooks = [(2, 20000), (3, 5000), (None, 5000)]
        self.assertEqual(self.compare_runtime_hooks(path, base, retained, prior_hooks, [(2, 5000), (None, 5000)]), [])
        problems = self.compare_runtime_hooks(path, base, raised, prior_hooks, [(2, 20000), (None, 5000)])
        self.assertEqual(len(problems), 1, problems)
        self.assertIn(f"{path}:2: Bun hook beforeAll", problems[0])
        self.assertIn("5000 to 20000", problems[0])

    def test_runtime_fixture_grant_requires_a_literal_at_the_observed_site(self):
        imports = 'import { beforeAll } from "bun:test";\nconst setupMs = 20_000;\n'
        provider = imports + "beforeAll(setup, setupMs);\n"
        literal = imports + "beforeAll(setup, 20_000);\n"
        self.assertEqual(self.compare_runtime_hooks(_DEPLOYS_PATH, literal, literal, [], [(3, 20000)]), [])
        problems = self.compare_runtime_hooks(_DEPLOYS_PATH, provider, provider, [], [(3, 20000)])
        self.assertEqual(len(problems), 1, problems)
        self.assertIn("5000 to 20000", problems[0])
        mismatched = self.compare_runtime_hooks(_DEPLOYS_PATH, literal, literal, [], [(3, 19999)])
        self.assertEqual(len(mismatched), 1, mismatched)
        self.assertIn("5000 to 19999", mismatched[0])

    def test_runtime_fixture_grant_keeps_the_lower_prior_literal_at_the_same_site(self):
        imports = 'import { beforeAll } from "bun:test";\n'
        reduced = imports + "beforeAll(setup, 19_999);\n"
        relocated = imports + "\nbeforeAll(setup, 19_999);\n"
        raised = relocated.replace("19_999", "20_000")
        self.assertEqual(self.compare_runtime_hooks(_DEPLOYS_PATH, reduced, relocated, [(2, 19999)], [(3, 19999)]), [])
        problems = self.compare_runtime_hooks(_DEPLOYS_PATH, reduced, raised, [(2, 19999)], [(3, 20000)])
        self.assertEqual(len(problems), 1, problems)
        self.assertIn("19999 to 20000", problems[0])

    def test_runtime_fixture_grant_cannot_follow_a_hook_into_a_block(self):
        imports = 'import { beforeAll } from "bun:test";\n'
        direct = imports + "beforeAll(setup, 20_000);\n"
        displaced = imports + "{\nbeforeAll(setup, 20_000);\n}\n"
        problems = self.compare_runtime_hooks(_DEPLOYS_PATH, direct, displaced, [(2, 20000)], [(3, 20000)])
        self.assertEqual(len(problems), 1, problems)
        self.assertIn("5000 to 20000", problems[0])


if __name__ == "__main__":
    main()
