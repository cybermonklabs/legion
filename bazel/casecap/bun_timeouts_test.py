"""Small controls for the Bun syntax and comparison checks; no test bodies are run.

Each start of node loads TypeScript for about a second, so the class reads every fixture in one
reader run, plus one run per round of an imported constant's chain."""

import io
import json
import os
from contextlib import redirect_stderr
from functools import partial
from pathlib import Path
from unittest import TestCase, main

from bazel_patterns import RuleGraph

from casecap.bun_timeouts import (
    Tree,
    apply_bootstrap_bounds,
    bun_commands,
    command_timeout,
    compare_sources,
    config_values,
    inherited_default,
    opaque_reason,
    parse_sources,
    preload_paths,
    reduce_imports,
    registration_scope,
    report,
    stale_source_rows,
)

FILE = "test/control.test.ts"
PAIRS = {}
SOURCES = {}


def compiler():
    if "BUN_TIMEOUT_TYPESCRIPT_RUNFILE" in os.environ:
        return Path(os.environ["TEST_SRCDIR"], os.environ["BUN_TIMEOUT_TYPESCRIPT_RUNFILE"])
    return Path(os.environ["BUN_TIMEOUT_TYPESCRIPT"])


def rule_graph(records):
    return RuleGraph(json.dumps({"type": "RULE", "rule": {
        "name": name, "ruleClass": kind, "attribute": [
            {"name": key, "stringListValue": values} for key, values in attributes
        ],
    }}) for name, kind, attributes in records)


def compare_all(pairs, sources):
    """The problems of each (base, head[, measured[, table_bounds]]) pair, and the plain scans of
    `sources`. A side is the control file's text, or a {path: text} revision that holds it."""
    sides = {
        f"{rev}{index}": {FILE: side} if isinstance(side, str) else side
        for index, pair in enumerate(pairs) for rev, side in zip(("base", "head"), pair[:2])
    }
    inputs = {rev: [FILE, files[FILE]] for rev, files in sides.items()}
    parsed = parse_sources({**inputs, **sources}, compiler())
    trees = {
        rev: Tree(set(files), lambda paths, files=files: {path: files[path] for path in paths},
                  {path: text for path, text in files.items() if path.endswith("/package.json")})
        for rev, files in sides.items()
    }
    ids = {rev: {FILE: rev} for rev in sides}
    scanned = reduce_imports(parsed, inputs, ids, trees, compiler())
    results = []
    for index, pair in enumerate(pairs):
        _, _, measured, table_bounds = (*pair, None, None)[:4]
        base, head = sides[f"base{index}"], sides[f"head{index}"]
        prior, current = scanned[ids[f"base{index}"][FILE]], scanned[ids[f"head{index}"][FILE]]
        apply_bootstrap_bounds(FILE, prior["calls"], measured or {})
        changed = {path for path in base.keys() | head.keys() if base.get(path) != head.get(path)}
        problems = current["problems"]
        compare_sources(
            FILE, prior["calls"], current["calls"], [("//test:control", 120_000, 60_000)], {}, problems,
            opaque=partial(opaque_reason, trees[f"head{index}"], changed, FILE), table_bounds=table_bounds,
        )
        results.append(problems)
    return results, {key: parsed[key] for key in sources}


def pairs(function):
    PAIRS[function.__name__] = function()
    return function


ROW_OPERANDS = ("", ", 2000", ", delay()", ", {retry: 1}")


@pairs
def row_alias_and_restored_default():
    imports = 'import {test as row} from "bun:test";'
    base = imports + "row('legacy', () => {}, {timeout: 1000});"
    return [
        (base, "\n\n" + base),
        *((base, imports + f"row('legacy', () => {{}}{operand});") for operand in ROW_OPERANDS),
    ]


@pairs
def default_and_namespace_hook():
    imports = 'import * as runner from "bun:test";'
    hook = "runner.beforeAll(() => {}"
    base = imports + hook + "); runner.setDefaultTimeout(5000);"
    clean = imports + hook + ", 120_000); runner.setDefaultTimeout(4000);"
    return [
        (base, clean),
        (base, clean.replace("120_000", "120_001")),
        (base, clean.replace("4000", "6000")),
        (base, clean.replace("4000", "guard")),
    ]


