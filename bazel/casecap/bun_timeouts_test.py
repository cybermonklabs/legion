"""Small controls for the Bun syntax and comparison checks; no test bodies are run."""

import json
import os
from pathlib import Path
from textwrap import dedent
from unittest import TestCase, main

from bazel_patterns import RuleGraph

from casecap.bun_timeouts import (
    apply_bootstrap_bounds,
    command_timeout,
    compare_sources,
    config_values,
    graph_commands,
    inherited_default,
    parse_sources,
    preload_paths,
    registration_scope,
    stale_source_rows,
)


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
        parsed = self.parse({"base": [file, base], "head": [file, head]})
        calls = parsed["head"]["calls"]
        problems = parsed["head"]["problems"]
        compare_sources(file, parsed["base"]["calls"], calls, [("", 5_000, 5_000)], {}, problems)
        return calls, problems

    def assert_activity_timeout_refused(self, file, base, head, kind, key):
        calls, problems = self.compare_activity(file, base, head)
        lines = [call["line"] for call in calls if (call["kind"], call["key"]) == (kind, key)]
        self.assertEqual(len(lines), 1, calls)
        self.assertEqual(len(problems), 1, problems)
        self.assertTrue(problems[0].startswith(f"{file}:{lines[0]}: Bun {kind} {key}:"), problems[0])
        return problems[0]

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
            'describe("", () => { beforeEach(async () => {}, setupMs); });\n'
        )
        for state, base in (("new", ""), ("unchanged", source)):
            with self.subTest(state=state):
                diagnostic = self.assert_activity_timeout_refused(
                    _PROCESS_PATH, base, source, "hook", '["","beforeEach",1]'
                )
                self.assertIn("literal", diagnostic)
                self.assertIn("setupMs", diagnostic)

    def test_activity_fixture_rejects_a_zero_timeout(self):
        source = 'import { beforeAll } from "bun:test"; beforeAll(async () => {}, 0);'
        diagnostic = self.assert_activity_timeout_refused(
            _DEPLOYS_PATH, source, source, "hook", '["beforeAll",1]'
        )
        self.assertIn("positive integer", diagnostic)

    def test_activity_fixture_budget_requires_exact_path_scope_phase_and_ordinal(self):
        imports = 'import { beforeEach, beforeAll, describe } from "bun:test";\n'
        hook = 'describe("", () => { beforeEach(async () => {}, 30_000); });'
        for change, path, source, key in (
            ("path", "packages/activity/server/other/process-row.ts", hook, '["","beforeEach",1]'),
            ("scope", _PROCESS_PATH, hook.replace('""', '"other"'), '["other","beforeEach",1]'),
            ("file scope", _PROCESS_PATH, "beforeEach(async () => {}, 30_000);", '["beforeEach",1]'),
            ("phase", _PROCESS_PATH, hook.replace("beforeEach", "beforeAll"), '["","beforeAll",1]'),
            (
                "ordinal", _PROCESS_PATH,
                hook.replace("beforeEach", "beforeEach(async () => {}, 5_000); beforeEach"),
                '["","beforeEach",2]',
            ),
        ):
            with self.subTest(change=change):
                self.assert_activity_timeout_refused(path, "", imports + source, "hook", key)

    def test_activity_fixture_rejects_one_ms_above_each_ceiling(self):
        for file, source, key in (
            (
                _PROCESS_PATH,
                'import { beforeEach, describe } from "bun:test";\n'
                'describe("", () => { beforeEach(async () => {}, 30_001); });',
                '["","beforeEach",1]',
            ),
            (
                _PROCESS_PATH,
                'import { afterEach, describe } from "bun:test";\n'
                'describe("", () => { afterEach(async () => {}, 30_001); });',
                '["","afterEach",1]',
            ),
            (
                _DEPLOYS_PATH,
                'import { beforeAll } from "bun:test";\n'
                "beforeAll(async () => {}, 20_001);",
                '["beforeAll",1]',
            ),
        ):
            for state, base in (("new", ""), ("over ceiling at base", source)):
                with self.subTest(file=file, key=key, state=state):
                    self.assert_activity_timeout_refused(file, base, source, "hook", key)

    def test_activity_process_fixture_does_not_raise_behavior_row_budget(self):
        base = _PROCESS_BASE + _PROCESS_FIXTURES
        raised = base.replace("}, processRowMs);", "}, 20_001);")
        self.assert_activity_timeout_refused(_PROCESS_PATH, base, raised, "row", '["name",1]')

    def test_activity_row_cannot_use_a_hook_budget_with_the_same_key(self):
        source = (
            'import { describe, test } from "bun:test";'
            'describe("", () => { test("beforeEach", async () => {}, 30_000); });'
        )
        self.assert_activity_timeout_refused(_PROCESS_PATH, "", source, "row", '["","beforeEach",1]')

    def test_activity_deploys_fixture_does_not_raise_default_behavior_row_budget(self):
        at_default = _DEPLOYS_FIXTURE.replace(_DEPLOYS_ROW, _DEPLOYS_ROW.replace("});", "}, 5_000);"))
        self.assertEqual(self.compare_activity(_DEPLOYS_PATH, _DEPLOYS_FIXTURE, at_default)[1], [])
        raised = at_default.replace("5_000", "5_001")
        key = json.dumps([_DEPLOYS_CASE, 1], separators=(",", ":"))
        self.assert_activity_timeout_refused(_DEPLOYS_PATH, _DEPLOYS_FIXTURE, raised, "row", key)

    def test_activity_fixture_reduction_cannot_be_raised_again_below_the_ceiling(self):
        reduced = _DEPLOYS_FIXTURE.replace("20_000", "19_998")
        raised = reduced.replace("19_998", "19_999")
        self.assertEqual(self.compare_activity(_DEPLOYS_PATH, _DEPLOYS_FIXTURE, reduced)[1], [])
        self.assert_activity_timeout_refused(_DEPLOYS_PATH, reduced, raised, "hook", '["beforeAll",1]')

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

    def test_row_alias_and_restored_default(self):
        imports = 'import {test as row} from "bun:test";'
        base = imports + "row('legacy', () => {}, {timeout: 1000});"
        self.assertEqual(self.compare(base, "\n\n" + base), [])
        for operand in ("", ", 2000", ", delay()", ", {retry: 1}"):
            self.assertTrue(self.compare(base, imports + f"row('legacy', () => {{}}{operand});"))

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
        scanned = self.parse({"p": [paths[0], source]})
        self.assertEqual(inherited_default(["--parallel=4"], 5_000, paths, {paths[0]: "p"}, scanned), 60_000)
        self.assertEqual(inherited_default([], 5_000, paths, {paths[0]: "p"}, scanned), 5_000)
        self.assertEqual(inherited_default(["--parallel=4"], 5_000, (), {paths[0]: "p"}, scanned), 5_000)
        self.assertIn("rose", self.compare(source, source.replace("60000", "60001"))[0])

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
        self.assertIsNone(parsed["table"]["staticRows"])
        self.assertEqual(stale_source_rows(before, parsed["table"]["staticRows"], [case]), [])

    def test_registration_scan_scope(self):
        changed = {"web/list.test.ts", "docs/notes.md"}
        self.assertIsNone(registration_scope(changed, introduced=False))
        self.assertEqual(registration_scope(changed, introduced=True), {"web/list.test.ts"})
        self.assertEqual(registration_scope({"docs/notes.md"}, introduced=True), set())
        for launch in ("web/BUILD.bazel", "web/run.bzl", "web/bunfig.toml", "web/package.json", "bun.lock", "bazel/test-case-exceptions.tsv"):
            with self.subTest(launch=launch):
                self.assertIsNone(registration_scope({*changed, launch}, introduced=True))


if __name__ == "__main__":
    main()