@pairs
def options_first_and_bootstrap_measurement():
    imports = 'import {test as row} from "bun:test";'
    base = imports + "row('legacy', {timeout: external()}, () => {});"
    clean = base.replace("external()", "90000")
    measured = {("test/control.test.ts", "row", "external()"): 90_000}
    return [
        (base, clean),
        (base, clean, measured),
        (base, clean.replace("90000", "90001"), measured),
        (base, clean.replace("timeout: 90000", "retry: 1"), measured),
    ]


@pairs
def spread_clock_migrates_without_reidentifying_hook():
    base = 'import {beforeAll} from "bun:test"; import {rowWithLimit} from "./test-limit";'
    base += "beforeAll(...rowWithLimit(() => {}, PARSER_BUILD));"
    clean = base.replace("rowWithLimit", "onScenarioClock").replace("...", "")
    clean = clean.replace("PARSER_BUILD));", "PARSER_BUILD), 965_000);")
    measured = {("test/control.test.ts", "hook", "rowWithLimit(PARSER_BUILD)"): 965_000}
    return [
        (base, clean, measured),
        (base, clean.replace("965_000", "965_001"), measured),
        (clean, base),
    ]


@pairs
def hook_body_edit_keeps_its_position_and_budget():
    imports = 'import { beforeAll, describe } from "bun:test";'
    base = imports + "describe('suite', () => {beforeAll(setup, 730_000); beforeAll(warm, 2000);});"
    edited = base.replace("beforeAll(setup,", "beforeAll(() => { record(); setup(); },")
    return [(base, edited), (base, edited.replace("730_000", "730_001"))]


@pairs
def table_literal_preserves_but_cannot_raise_old_timeout():
    imports = 'import { test as row } from "bun:test";'
    old = imports + "row.each([{name: 'one'}, {name: 'two'}])('$name', () => {});"
    bounded = old.replace("() => {}", "() => {}, 120_000")
    return [(old, bounded), (bounded, bounded.replace("120_000", "120_001")), (imports, bounded)]


@pairs
def first_comparison_uses_exact_audited_table_site_and_ceiling():
    imports = 'import { test } from "bun:test";'
    base = imports + "test.each([{name: 'one'}])('old $name', () => {});"
    bounded = base.replace("old $name", "case $name").replace("() => {}", "() => {}, 266_000")
    measured = {("case $name", "each", 1): 266_000}
    return [
        (base, bounded, None, measured),
        (base, bounded.replace("266_000", "266_001"), None, measured),
        (base, bounded.replace("case $name", "other $name"), None, measured),
        (bounded.replace("266_000", "265_000"), bounded),
    ]


@pairs
def unrelated_shadowed_function_is_not_a_test():
    imports = 'import {test as row} from "bun:test";'
    return [(imports, imports + "function f(row: Function) { row('unrelated', () => {}, external()); }")]


@pairs
def same_file_helper_over_literals_is_evaluated():
    base = 'import { test } from "bun:test";' + (
        "const shortChildSeconds = 60;"
        "const rowLimit = (...children: readonly 'short'[]) =>"
        " (children.length * shortChildSeconds + 30) * 1_000;"
        "function wait(rows: number) { const each = 10_000; return rows * each; }"
        "test('one', async () => {}, rowLimit('short'));"
        "test('three', async () => {}, rowLimit('short', 'short', 'short'));"
        "test('declared', async () => {}, wait(3));"
    )
    return [
        (base, base),
        (base, base.replace("= 60;", "= 600;")),
        (base, base.replace("= 60;", "= 15;").replace("+ 30)", "+ 5)")),
        (base, base.replace("wait(3)", "wait(4)")),
    ]


@pairs
def imported_constant_is_reduced_in_each_revision():
    fixtures = "packages/fixtures"
    unit = f"{fixtures}/src/unit.ts"
    base = {
        f"{fixtures}/package.json": '{"name": "@legion/fixtures", "exports": {"./hang-guard": "./src/hang-guard.ts"}}',
        f"{fixtures}/src/hang-guard.ts":
            'import { UNIT_MS } from "./unit";\nconst GUARD_MS = UNIT_MS * 3;\nexport { GUARD_MS as HANG_GUARD_MS };',
        "test/rows.ts": f'export {{ UNIT_MS as ROW_MS }} from "../{unit}";',
        unit: "export const UNIT_MS = 40_000;",
        FILE: 'import { setDefaultTimeout, test } from "bun:test";\n'
              'import { HANG_GUARD_MS } from "@legion/fixtures/hang-guard";\n'
              'import { ROW_MS } from "./rows";\n'
              "setDefaultTimeout(HANG_GUARD_MS);\ntest('row', async () => {}, ROW_MS + 5_000);",
    }
    return [
        (base, base),
        (base, {**base, unit: "export const UNIT_MS = 100_000;"}),
        (base, {**base, unit: "export const UNIT_MS = 5_000;"}),
        (base, {**base, unit: "export const UNIT_MS = 30_000;"}),
    ]


@pairs
def opaque_timeout_passes_only_while_what_it_reads_is_unchanged():
    measure, unrelated = "test/measure.ts", "test/unrelated.ts"
    control = (
        'import { test } from "bun:test";\n'
        'import { measuredLimit, PARSER_BUILD } from "./measure";\n'
        'import { rowWithLimit } from "./test-limit";\n'
        'import { helper } from "./unrelated";\n'
        "const limit = measuredLimit();\n"
        "function hostTest(name: string, options: number) { test(name, () => helper(), options); }\n"
        "test('measured', () => helper(), Math.max(\n  limit,\n  1_000,\n));\n"
        "hostTest('hosted', measuredLimit());\n"
        "test('clocked', ...rowWithLimit(() => helper(), PARSER_BUILD));\n"
    )
    base = {
        FILE: control,
        measure: "export function measuredLimit() { return Number(process.env.LIMIT); }",
        unrelated: "export function helper() {}",
    }
    return [
        (base, base),
        (base, {**base, unrelated: "export function helper() { return 1; }"}),
        (base, {**base, measure: "export function measuredLimit() { return 600_000; }"}),
        (base, {**base, FILE: control + "test('new', () => {}, 1_000);\n"}),
    ]


UNREDUCED = (
    ("", "rowLimit('short')"),
    ("", "WAIT"),
    ("", "ABSENT"),
    ("const local = (wait: number) => wait;", "local(Number(process.env.WAIT))"),
    ("let wait = 1000;", "wait"),
    ("const loop = (n: number): number => loop(n) + loop(n);", "loop(1)"),
)


@pairs
def new_timeout_the_ratchet_cannot_reduce_is_unknown():
    imports = 'import { test } from "bun:test"; import { rowLimit, WAIT, ABSENT } from "./limits";'
    modules = {"test/limits.ts": "export let WAIT = 1_000; export function rowLimit(kind: string) { return 1_000; }"}
    return [
        ({**modules, FILE: imports + declaration},
         {**modules, FILE: imports + declaration + f"test('one', async () => {{}}, {operand});"})
        for declaration, operand in UNREDUCED
    ]


WORKER_DIRECTORY = "packages/pi-legion"
WORKER = 'import {isParallelWorker as worker} from "@legion/test-fixtures/deadline";'
WORKER += 'import {setDefaultTimeout} from "bun:test"; if (worker()) { setDefaultTimeout(60000); }'
SOURCES["worker"] = [f"{WORKER_DIRECTORY}/worker-clock.ts", WORKER]
PAIRS["worker_default_from_command_preloads"] = [(WORKER, WORKER.replace("60000", "60001"))]

CENSUS_PATH = "web/sample.test.ts"
CENSUS = 'import {describe, test} from "bun:test";'
SOURCES["census-base"] = [CENSUS_PATH, CENSUS + "describe('scope', () => { test('removed', () => {}); });"]
SOURCES["census-head"] = [CENSUS_PATH, CENSUS + "describe('scope', () => { test('kept', () => {}); });"]
SOURCES["census-table"] = [CENSUS_PATH, CENSUS + "test.each([1, 2])('%i', () => {});"]


class BunTimeoutTest(TestCase):
    @classmethod
    def setUpClass(cls):
        results, cls.scans = compare_all([pair for group in PAIRS.values() for pair in group], SOURCES)
        cls.results = {}
        for name, group in PAIRS.items():
            cls.results[name], results = results[:len(group)], results[len(group):]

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
                problems = []
                label, directory, words = bun_commands(rule_graph(records), {}, problems)[0]
                self.assertEqual((label, directory, problems), (public, "pkg", []))
                if timeout == "60000":
                    self.assertEqual(command_timeout(words), 60_000)
                else:
                    with self.assertRaisesRegex(ValueError, "exceeds 60000"):
                        command_timeout(words)

    def test_a_scan_with_no_bun_command_is_unknown(self):
        unparsed = [("//pkg:rows", "sh_test", [("args", ["--junit", "--", "bun", "test"])])]
        for name, records in (("no candidate", []), ("no candidate parses", unparsed)):
            with self.subTest(name), self.assertRaisesRegex(ValueError, "^UNKNOWN: ") as caught:
                bun_commands(rule_graph(records), {}, [])
            self.assertEqual(len(str(caught.exception).splitlines()), 1 + len(records))

    def test_each_problem_is_its_own_prefixed_line(self):
        with redirect_stderr(io.StringIO()) as printed:
            report(ValueError("first problem\nsecond problem"))
        self.assertEqual(printed.getvalue().splitlines(), [
            "::error::Bun timeout ratchet: first problem",
            "::error::Bun timeout ratchet: second problem",
        ])

    def test_row_alias_and_restored_default(self):
        moved, *changed = self.results["row_alias_and_restored_default"]
        self.assertEqual(moved, [])
        for operand, problems in zip(ROW_OPERANDS, changed, strict=True):
            with self.subTest(operand=operand):
                self.assertTrue(problems)

    def test_default_and_namespace_hook(self):
        kept, hook_raised, default_raised, opaque = self.results["default_and_namespace_hook"]
        self.assertEqual(kept, [])
        self.assertIn("rose", hook_raised[0])
        self.assertIn("rose", default_raised[0])
        self.assertIn("literal", opaque[0])

    def test_options_first_and_bootstrap_measurement(self):
        unmeasured, kept, raised, retried = self.results["options_first_and_bootstrap_measurement"]
        self.assertIn("rose", unmeasured[0])
        self.assertEqual(kept, [])
        self.assertIn("rose", raised[0])
        self.assertIn("retries", retried[0])

    def test_spread_clock_migrates_without_reidentifying_hook(self):
        migrated, raised, restored = self.results["spread_clock_migrates_without_reidentifying_hook"]
        self.assertEqual(migrated, [])
        self.assertIn("rose", raised[0])
        self.assertIn("literal", restored[0])

    def test_hook_body_edit_keeps_its_position_and_budget(self):
        kept, raised = self.results["hook_body_edit_keeps_its_position_and_budget"]
        self.assertEqual(kept, [])
        self.assertIn("rose", raised[0])

    def test_table_literal_preserves_but_cannot_raise_old_timeout(self):
        kept, raised, added = self.results["table_literal_preserves_but_cannot_raise_old_timeout"]
        self.assertEqual(kept, [])
        self.assertIn("rose", raised[0])
        self.assertIn("rose", added[0])

    def test_first_comparison_uses_exact_audited_table_site_and_ceiling(self):
        kept, raised, renamed, loosened = self.results["first_comparison_uses_exact_audited_table_site_and_ceiling"]
        self.assertEqual(kept, [])
        self.assertIn("rose", raised[0])
        self.assertIn("rose", renamed[0])
        self.assertIn("rose", loosened[0])

    def test_unrelated_shadowed_function_is_not_a_test(self):
        self.assertEqual(self.results["unrelated_shadowed_function_is_not_a_test"], [[]])

    def test_same_file_helper_over_literals_is_evaluated(self):
        unchanged, raised, lowered, declared = self.results["same_file_helper_over_literals_is_evaluated"]
        self.assertEqual(unchanged, [])
        self.assertIn("rose from 90000 to 630000 ms", raised[0])
        self.assertEqual(lowered, [])
        self.assertIn("rose from 30000 to 40000 ms", declared[0])

    def test_imported_constant_is_reduced_in_each_revision(self):
        unchanged, raised, lowered, lowered_still_slow = self.results["imported_constant_is_reduced_in_each_revision"]
        self.assertEqual(unchanged, [])
        self.assertIn("rose from 120000 to 300000 ms", raised[0])
        self.assertIn("rose from 45000 to 105000 ms", raised[1])
        self.assertEqual(lowered, [])
        self.assertEqual(lowered_still_slow, [])

    def test_opaque_timeout_passes_only_while_what_it_reads_is_unchanged(self):
        unchanged, unrelated_edit, read_edit, file_edit = (
            self.results["opaque_timeout_passes_only_while_what_it_reads_is_unchanged"]
        )
        self.assertEqual(unchanged, [])
        self.assertEqual(unrelated_edit, [])
        for problems, reason in ((read_edit, "it reads test/measure.ts, which changed"), (file_edit, "its file changed")):
            with self.subTest(reason=reason):
                self.assertEqual(len(problems), 3)
                for problem in problems:
                    self.assertIn("UNKNOWN", problem)
                    self.assertTrue(problem.endswith(reason))
                    self.assertNotIn("\n", problem)

    def test_new_timeout_the_ratchet_cannot_reduce_is_unknown(self):
        results = self.results["new_timeout_the_ratchet_cannot_reduce_is_unknown"]
        for (_, operand), problems in zip(UNREDUCED, results, strict=True):
            with self.subTest(operand=operand):
                self.assertEqual(len(problems), 1)
                self.assertIn("UNKNOWN", problems[0])

    def test_worker_default_from_command_preloads(self):
        config = {f"{WORKER_DIRECTORY}/bunfig.toml": '[test]\npreload=["./worker-clock.ts"]'}
        paths = preload_paths(WORKER_DIRECTORY, ["--parallel=4", "--preload=./extra.ts"], config, {})
        self.assertEqual(paths, (f"{WORKER_DIRECTORY}/worker-clock.ts", f"{WORKER_DIRECTORY}/extra.ts"))
        ids = {paths[0]: "worker"}
        self.assertEqual(inherited_default(["--parallel=4"], 5_000, paths, ids, self.scans), 60_000)
        self.assertEqual(inherited_default([], 5_000, paths, ids, self.scans), 5_000)
        self.assertEqual(inherited_default(["--parallel=4"], 5_000, (), ids, self.scans), 5_000)
        self.assertIn("rose", self.results["worker_default_from_command_preloads"][0][0])

    def test_only_static_census_rejects_stale_rows(self):
        case = (CENSUS_PATH, "scope", "removed")
        before = self.scans["census-base"]["staticRows"]
        self.assertEqual(stale_source_rows(before, self.scans["census-head"]["staticRows"], [case]), [case])
        self.assertEqual(stale_source_rows(before, before, [case]), [])
        self.assertIsNone(self.scans["census-table"]["staticRows"])
        self.assertEqual(stale_source_rows(before, self.scans["census-table"]["staticRows"], [case]), [])

    def test_a_changed_module_reaches_the_sources_that_import_it(self):
        files = {
            "packages/fixtures/package.json": '{"name": "@legion/fixtures", "exports": {"./hang-guard": "./src/hang-guard.ts"}}',
            "packages/fixtures/src/hang-guard.ts": 'export { UNIT_MS as HANG_GUARD_MS } from "./unit";',
            "packages/fixtures/src/unit.ts": "export const UNIT_MS = 1_000;",
            "test/a.test.ts": 'import {\n  HANG_GUARD_MS,\n} from "@legion/fixtures/hang-guard";',
            "test/b.test.ts": 'import { other } from "./other.js";',
            "test/other.ts": "export const other = 1;",
        }
        tree = Tree(set(files), lambda paths: {path: files[path] for path in paths},
                    {path: text for path, text in files.items() if path.endswith("/package.json")})
        sources = {"test/a.test.ts", "test/b.test.ts"}
        self.assertEqual(tree.reaching(sources, {"packages/fixtures/src/unit.ts"}), {"test/a.test.ts"})
        self.assertEqual(tree.reaching(sources, {"test/other.ts"}), {"test/b.test.ts"})
        self.assertEqual(tree.reaching(sources, {"docs/notes.md"}), set())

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
