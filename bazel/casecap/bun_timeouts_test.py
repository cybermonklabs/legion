"""Small controls for the Bun syntax and comparison checks; no test bodies are run.

Each start of node loads TypeScript for about a second, so the class reads every fixture in one
reader run, plus one run per round of an imported constant's chain."""

import io
import json
import os
import subprocess
from contextlib import chdir, redirect_stdout
from functools import partial
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest import TestCase, main
from unittest.mock import patch

from bazel_patterns import RuleGraph
from casecap import bun_timeouts
from casecap.bun_timeouts import (
    DISCOVERY,
    Tree,
    apply_bootstrap_bounds,
    bun_commands,
    callers_of,
    command_timeout,
    compare_sources,
    config_values,
    inherited_default,
    mocked_modules,
    modeled_wrappers,
    opaque_reason,
    parse_sources,
    preload_paths,
    reduce_imports,
    registration_scope,
    stale_source_rows,
    syntax_inputs,
    workspace_exports,
    wrap_imports,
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
            {"name": key, "stringDictValue": [{"key": item, "value": value} for item, value in values.items()]}
            if isinstance(values, dict) else {"name": key, "stringListValue": values}
            for key, values in attributes
        ],
    }}) for name, kind, attributes in records)


def tree_of(files):
    return Tree(set(files), lambda paths: {path: files[path] for path in paths},
                {path: text for path, text in files.items() if path.rsplit("/", 1)[-1] == "package.json"})


def compare_all(pairs, sources):
    """The problems of each (base, head[, measured[, table_bounds[, preloads]]]) pair, and the plain
    scans of `sources`. A side is the control file's text, or a {path: text} revision that holds it;
    `preloads` names files of both sides that the command preloads. Each test file of a side is
    scanned too, so that its calls of a wrapper are read, but only the control file is compared."""
    pairs = [(*pair, *(None, None, ())[len(pair) - 2:]) for pair in pairs]
    sides = {
        f"{rev}{index}": {FILE: side} if isinstance(side, str) else side
        for index, pair in enumerate(pairs) for rev, side in zip(("base", "head"), pair[:2])
    }
    ids = {rev: {path: f"{rev}|{path}" for path in files if DISCOVERY.search(path)} for rev, files in sides.items()}
    inputs = {key: [path, sides[rev][path]] for rev, table in ids.items() for path, key in table.items()}
    preloaded = {
        f"{rev}@{path}": [path, sides[rev][path]]
        for index, pair in enumerate(pairs) for rev in (f"base{index}", f"head{index}")
        for path in pair[4] if path in sides[rev]
    }
    parsed = parse_sources({**inputs, **preloaded, **sources}, compiler())
    trees = {rev: tree_of(files) for rev, files in sides.items()}
    given = wrap_imports(parsed, inputs, ids, trees, compiler())
    mocked = {
        (rev, path): mocked_modules(trees[rev], {
            path: parsed[key],
            **{name.split("@", 1)[1]: parsed[name] for name in preloaded if path == FILE and name.startswith(f"{rev}@")},
        })
        for rev, table in ids.items() for path, key in table.items()
    }
    scanned = reduce_imports(parsed, inputs, ids, trees, compiler(), mocked, given, {})
    results = []
    for index, (_, _, measured, table_bounds, preloads) in enumerate(pairs):
        base, head = sides[f"base{index}"], sides[f"head{index}"]
        prior, current = scanned[ids[f"base{index}"][FILE]], scanned[ids[f"head{index}"][FILE]]
        apply_bootstrap_bounds(FILE, prior["calls"], measured or {})
        changed = {path for path in base.keys() | head.keys() if base.get(path) != head.get(path)}
        heads = (trees[f"head{index}"], trees[f"base{index}"])
        rev = f"head{index}"
        modeled = modeled_wrappers(heads[0], scanned, ids[rev], given, rev)
        problems = bun_timeouts.source_problems(FILE, prior["problems"], current["problems"], changed)
        compare_sources(
            FILE, prior["calls"], current["calls"], [("//test:control", 120_000, 60_000)], {}, problems,
            opaque=partial(opaque_reason, heads, changed, set(preloads), callers_of(heads, changed), modeled, FILE),
            table_bounds=table_bounds,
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
def literal_on_a_direct_dynamic_import():
    source = 'const { test: row } = await import("bun:test"); row("legacy", () => {}, 5000);'
    return [(source, source), (source, source.replace("5000", "6000"))]


@pairs
def literal_through_a_direct_require_or_deferred_alias():
    sources = (
        'const { test: row } = require("bun:test"); row("legacy", () => {}, 5000);',
        ('import * as runner from "bun:test"; '
         'function register() { const row = alias.test; row("legacy", () => {}, 5000); } '
         'const alias = runner; register();'),
    )
    return [(source, source.replace("5000", "6000")) for source in sources]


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
        "package.json": '{"workspaces": ["packages/fixtures"]}',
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
        "test/test-limit.ts": "export function rowWithLimit(...args: unknown[]) { return args; }",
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


@pairs
def redefined_or_reassigned_helper_is_unknown():
    imports = 'import { beforeAll, describe, test } from "bun:test";\n'
    twice = imports + (
        'describe("suite", () => {\n  function limit() { return 1_000; }\n  function limit() { return 600_000; }\n'
        '  beforeAll(async () => {}, limit());\n  test("slow", async () => {}, limit());\n});\n')
    reassigned = imports + (
        "function limit() { return 1_000; }\n// @ts-ignore\nlimit = () => 600_000;\n"
        'beforeAll(async () => {}, limit());\ntest("slow", async () => {}, limit());\n')
    return [(imports, twice), (imports, reassigned)]


LIMITED = 'import { test } from "bun:test";\nimport { LIMIT } from "./limits";\ntest("b", async () => {}, LIMIT);\n'


@pairs
def an_import_resolves_as_bun_does_or_is_unknown():
    sibling = {FILE: LIMITED, "test/limits.ts": "export const LIMIT = 30_000;\n"}
    directory = {FILE: LIMITED.replace("./limits", "./climits"), "test/climits/index.ts": "export const LIMIT = 30_000;\n"}
    workspace = {
        FILE: LIMITED.replace("./limits", "@fx/lim/x"),
        "package.json": '{"workspaces": ["lim"]}',
        "lim/package.json": '{"name": "@fx/lim", "exports": {"./x": {"bun": "./decoy.ts", "import": "./real.ts"}}}',
        "lim/decoy.ts": "export const LIMIT = 30_000;\n",
        "lim/real.ts": "export const LIMIT = 600_000;\n",
    }
    return [
        (sibling, {**sibling, "test/limits.tsx": "export const LIMIT = 600_000;\n"}),
        (directory, {**directory, "test/climits/package.json": '{"main": "real.ts"}',
                     "test/climits/real.ts": "export const LIMIT = 600_000;\n"}),
        (workspace, {**workspace, "lim/package.json":
                     '{"name": "@fx/lim", "exports": {"./x": {"import": "./real.ts", "bun": "./decoy.ts"}}}'}),
    ]


@pairs
def a_mocked_constant_is_unknown():
    test_file = LIMITED.replace("{ test }", "{ mock, test }")
    base = {FILE: test_file, "test/limits.ts": "export const LIMIT = 30_000;\n"}
    mocking = 'mock.module("./limits", () => ({ LIMIT: 600_000 }));\n'
    preload = "test/preload.ts"
    small = {FILE: test_file.replace("./limits", "./small").replace('test("b", async () => {}, LIMIT);\n', ""),
             "test/small.ts": "export const LIMIT = 5_000;\n"}
    return [
        (base, {**base, FILE: test_file.replace('test("b"', mocking + 'test("b"')}),
        (base, {**base, preload: 'import { mock } from "bun:test";\n' + mocking}, None, None, (preload,)),
        (small, {**small, FILE: small[FILE] + mocking.replace("limits", "small") + 'test("slow", async () => {}, LIMIT);\n'}),
        (base, {**base, preload: 'import { mock } from "bun:test";\nmock.module("node:fs", () => ({}));\n'}, None, None, (preload,)),
    ]


@pairs
def opaque_reads_are_compared_in_both_trees():
    measured = {
        FILE: 'import { test } from "bun:test";\nimport { measuredLimit } from "./measure";\n'
              'test("m", async () => {}, measuredLimit());\n',
        "test/measure.ts": 'import pages from "./pages.json";\nexport function measuredLimit() { return pages.length; }\n',
        "test/pages.json": "[]",
        "test/other.json": "[]",
    }
    shadow = {FILE: LIMITED, "test/limits.ts": "export const LIMIT = 30_000;\n",
              "test/limits/index.ts": "export const LIMIT = 600_000;\n"}
    remap = {
        FILE: 'import { test } from "bun:test";\nimport { measuredLimit } from "@fx/lim/x";\n'
              'test("r", async () => {}, measuredLimit());\n',
        "package.json": '{"workspaces": ["lim"]}',
        "lim/package.json": '{"name": "@fx/lim", "exports": {"./x": "./a.ts"}}',
        "lim/a.ts": "export function measuredLimit() { return 1_000; }\n",
        "lim/b.ts": "export function measuredLimit() { return Number(process.env.LIMIT); }\n",
    }
    return [
        (measured, {**measured, "test/pages.json": "[1]"}),
        (measured, {**measured, "test/other.json": "[1]"}),
        (shadow, {path: text for path, text in shadow.items() if path != "test/limits.ts"}),
        (remap, {**remap, "lim/package.json": '{"name": "@fx/lim", "exports": {"./x": "./b.ts"}}'}),
    ]


@pairs
def options_objects_that_hide_a_timeout():
    imports = 'import { test } from "bun:test";\n'
    spread = imports + 'const opts = { timeout: 30_000 };\ntest("a", () => {}, { ...opts });\n'
    imported = {FILE: imports + 'import { timeout } from "./limits";\ntest("a", () => {}, { timeout });\n',
                "test/limits.ts": "export let timeout = 30_000;\n"}
    local = imports + 'const timeout = 30_000;\ntest("a", () => {}, { timeout });\n'
    return [
        (spread, spread.replace("30_000", "600_000")),
        (imported, {**imported, "test/limits.ts": "export let timeout = 600_000;\n"}),
        (local, local.replace("30_000", "600_000")),
    ]


ROW_WAITS = (
    'import { beforeEach, setDefaultTimeout } from "bun:test";\n'
    "export function rowWaits(rowBoundMs: number) {\n  setDefaultTimeout(rowBoundMs);\n  beforeEach(() => {});\n}\n"
)
GATE = (
    'import { test as bunTest } from "bun:test";\nexport function hostGate() {\n  return {\n    missing: false,\n'
    "    test: (name: string, fn: () => void, options?: number) => {\n      bunTest(name, fn, options);\n    },\n"
    "  };\n}\n"
)
UNMOUNT = (
    'import { test as bunTest } from "bun:test";\n'
    "export function test(label: string, body: () => unknown, options?: number): void {\n"
    "  bunTest(label, body, options);\n}\n"
    "test.each = ((table: readonly unknown[]) =>\n"
    "  (label: string, body: (...args: unknown[]) => unknown, options?: number) =>\n"
    "    bunTest.each([...table])(label, body, options)) as typeof bunTest.each;\n"
)


@pairs
def a_wrapper_is_read_at_each_call():
    waits = 'import { test } from "bun:test";\nimport { rowWaits } from "./row-waits";\nrowWaits(30_000);\ntest("row", async () => {});\n'
    waits_base = {FILE: waits, "test/row-waits.ts": ROW_WAITS}
    gated = 'import { hostGate } from "./host-tools";\nconst gate = hostGate();\ngate.test("slow", () => {}, 30_000);\n'
    gate_base = {FILE: gated, "test/host-tools.ts": GATE}
    unmounted = 'import { test } from "./unmounting-test";\ntest("row", () => {}, 30_000);\ntest.each([1])("each %i", () => {}, 30_000);\n'
    unmount_base = {FILE: unmounted, "test/unmounting-test.ts": UNMOUNT}
    return [
        (waits_base, {**waits_base, FILE: waits.replace("30_000", "600_000")}),
        (waits_base, {**waits_base, FILE: waits.replace("30_000", "20_000")}),
        (gate_base, {**gate_base, FILE: gated + 'gate.test("new", () => {}, 900_000);\n'}),
        (unmount_base, {**unmount_base, FILE: unmounted.replace("30_000", "600_000")}),
    ]


@pairs
def a_wrapper_site_is_unknown_when_a_caller_it_cannot_read_changes():
    relay = 'export { rowWaits } from "./control.test";\n'
    caller = 'import { rowWaits } from "./relay";\nrowWaits(30_000);\n'
    base = {FILE: ROW_WAITS, "test/relay.ts": relay, "test/caller.test.ts": caller}
    escaping = ('import { setDefaultTimeout } from "bun:test";\n'
                "export function rowWaits(rowBoundMs: number) {\n  setDefaultTimeout(rowBoundMs * 2);\n}\n")
    direct = {FILE: ROW_WAITS, "test/caller.test.ts": 'import { rowWaits } from "./control.test";\nrowWaits(30_000);\n'}
    return [
        (base, {**base, "test/caller.test.ts": caller.replace("30_000", "600_000")}),
        ({**base, FILE: escaping}, {**base, FILE: escaping, "test/caller.test.ts": caller.replace("30_000", "600_000")}),
        (direct, {**direct, "test/caller.test.ts": direct["test/caller.test.ts"].replace("30_000", "600_000")}),
        (base, {**base, "test/unrelated.test.ts": 'import { test } from "bun:test";\ntest("x", () => {});\n'}),
    ]


IMP = 'import { test } from "bun:test";\n'


@pairs
def every_registration_form_is_read_or_unknown():
    return [
        ("", 'import { test } from "bun\\u003atest";\ntest("slow", async () => {}, 600_000);\n'),
        ("", 'test("slow", async () => {}, 600_000);\n'),
        (IMP, IMP + 'test.apply(null, ["slow", async () => {}, 600_000]);\n'),
        (IMP, IMP + 'function reg(t: typeof test) { t("slow", async () => {}, 600_000); }\nreg(test);\n'),
        (IMP, IMP + 'const [t] = [test];\nt("slow", async () => {}, 600_000);\n'),
        (IMP, IMP + 'const r = /x/;\nr.test("x");\ntest("quick", async () => {}, 1_000);\n'),
    ]


@pairs
def bun_bindings_are_read_or_refused():
    namespace = 'import * as runner from "bun:test";\n'
    base = {FILE: namespace + LIMITED.removeprefix(IMP).replace('test("b"', 'runner.test("b"'),
            "test/limits.ts": "export const LIMIT = 30_000;"}
    replacement = 'const { mock: { module: m } } = runner;\nm("./limits", () => ({ LIMIT: 600_000 }));\n'
    return [
        (namespace, namespace + "const { ...all } = runner;\nall.setDefaultTimeout(600_000);"),
        (namespace, namespace + 'const k = "setDefaultTimeout";\nconst { [k]: f } = runner;\nf(600_000);'),
        (base, {**base, FILE: base[FILE].replace("runner.test(", replacement + "runner.test(")}),
        (namespace, namespace + "const { jest: { setTimeout: st } } = runner;\nst(600_000);"),
        (namespace, namespace + 'const { ["setDefaultTimeout"]: st } = runner;\nst(30_000);'),
        (namespace, namespace + 'const { describe, test } = runner;\ndescribe("suite", () => test("row", () => {}, 1000));'),
        (namespace, namespace + 'const { setDefaultTimeout: f = () => {} } = runner;\nf(600_000);'),
        (namespace, namespace + "const [unread] = runner;\nunread(600_000);"),
    ]


@pairs
def bun_references_are_read_or_refused():
    return [("", source) for source in (
        'import runner from "bun:test"; runner.setDefaultTimeout(600_000);',
        'const { default: d } = await import("bun:test"); d.setDefaultTimeout(600_000);',
        'import { default as runner } from "bun:test"; runner.setDefaultTimeout(600_000);',
    )]


@pairs
def helper_can_be_changed_at_runtime():
    body = 'test("slow", () => {}, limit(1000));'
    return [(IMP, IMP + helper + body) for helper in (
        "function limit(ms: number) { const unused = (ms = 600_000); return ms; }\n",
        'function limit(ms: number) { return ms; }\neval("limit = () => 600_000");\n',
    )]


@pairs
def config_paths_can_shadow_a_workspace_export():
    base = {
        FILE: LIMITED.replace("./limits", "@fx/limits"),
        "package.json": '{"workspaces": ["limits"]}',
        "limits/package.json": '{"name":"@fx/limits","exports":"./index.ts"}',
        "limits/index.ts": "export const LIMIT = 30_000;",
        "test/shadow.ts": "export const LIMIT = 600_000;",
        "test/other/@fx/limits.ts": "export const LIMIT = 600_000;",
        "test/base-options.json": '{"compilerOptions":{"paths":{"@fx/*":["./*"]}}}',
    }
    remap = '{"compilerOptions":{"paths":{"@fx/limits":["./shadow.ts"]}}}'
    extended = {**base, "test/tsconfig.json": '{"extends":"./base-options.json"}'}
    return [(base, {**base, **edits}) for edits in (
        {"test/tsconfig.json": remap},
        {"test/jsconfig.json": remap},
        {"test/tsconfig.json": "{}", "test/jsconfig.json": remap},
        {"test/jsconfig.json": '{"compilerOptions":{"baseUrl":"./other"}}'},
    )] + [(extended, {**extended, "test/base-options.json":
                     '{// remap\n"compilerOptions":{"paths":{"@fx/*":["./shadow.ts",],},},}'})]


@pairs
def indirect_mock_makes_the_imported_value_unknown():
    base = {FILE: LIMITED, "test/limits.ts": "export const LIMIT = 30_000;"}
    return [(base, {**base, FILE: LIMITED.replace("{ test }", "{ test, mock }").replace('test("b"', call + 'test("b"')})
            for call in (
                'mock.module.call(mock, "./limits", () => ({ LIMIT: 600_000 }));\n',
                'const k = "module"; (mock as any)[k]("./limits", () => ({ LIMIT: 600_000 }));\n',
                '(Bun as any).jest(import.meta.path).mock.module("./limits", () => ({ LIMIT: 600_000 }));\n',
                'Reflect.get(mock, "module")("./limits", () => ({ LIMIT: 600_000 }));\n',
            )]


@pairs
def wrapper_must_pass_through_modeled_arguments():
    caller = "test/caller.test.ts"
    direct = 'import { rowWaits } from "./control.test";\nrowWaits(30_000);\n'
    base = {FILE: ROW_WAITS, caller: direct}
    return [
        (base, {FILE: ROW_WAITS.replace("rowBoundMs: number", "rowBoundMs: number = 600_000"),
                caller: direct.replace("30_000", "")}),
        (GATE, GATE.replace("    test:", "    slow:")),
        (base, {**base, caller: 'import * as rw from "./control.test";\n' + direct + 'rw.rowWaits(600_000);\n'}),
    ]


@pairs
def preexisting_opaque_registration_does_not_hide_new_rows():
    source = IMP + 'const execTest = group === "exec" ? test : undefined;\nexecTest?.("a", () => {});\n'
    setup = 'import { hostGate } from "./host-tools";\nconst gate = hostGate();\ngate.test("a", () => {});\n'
    base = {FILE: setup, "test/host-tools.ts": GATE}
    return [
        (source, source + 'execTest?.("slow", () => {}, 600_000);'),
        (base, {**base, FILE: setup + "console.log(gate.missing);"}),
    ]


WORKER_DIRECTORY = "packages/pi-legion"
WORKER = 'import {isParallelWorker as worker} from "@legion/test-fixtures/deadline";'
WORKER += 'import {setDefaultTimeout} from "bun:test"; if (worker()) { setDefaultTimeout(60000); }'
SOURCES["worker"] = [f"{WORKER_DIRECTORY}/worker-clock.ts", WORKER]
PAIRS["worker_default_from_command_preloads"] = [(WORKER, WORKER.replace("60000", "60001"))]
SOURCES["scoped-object-loader"] = [
    FILE,
    ('import { plugin } from "bun";\nplugin({ name: "fixture", setup(build) { '
     'build.module("@probe/external", () => ({ loader: "object", exports: { value: () => 1 } })); } });'),
]
SOURCES["guarded-object-loader"] = [
    FILE,
    ('import { plugin } from "bun";\nif (import.meta.main) {\n  plugin({ name: "fixture", setup(build) { '
     'build.module("@probe/external", () => ({ loader: "object", exports: { value: () => 1 } })); } });\n}\n'),
]
SOURCES["safe-bun-receiver"] = [
    FILE,
    ('import { spyOn } from "bun:test"; const spawn = Bun.spawn;\n'
     'spyOn(Bun, "spawn"); Reflect.apply(spawn, Bun, args);'),
]
SOURCES["loader-receiver"] = [FILE, 'import { spyOn } from "bun:test"; spyOn(Bun, "plugin");']
SOURCES["empty-loader"] = [FILE, 'Bun.plugin({ name: "empty", setup() {} });']
SOURCES["global-loader"] = [FILE, 'globalThis.Bun.plugin({ setup(build) { build.onLoad({ filter: /limit/ }, load); } });']
SOURCES["computed-global-loader"] = [
    FILE, 'const runtime = globalThis[key]; runtime.plugin({ setup(build) { build.onLoad({}, load); } });',
]
SOURCES["global-controls"] = [
    FILE, ('import { jest } from "bun:test"; globalThis.jest = jest; typeof globalThis.Bun; '
           'const registry = globalThis[key]; if (registry) String(registry);'),
]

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
        for args in (["--timeout=61000"], ["--timeout=$WAIT"], ["--rerun-each", "2"], ["--retry=1"],
                     ["--conditions=custom"], ["--conditions", "custom"]):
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

    def test_first_adoption_resolves_command_preloads_before_checking_audit(self):
        directory = "packages/pi-legion"
        config = f"{directory}/bunfig.toml"
        added = f"{directory}/added.ts"
        files = {
            **dict.fromkeys(bun_timeouts._TABLE_DECISIVE_FILES, ""),
            "bazel/casecap/bun_timeouts.py": "",
            "bazel/bun/defs.bzl": "def _runner_test(): pass\ndef bun_test(): pass\n",
            f"{directory}/package.json": '{"scripts":{"test:main":"bun test --preload=./extra.ts"}}',
            f"{directory}/BUILD.bazel": 'bun_test(name="bun_test")\nbun_test(name="bun_test_plugin")\n',
            "packages/test-fixtures/package.json": '{"exports":{"./deadline":null,"./row-clock":null,"./row-deadline":null}}',
            f"{directory}/extra.ts": "export {};",
            f"{directory}/row.test.ts": 'import { test } from "bun:test"; test("row", () => {});',
        }
        args = ["$(rlocationpath @bun//:bun)", "members", directory, "--junit", "--", "bun", "run", "test:main"]
        records = []
        for name in ("bun_test", "bun_test_plugin"):
            public = f"//{directory}:{name}"
            runner = public + "_service"
            records += [
                (public, "timed_service_test", [("args", args), ("service", [runner])]),
                (runner, "service_test_binary", [("args", args), ("env", {"LEGION_CASE_CAP_TARGET": public})]),
            ]
        graph = rule_graph(records)
        problems = []
        resolved = {}
        resolve_launches = bun_timeouts.resolved_table_launch_inputs

        def record_resolutions(*args):
            inputs = resolve_launches(*args)
            resolved.update(inputs)
            return inputs

        git_config = {"GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull}
        with TemporaryDirectory() as scratch, chdir(scratch), patch.dict(os.environ, git_config):
            for path, text in files.items():
                target = Path(path)
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_text(text)
            subprocess.run(["git", "init", "-q", "--template="], check=True)
            subprocess.run(["git", "add", "--", *files], check=True)
            subprocess.run(
                ["git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
                 "commit", "-qm", "before adoption"],
                check=True,
            )
            # A launch config edit triggers the comparison. It adds a preload the base tree lacks,
            # so that preload resolves only in the head tree, which the launch runs.
            Path(config).write_text('[test]\npreload = ["./added.ts"]\n')
            Path(added).write_text("export {};")
            subprocess.run(["git", "add", "--", added], check=True)
            with (
                patch.object(bun_timeouts, "timeout_compiler", compiler),
                patch.object(bun_timeouts, "resolved_table_launch_inputs", side_effect=record_resolutions),
            ):
                bun_timeouts.check(graph, "HEAD", graph, problems)
        # Each tracked preload must resolve; only then can the audit reject these synthetic inputs.
        self.assertEqual(len(problems), 1, problems)
        self.assertRegex(problems[0], r"^UNKNOWN: audited Bun table timeout inputs differ at \d+ path\(s\)")
        self.assertEqual(
            {key: value for key, value in resolved.items() if key.endswith(" resolved preloads")},
            {
                "//packages/pi-legion:bun_test resolved preloads": f'["{added}","{directory}/extra.ts"]',
                "//packages/pi-legion:bun_test_plugin resolved preloads": f'["{added}","{directory}/extra.ts"]',
            },
        )

    def test_each_problem_is_its_own_inventory_finding(self):
        problems = []
        with patch.object(bun_timeouts, "tree_objects", side_effect=ValueError("first problem\nsecond problem")):
            bun_timeouts.check(None, "base", None, problems)
        self.assertEqual(problems, ["first problem", "second problem"])

    def test_row_alias_and_restored_default(self):
        moved, *changed = self.results["row_alias_and_restored_default"]
        self.assertEqual(moved, [])
        for operand, problems in zip(ROW_OPERANDS, changed, strict=True):
            with self.subTest(operand=operand):
                self.assertTrue(problems)

    def test_literal_on_a_direct_dynamic_import(self):
        unchanged, raised = self.results["literal_on_a_direct_dynamic_import"]
        self.assertEqual(unchanged, [])
        self.assertIn("timeout rose from 5000 to 6000", raised[0])

    def test_literal_through_a_direct_require_or_deferred_alias(self):
        for form, raised in zip(
            ("direct require", "deferred alias"),
            self.results["literal_through_a_direct_require_or_deferred_alias"],
            strict=True,
        ):
            with self.subTest(form):
                self.assertTrue(raised)
                self.assertIn("timeout rose from 5000 to 6000", raised[0])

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

    def assert_unknown(self, problems, count, reason=""):
        self.assertEqual(len(problems), count, problems)
        for problem in problems:
            self.assertIn("UNKNOWN", problem)
            self.assertTrue(problem.endswith(reason), problem)

    def test_redefined_or_reassigned_helper_is_unknown(self):
        twice, reassigned = self.results["redefined_or_reassigned_helper_is_unknown"]
        self.assert_unknown(twice, 2)
        self.assert_unknown(reassigned, 2)

    def test_an_import_resolves_as_bun_does_or_is_unknown(self):
        sibling, directory, reordered = self.results["an_import_resolves_as_bun_does_or_is_unknown"]
        self.assert_unknown(sibling, 1, "it reads ./limits, which the check cannot resolve to one file")
        self.assert_unknown(directory, 1, "it reads ./climits, which the check cannot resolve to one file")
        self.assertIn("rose from 30000 to 600000 ms", reordered[0])

    def test_a_mocked_constant_is_unknown(self):
        same_file, preload, new_site, unrelated = self.results["a_mocked_constant_is_unknown"]
        self.assert_unknown(same_file, 1, "its file changed")
        self.assert_unknown(preload, 1, "a preload of its command changed: test/preload.ts")
        self.assert_unknown(new_site, 1, "its file changed")
        self.assertEqual(unrelated, [])

    def test_opaque_reads_are_compared_in_both_trees(self):
        json_read, json_unread, shadow, remap = self.results["opaque_reads_are_compared_in_both_trees"]
        self.assert_unknown(json_read, 1, "it reads test/pages.json, which changed")
        self.assertEqual(json_unread, [])
        self.assertIn("rose from 120000 to 600000 ms", shadow[0])
        self.assert_unknown(remap, 1, "what it reads resolves to other files than at the base")

    def test_options_objects_that_hide_a_timeout(self):
        spread, imported, local = self.results["options_objects_that_hide_a_timeout"]
        self.assertIn("computed or spread Bun test options are not allowed", spread[0])
        self.assert_unknown(spread[1:], 1, "its file changed")
        self.assert_unknown(imported, 1, "it reads test/limits.ts, which changed")
        self.assertIn("rose from 30000 to 600000 ms", local[0])

    def test_a_wrapper_is_read_at_each_call(self):
        raised, lowered, gated, unmounted = self.results["a_wrapper_is_read_at_each_call"]
        self.assertIn('Bun default ["setDefaultTimeout",1]: timeout rose from 30000 to 600000 ms', raised[0])
        self.assertEqual(lowered, [])
        self.assertIn('Bun row ["new",1]: timeout rose from 60000 to 900000 ms or is not listed', gated[0])
        self.assertEqual(len(unmounted), 2, unmounted)
        for problem in unmounted:
            self.assertIn("rose from 30000 to 600000 ms", problem)

    def test_a_wrapper_site_is_unknown_when_a_caller_it_cannot_read_changes(self):
        relayed, escaping, direct, unrelated = self.results["a_wrapper_site_is_unknown_when_a_caller_it_cannot_read_changes"]
        self.assert_unknown(relayed, 1, "a file that calls it changed: test/caller.test.ts")
        self.assert_unknown(escaping, 1, "a file that calls it changed: test/caller.test.ts")
        self.assertEqual(direct, [])
        self.assertEqual(unrelated, [])

    def test_plain_import_of_wrapper_module_keeps_caller_in_scope(self):
        provider, caller = "test/host-tools.ts", "test/caller.test.ts"
        gate = GATE + 'export function skipWithout(): boolean { return false; }\n'
        source = 'import { skipWithout } from "./host-tools";\nskipWithout();\n'
        with self.subTest(name="plain direct import"):
            err, _, _ = self.check_change({provider: gate, caller: source}, {caller: source + "\n"}, [(caller, provider)])
            self.assertRegex(err, rf"{provider}:[^\n]*timeout is UNKNOWN[^\n]*a file that calls it changed: {caller}")

        unrelated = 'const entry = "./other";\nawait import(entry);\n'
        base = {caller: unrelated, provider: gate, "test/other.ts": "export const other = 1;"}
        with self.subTest(name="unrelated literal load"):
            err, _, _ = self.check_change(base, {caller: unrelated + "\n"}, [(caller, provider)])
            self.assertEqual(err, "")

    def test_literal_loader_routes_without_a_companion_import(self):
        base, edits, commands, expected = {}, {}, [], []
        for name, setup, expression in (
            ("require", "", 'require("./host-tools")'),
            ("dynamic import", "", '(await import("./host-tools"))'),
            ("import.meta.require", "", 'import.meta.require("./host-tools")'),
            ("module.require", "", 'module.require("./host-tools")'),
            ("import equals require", 'import ht = require("./host-tools");\n', "ht"),
            ("literal import inside constructor string", 'const F = (async () => {})["con" + "structor"];\n',
             '''(await F("return await import('./host-tools')")())'''),
        ):
            for mutation in ("raise", "add"):
                slug = f"{len(commands)}-{mutation}"
                provider, caller = f"test/host-tools-{slug}.ts", f"test/caller-{slug}.test.ts"
                start = setup.replace("./host-tools", f"./host-tools-{slug}")
                target = expression.replace("./host-tools", f"./host-tools-{slug}")
                row = target + '.hostGate().test("a", () => {}, 30_000);\n'
                raised = row.replace("30_000", "900_000")
                base.update({provider: GATE, caller: start + row})
                edits[caller] = start + (raised if mutation == "raise" else row + raised.replace('"a"', '"b"'))
                commands.append((caller, provider))
                expected.append((name, mutation, provider, caller))
        err, _, _ = self.check_change(base, edits, commands)
        for name, mutation, provider, caller in expected:
            with self.subTest(name=name, mutation=mutation):
                self.assertRegex(err, rf"{provider}:[^\n]*timeout is UNKNOWN[^\n]*a file that calls it changed: {caller}")

    def test_direct_and_reexported_wrapper_calls_are_read_or_refused(self):
        direct = "test/direct.test.ts"
        indirect = "test/indirect.test.ts"
        provider = "test/host-tools.ts"
        relay = "test/relay.ts"
        plain, benign = "test/plain.test.ts", "test/benign.test.ts"
        benign_provider = "test/benign-host-tools.ts"
        plain_row = 'hostGate().test("a", () => {}, 30_000);\n'
        row = 'g().test("a", () => {}, 30_000);\n'
        base = {
            provider: GATE,
            relay: 'export { hostGate as g } from "./host-tools";\n',
            direct: 'import { hostGate as g } from "./host-tools";\n' + row,
            indirect: 'import { g } from "./relay";\n' + row,
            plain: 'import { hostGate } from "./host-tools";\n' + plain_row,
            benign: 'import { hostGate } from "./benign-host-tools";\n' + plain_row,
            benign_provider: GATE,
        }
        edits = {path: base[path].replace("30_000", "900_000") for path in (direct, indirect, plain)}
        edits[benign] = base[benign] + "console.log(hostGate().missing);\n"
        err, _, _ = self.check_change(base, edits, [
            (direct, provider), (indirect, relay, provider), (plain, provider), (benign, benign_provider),
        ])
        with self.subTest(name="direct named alias"):
            self.assertRegex(err, rf"{direct}:[^\n]*Bun row[^\n]*timeout rose from 30000 to 900000")
        with self.subTest(name="named re-export"):
            self.assertRegex(err, rf"{provider}:[^\n]*timeout is UNKNOWN[^\n]*a file that calls it changed: {indirect}")
        with self.subTest(name="direct wrapper raise"):
            self.assertRegex(err, rf"{plain}:[^\n]*Bun row[^\n]*timeout rose from 30000 to 900000")
        with self.subTest(name="benign modeled caller"):
            self.assertNotIn(benign_provider, err)

    def test_loader_routes_from_modeled_callers_stay_in_scope(self):
        known = 'import { hostGate } from "./host-tools";\nhostGate().test("a", () => {}, 30_000);\n'
        bound = 'import { createRequire } from "node:module";\n'
        base, edits, commands, expected = {}, {}, [], []
        for name, setup, expression, loader, companion_optional in (
            ("FEFF literal", "", '(await import\ufeff("./host-tools"))', "", False),
            ("FEFF computed", 'const getPath = () => "./host-tools";\n', '(await import\ufeff(getPath()))', "", False),
            ("imported require", 'import { require } from "./loader";\n', 'require("./host-tools")',
             bound + 'export const require = createRequire(import.meta.url);\n', True),
            ("destructured require", 'function load({ require }: any) { return require("./host-tools"); }\n',
             'load({ require })', "", True),
            ("parameter require", 'function load(require: any) { return require("./host-tools"); }\n',
             'load(Object.values({ require })[0])', "", True),
            ("literal require", "", 'require("./host-tools")', "", False),
            ("destructured literal import", 'const { hostGate: g } = await import("./host-tools");\n', '({ hostGate: g })', "", False),
        ):
            for prefix in (("", known) if companion_optional else (known,)):
                slug = len(commands)
                provider, caller = f"test/host-tools-{slug}.ts", f"test/caller-{slug}.test.ts"
                loader_path = f"test/loader-{slug}.ts"
                start = (prefix + setup).replace("./host-tools", f"./host-tools-{slug}").replace("./loader", f"./loader-{slug}")
                target = expression.replace("./host-tools", f"./host-tools-{slug}")
                row = target + '.hostGate().test("b", () => {}, 30_000);\n'
                base.update({provider: GATE, caller: start + row})
                edits[caller] = start + row.replace("30_000", "900_000")
                members = (caller, provider)
                if loader:
                    base[loader_path] = loader
                    members += (loader_path,)
                commands.append(members)
                expected.append((name, bool(prefix), provider, caller))
        err, _, _ = self.check_change(base, edits, commands)
        for name, modeled, provider, caller in expected:
            with self.subTest(name=name, modeled=modeled):
                self.assertRegex(err, rf"{provider}:[^\n]*timeout is UNKNOWN[^\n]*a file that calls it changed: {caller}")

    def test_every_registration_form_is_read_or_unknown(self):
        escaped, global_, applied, passed, held, regex = self.results["every_registration_form_is_read_or_unknown"]
        for problems in (escaped, global_):
            self.assertIn("rose from 60000 to 600000 ms or is not listed", problems[0])
        for problems in (applied, passed, held):
            self.assertEqual(len(problems), 1, problems)
            self.assertTrue(problems[0].endswith("a Bun registration is used as a value, so its timeout is UNKNOWN"), problems)
        self.assertEqual(regex, [])

    def test_every_source_that_can_register_is_scanned(self):
        head = {
            "web/global.test.ts": 'test("x", () => {}, 600_000);\n',
            "web/escaped.ts": 'import { test } from "bun\\u003atest";\n',
            "web/plain.ts": "export const x = 1;\n",
            "web/regex.ts": 'export const ok = /x/.test("x");\n',
        }
        _, _, after = syntax_inputs(set(), {}, head, {"web/plain.ts"})
        self.assertEqual(set(after), {"web/global.test.ts", "web/escaped.ts", "web/plain.ts"})

    def test_bun_options_in_a_target_environment_is_refused(self):
        args = ["$(rlocationpath @bun//:bun)", "members", "pkg", "--junit", "--", "bun", "test"]
        for attribute in (("env", {"BUN_OPTIONS": "--timeout=600000"}), ("env_inherit", ["BUN_OPTIONS"])):
            with self.subTest(attribute[0]), self.assertRaisesRegex(ValueError, "^UNKNOWN: ") as caught:
                bun_commands(rule_graph([("//pkg:rows", "sh_test", [("args", args), attribute])]), {}, [])
            self.assertIn("BUN_OPTIONS can set Bun's timeout", str(caught.exception))

    def test_workspace_resolution_follows_bun(self):
        files = {
            "package.json": '{"workspaces": ["lim", "other"]}',
            "lim/package.json": json.dumps({"name": "@fx/lim", "exports": {
                "./x": {"types": "./x.d.ts", "import": "./real.ts", "bun": "./decoy.ts"},
            }}),
            "lim/real.ts": "", "lim/decoy.ts": "",
            "other/package.json": '{"name": "@fx/other"}',
            "unlisted/package.json": '{"name": "@fx/unlisted", "exports": {".": "./u.ts"}}', "unlisted/u.ts": "",
        }
        tree = tree_of(files)
        self.assertEqual(tree.resolve("t/a.test.ts", "@fx/lim/x"), "lim/real.ts")
        self.assertIsNone(tree.candidates("t/a.test.ts", "@fx/unlisted"))
        with self.assertRaisesRegex(ValueError, "^UNKNOWN: "):
            workspace_exports({**files, "other/package.json": '{"name": "@fx/lim"}'})

    def test_workspace_node_before_bun_has_no_candidate(self):
        for name, exports, expected in (
            ("node before bun", {"node": "./n.ts", "bun": "./b.ts"}, []),
            ("bun before node", {"bun": "./b.ts", "node": "./n.ts"}, ["lim/b.ts"]),
        ):
            with self.subTest(name):
                tree = tree_of({
                    "package.json": '{"workspaces": ["lim"]}',
                    "lim/package.json": json.dumps({"name": "@fx/lim", "exports": {"./n": exports}}),
                    "lim/n.ts": "", "lim/b.ts": "",
                })
                self.assertEqual(tree.candidates("t/a.test.ts", "@fx/lim/n"), expected)

    def test_worker_default_from_command_preloads(self):
        config = {f"{WORKER_DIRECTORY}/bunfig.toml": '[test]\npreload=["./worker-clock.ts"]'}
        tree = tree_of({**config, f"{WORKER_DIRECTORY}/worker-clock.ts": "", f"{WORKER_DIRECTORY}/extra.ts": ""})
        paths = preload_paths(WORKER_DIRECTORY, ["--parallel=4", "--preload=./extra"], config, tree)
        with self.assertRaisesRegex(ValueError, "UNKNOWN: Bun preload"):
            preload_paths(WORKER_DIRECTORY, ["--preload=untracked-loader"], config, tree)
        self.assertEqual(paths, (f"{WORKER_DIRECTORY}/worker-clock.ts", f"{WORKER_DIRECTORY}/extra.ts"))
        ids = {paths[0]: "worker"}
        self.assertEqual(inherited_default(["--parallel=4"], 5_000, paths, ids, self.scans), 60_000)
        self.assertEqual(inherited_default([], 5_000, paths, ids, self.scans), 5_000)
        self.assertEqual(inherited_default(["--parallel=4"], 5_000, (), ids, self.scans), 5_000)
        self.assertIn("rose", self.results["worker_default_from_command_preloads"][0][0])

    def test_a_preload_name_a_workspace_exports_is_that_export(self):
        # Bun 1.4.4 loads a workspace export for a bare preload name, even one with a source
        # suffix, and loads the file beside bunfig.toml only for a relative name.
        tree = tree_of({
            "package.json": '{"workspaces": ["extra", "fixtures"]}',
            "extra/package.json": '{"name": "extra.ts", "exports": "./index.ts"}',
            "extra/index.ts": "",
            "fixtures/package.json": '{"name": "fixtures", "exports": {"./setup.ts": "./src/setup.ts"}}',
            "fixtures/src/setup.ts": "",
            f"{WORKER_DIRECTORY}/extra.ts": "",
        })
        for name, expected in (
            ("extra.ts", "extra/index.ts"),
            ("./extra.ts", f"{WORKER_DIRECTORY}/extra.ts"),
            ("fixtures/setup.ts", "fixtures/src/setup.ts"),
        ):
            with self.subTest(name):
                self.assertEqual(preload_paths(WORKER_DIRECTORY, [f"--preload={name}"], {}, tree), (expected,))

    def test_only_static_census_rejects_stale_rows(self):
        case = (CENSUS_PATH, "scope", "removed")
        before = self.scans["census-base"]["staticRows"]
        self.assertEqual(stale_source_rows(before, self.scans["census-head"]["staticRows"], [case]), [case])
        self.assertEqual(stale_source_rows(before, before, [case]), [])
        self.assertIsNone(self.scans["census-table"]["staticRows"])
        self.assertEqual(stale_source_rows(before, self.scans["census-table"]["staticRows"], [case]), [])

    def test_a_changed_module_reaches_the_sources_that_import_it(self):
        files = {
            "package.json": '{"workspaces": ["packages/fixtures"]}',
            "packages/fixtures/package.json": '{"name": "@legion/fixtures", "exports": {"./hang-guard": "./src/hang-guard.ts"}}',
            "packages/fixtures/src/hang-guard.ts": 'export { UNIT_MS as HANG_GUARD_MS } from "./unit";',
            "packages/fixtures/src/unit.ts": "export const UNIT_MS = 1_000;",
            "test/a.test.ts": 'import {\n  HANG_GUARD_MS,\n} from "@legion/fixtures/hang-guard";',
            "test/b.test.ts": 'import { other } from "./other.js";',
            "test/other.ts": "export const other = 1;",
            "test/c.test.ts": 'import { LIMIT } from "./limits";',
            "test/limits.ts": "export const LIMIT = 1;",
            "test/limits/index.ts": "export const LIMIT = 2;",
        }
        tree = tree_of(files)
        sources = {"test/a.test.ts", "test/b.test.ts", "test/c.test.ts"}
        self.assertEqual(tree.reaching(sources, {"packages/fixtures/src/unit.ts"}), {"test/a.test.ts"})
        self.assertEqual(tree.reaching(sources, {"test/other.ts"}), {"test/b.test.ts"})
        self.assertEqual(tree.reaching(sources, {"docs/notes.md"}), set())
        self.assertEqual(tree.reaching(sources, {"test/limits/index.ts"}), {"test/c.test.ts"})

    def check_change(self, base, edits, commands, words=None):
        base = {
            "bazel/casecap/bun_timeouts.py": "",
            "bazel/test-case-exceptions.tsv": "public_target\trunner\tcase_id\tcap_seconds\tfrom\n",
            **base,
        }
        head = {**base, **edits}
        graph = RuleGraph(json.dumps({"type": "RULE", "rule": {
            "name": f"//test:rows{index}", "ruleClass": "sh_test",
            "attribute": [{"name": "args", "stringListValue": [
                "$(rlocationpath @bun//:bun)", "members", "test", "--junit", "--", "bun", "test",
                *(words[index] if words else ()),
            ]}],
            "ruleInput": ["//test:" + path.removeprefix("test/") for path in members],
        }}) for index, members in enumerate(commands))
        output = subprocess.check_output

        def command(args, **kwargs):
            if args[:2] == ["git", "diff"]:
                return "\0".join(edits)
            return output(args, **kwargs)

        problems, out = [], io.StringIO()
        with TemporaryDirectory() as scratch, chdir(scratch):
            for path, text in head.items():
                target = Path(path)
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_text(text)
            with (
                patch.object(bun_timeouts, "tracked_files", lambda rev=None: set(base if rev else head)),
                patch.object(bun_timeouts, "tree_objects", lambda rev: dict.fromkeys(base)),
                patch.object(bun_timeouts, "git_files", lambda rev, paths, *args, **kwargs: {path: base[path] for path in paths}),
                patch.object(bun_timeouts, "source_candidates", wraps=bun_timeouts.source_candidates) as walk,
                patch.object(bun_timeouts, "timeout_compiler", compiler),
                patch.object(subprocess, "check_output", command),
                redirect_stdout(out),
            ):
                bun_timeouts.check(graph, "base", graph, problems)
        return "\n".join(problems), out.getvalue(), walk.called

    def test_bun_bindings_are_read_or_refused(self):
        rest, computed, mock, preset, literal, named, fallback, array = self.results["bun_bindings_are_read_or_refused"]
        for problems in (rest, preset):
            self.assertEqual(len(problems), 1, problems)
            self.assertIn("timeout rose from 60000 to 600000 ms", problems[0])
        self.assert_unknown(computed, 1, "computed Bun registration or mock binding is UNKNOWN")
        self.assert_unknown(mock, 1, "its file changed")
        self.assertEqual(literal, [])
        self.assertEqual(named, [])
        self.assert_unknown(fallback, 1, "computed Bun registration or mock binding is UNKNOWN")
        self.assert_unknown(array, 1, "a Bun registration is used as a value, so its timeout is UNKNOWN")

    def test_bun_references_are_read_or_refused(self):
        for problems in self.results["bun_references_are_read_or_refused"]:
            self.assertEqual(len(problems), 1, problems)
            self.assertIn("timeout rose from 60000 to 600000 ms", problems[0])
        self.assertTrue(self.scans["global-loader"]["transformsModules"])
        self.assertTrue(self.scans["computed-global-loader"]["transformsModules"])
        control = self.scans["global-controls"]
        self.assertFalse(control["transformsModules"])
        self.assertEqual(len(control["problems"]), 1, control)
        self.assertIn("jest (use 1): a Bun registration is used as a value", control["problems"][0])

    def test_helper_can_be_changed_at_runtime(self):
        for problems in self.results["helper_can_be_changed_at_runtime"]:
            self.assert_unknown(problems, 1, "its file changed")

    def test_config_paths_can_shadow_a_workspace_export(self):
        for problems in self.results["config_paths_can_shadow_a_workspace_export"]:
            self.assert_unknown(problems, 1, "which the check cannot resolve to one file")

    def test_indirect_mock_makes_the_imported_value_unknown(self):
        for problems in self.results["indirect_mock_makes_the_imported_value_unknown"]:
            self.assert_unknown(problems, 1, "its file changed")

    def test_wrapper_can_only_pass_through_arguments_the_reader_models(self):
        default, factory, namespace = self.results["wrapper_must_pass_through_modeled_arguments"]
        self.assert_unknown(default, 1, "its file changed")
        self.assert_unknown(factory, 1, "its file changed")
        self.assert_unknown(namespace, 1, "a file that calls it changed: test/caller.test.ts")

    def test_preexisting_opaque_registration_does_not_hide_new_rows(self):
        alias, unrelated = self.results["preexisting_opaque_registration_does_not_hide_new_rows"]
        self.assertTrue(alias[0].endswith("a Bun registration is used as a value, so its timeout is UNKNOWN"), alias)
        self.assertEqual(unrelated, [])

    def test_scope_walk_skips_go_and_checks_command_mocks_after_source_changes(self):
        sibling, helper, separate = "test/sibling.test.ts", "test/setup.ts", "test/separate.test.ts"
        source = 'import { mock } from "bun:test";\n'
        base = {
            FILE: LIMITED + 'import { IMPORTED } from "./imported";\ntest("imported", () => {}, IMPORTED);\n'
                  'import { UNRELATED } from "./unrelated";\ntest("unrelated", () => {}, UNRELATED);\n',
            sibling: 'import "./setup";\ntest("sibling", () => {});',
            separate: LIMITED,
            helper: "",
            "test/limits.ts": "export const LIMIT = 30000;",
            "test/imported.ts": "export const IMPORTED = 30000;",
            "test/unrelated.ts": "export const UNRELATED = 30000;",
        }
        commands = [(FILE, sibling), (separate,)]
        err, out, walked = self.check_change(base, {"test/store.go": "package store"}, commands)
        self.assertEqual(err, "")
        self.assertIn("no launch inputs or registration sources changed", out)
        self.assertFalse(walked)

        err, _, walked = self.check_change(base, {
            sibling: source + base[sibling] + '\nmock.module("./limits", () => ({ LIMIT: 600_000 }));'
                     '\nmock.module("node:fs", () => ({}));',
            helper: source + 'mock.module("./imported", () => ({ IMPORTED: 600_000 }));',
            separate: base[separate] + "\n",
        }, commands)
        self.assertTrue(walked)
        self.assertEqual(len(err.splitlines()), 2, err)
        self.assertIn(f"{FILE}:3: Bun row", err)
        self.assertIn(f"{FILE}:5: Bun row", err)
        self.assertIn("timeout is UNKNOWN: LIMIT", err)
        self.assertIn("timeout is UNKNOWN: IMPORTED", err)

        literal = {FILE: IMP + 'test("literal", () => {}, 30_000);'}
        err, _, _ = self.check_change(literal, {
            "test/bunfig.toml": '[test]\npreload = ["./plugin.ts"]\n',
            "test/plugin.ts": 'import { plugin as install } from "bun";\n'
                              'install({ name: "remap", setup(build) { build.onLoad({ filter: /control/ }, () => ({'
                              'contents: \'test("literal", () => {}, 600_000);\', loader: "ts" })); } });',
        }, [(FILE,)])
        self.assertIn("Bun module loader in test/plugin.ts is UNKNOWN", err)
        self.assertFalse(self.scans["safe-bun-receiver"]["transformsModules"])
        self.assertTrue(self.scans["loader-receiver"]["transformsModules"])
        self.assertFalse(self.scans["scoped-object-loader"]["transformsModules"])
        self.assertEqual(self.scans["scoped-object-loader"]["virtualModules"], ["@probe/external"])
        self.assertFalse(self.scans["empty-loader"]["transformsModules"])

        virtual_test = "test/sub/virtual.test.ts"
        virtual_base = {
            virtual_test: LIMITED.replace("./limits", "./relay"),
            "test/sub/relay.ts": 'export { LIMIT } from "@fx/limits";',
            "test/sub/tsconfig.json": '{"compilerOptions":{"paths":{"@fx/limits":["./limits.ts"]}}}',
            "test/sub/limits.ts": "export const LIMIT = 30000;",
        }
        err, _, _ = self.check_change(virtual_base, {
            "test/bunfig.toml": '[test]\npreload = ["./plugin.ts"]\n',
            "test/plugin.ts": 'import { plugin } from "bun"; plugin({ name: "override", setup(build) {'
                              'build.module("@fx/limits", () => ({ loader: "object", exports: { LIMIT: 600_000 } })); } });',
        }, [(virtual_test,)])
        self.assertIn(f"{virtual_test}:3: Bun row", err)
        self.assertIn("a file that mocks a module of its command changed: test/plugin.ts", err)

    def check_cases(self, cases):
        """Run each case as its own command over its own directory, in one check, and return each
        case's findings with its directory left out. A case is (name, base, edits, expected[, words]);
        "{dir}" in a word is the case's directory under the command's."""
        base, edits, commands, words = {}, {}, [], []
        for index, (_, before, after, _, *extra) in enumerate(cases):
            root = f"test/c{index}/"
            base.update({root + path: text for path, text in before.items()})
            edits.update({root + path: text for path, text in after.items()})
            commands.append(tuple(sorted(root + path for path in {**before, **after} if bun_timeouts.SOURCE.search(path))))
            words.append([word.replace("{dir}", f"c{index}") for word in (extra[0] if extra else ())])
        err, _, _ = self.check_change(base, edits, commands, words)
        found = {index: [] for index in range(len(cases))}
        for line in err.splitlines():
            index = next((i for i in found if f"test/c{i}/" in line), None)
            self.assertIsNotNone(index, line)
            found[index].append(line.replace(f"test/c{index}/", "").replace(f"//test:rows{index}:", "//test:rows:"))
        return {name: found[index] for index, (name, *_) in enumerate(cases)}

    def test_a_module_transform_under_import_meta_main_counts_where_it_can_run(self):
        # Bun 1.4.4 sets import.meta.main in each test file `bun test` runs, and not in a module a
        # test imports or in a preload. Code can still write import.meta.main or Bun.main.
        imports = 'import * as utils from "./utils";\nimport { plugin } from "bun";\nexport const MARKER = "m";\n'
        loader = ('plugin({ name: "host", setup(build) { build.module("@fx/utils", () => '
                  '({ exports: utils, loader: "object" })); } });')

        def guard(body, test="import.meta.main"):
            return f"if ({test}) {{\n  {body}\n}}\n"

        row = 'test("marker", () => {}, 30_000);\n'

        def test_file(head=""):
            return IMP + head + 'import { MARKER } from "./contract";\n' + row

        base = {"x.test.ts": test_file(), "contract.ts": 'export const MARKER = "m";\n', "utils.ts": "export const U = 1;\n"}
        guarded = {"contract.ts": imports + guard(loader)}
        refused = ["//test:rows: Bun module loader in contract.ts is UNKNOWN"]
        to_contract = 'import.meta.dir + "/contract.ts"'
        setter = {**base, "x.test.ts": test_file('import "./setter";\n'), "setter.ts": "export {};\n"}

        def writer(text, unchanged=False, files=None):
            files = {**setter, **(files or {})}
            if unchanged:
                return {**files, "setter.ts": text}, guarded
            return files, {**guarded, "setter.ts": text}

        limited = {"x.test.ts": LIMITED + 'import "./contract";\n', "contract.ts": "export {};\n",
                   "limits.ts": "export const LIMIT = 30000;\n"}
        mock = 'mock.module("./limits", () => ({ LIMIT: 600_000 }));'
        mock_import = 'import { mock } from "bun:test";\n'
        unknown_limit = ('x.test.ts:3: Bun row ["b",1]: timeout is UNKNOWN: LIMIT is not an integer literal, a same-file '
                         'helper over literals or an imported constant, and a file that mocks a module of its command '
                         'changed: contract.ts')
        flip = {**limited, "x.test.ts": LIMITED + 'import "./setter";\nimport "./contract";\n',
                "contract.ts": mock_import + guard(mock), "setter.ts": "export {};\n"}
        virtual = {"x.test.ts": LIMITED.replace("./limits", "./relay") + 'import "./host";\n', "host.ts": "export {};\n",
                   "relay.ts": 'export { LIMIT } from "@fx/limits";',
                   "tsconfig.json": '{"compilerOptions":{"paths":{"@fx/limits":["./limits.ts"]}}}',
                   "limits.ts": "export const LIMIT = 30000;"}
        override = ('import { plugin } from "bun";\nplugin({ name: "override", setup(build) { build.module("@fx/limits", '
                    '() => ({ loader: "object", exports: { LIMIT: 600_000 } })); } });')
        unknown_virtual = ('x.test.ts:3: Bun row ["b",1]: timeout is UNKNOWN: LIMIT is not an integer literal, a same-file '
                           'helper over literals or an imported constant, and a file that mocks a module of its command '
                           'changed: host.ts')
        sub_loader = ('import { plugin } from "bun";\n'
                      + guard('plugin({ name: "h", setup(build) { build.onLoad({ filter: /x/ }, () => ({ contents: "", loader: "ts" })); } });')
                      + IMP + 'test("b", () => {});\n')
        ignored = {"z.test.ts": IMP + 'import "./sub/b.test";\ntest("z", () => {});\n', "sub/b.test.ts": IMP + 'test("b", () => {});\n'}
        def twice(line):
            return f"contract.ts:{line}: a Bun registration bound to a name declared more than once is UNKNOWN"

        def redeclared(head):
            return ('import * as utils from "./utils";\nexport const MARKER = "m";\n' + head
                    + loader.replace("plugin(", "x.plugin(", 1) + "\n")

        cases = (
            # Which guard counts.
            ("guarded in an imported file", base, guarded, []),
            ("outside the guard", base, {"contract.ts": imports + loader}, refused),
            ("negated guard", base, {"contract.ts": imports + guard(loader, "!import.meta.main")}, refused),
            ("else branch", base, {"contract.ts": imports + f"if (import.meta.main) {{\n}} else {{\n  {loader}\n}}\n"}, refused),
            ("compound guard", base, {"contract.ts": imports + guard(loader, "import.meta.main && process.argv.length > 2")}, refused),
            ("aliased guard", base, {"contract.ts": imports + "const isMain = import.meta.main;\n" + guard(loader, "isMain")}, refused),
            ("parenthesized guard", base, {"contract.ts": imports + guard(loader, "(import.meta.main)")}, refused),
            ("optional guard", base, {"contract.ts": imports + guard(loader, "import.meta?.main")}, refused),
            ("a second transform outside the guard", base, {"contract.ts": imports + guard(loader) + loader}, refused),
            ("guard without braces", base, {"contract.ts": imports + f"if (import.meta.main) {loader}\n"}, []),
            ("a function inside the guard", base, {"contract.ts": imports + guard(f"const install = () => {loader};\ninstall();")}, []),
            ("else if (import.meta.main)", base,
             {"contract.ts": imports + f"if (process.argv.length > 9) {{\n}} else if (import.meta.main) {{\n  {loader}\n}}\n"}, []),
            # Where the file's own guard can be true.
            ("the file writes its guard", base, {"contract.ts": imports + "import.meta.main = true;\n" + guard(loader)}, refused),
            ("the file writes its guard in parentheses", base, {"contract.ts": imports + "(import.meta.main) = true;\n" + guard(loader)},
             refused),
            ("the file passes import.meta on", base, {"contract.ts": imports + "Object.assign(import.meta, {});\n" + guard(loader)},
             refused),
            ("guarded in the test file", base, {"x.test.ts": IMP + imports + guard(loader) + row},
             ["//test:rows: Bun module loader in x.test.ts is UNKNOWN"]),
            ("a test file Bun runs though an ignore pattern matches it", ignored, {"sub/b.test.ts": sub_loader},
             ["//test:rows: Bun module loader in sub/b.test.ts is UNKNOWN"], ["--path-ignore-patterns={dir}/s*.test.ts"]),
            # A file that can make another file's guard true.
            ("the test file writes Bun.main", base,
             {**guarded, "x.test.ts": test_file(f"Bun.main = {to_contract};\n")}, refused),
            ("a loaded file writes Bun.main through an alias", *writer(f"const runtime = Bun;\nruntime.main = {to_contract};\n"), refused),
            ("a loaded file passes Bun to a helper", *writer(
                f'import {{ put }} from "./helper";\nput(Bun, {to_contract});\n',
                files={"helper.ts": "export const put = (b: any, p: string) => { b.main = p; };\n"}), refused),
            ("an unchanged file reaches Bun through globalThis",
             *writer(f"const {{ Bun: B }} = globalThis as any;\nB.main = {to_contract};\n", unchanged=True), refused),
            ("an alias of the global object", *writer(f"const g = globalThis as any;\ng.Bun.main = {to_contract};\n"),
             refused),
            ("a global object member the reader cannot read", *writer(f"(globalThis as any)[key].main = {to_contract};\n"),
             refused),
            ("the default import of bun", *writer(f'import {{ default as B }} from "bun";\nB.main = {to_contract};\n'), refused),
            ("the default export of a bun import", *writer(f'(await import("bun")).default.main = {to_contract};\nexport {{}};\n'),
             refused),
            ("Bun[\"main\"]", *writer(f'Bun["main"] = {to_contract};\n'), refused),
            ("globalThis.Bun.main", *writer(f"globalThis.Bun.main = {to_contract};\n"), refused),
            ("require(\"bun\").main", *writer(f'require("bun").main = {to_contract};\n'), refused),
            ("a destructuring write of Bun.main", *writer(f"[Bun.main] = [{to_contract}];\n"), refused),
            ("a compound write of Bun.main", *writer('Bun.main += "";\n'), refused),
            ("a writer loaded by a template literal", *writer(
                f"Bun.main = {to_contract};\n", files={"x.test.ts": test_file("await import(`./setter`);\n")}), refused),
            # Not followed, as for a module loader outside any guard: a key the reader cannot read and a
            # module loaded by a name it cannot read.
            ("Reflect.get on globalThis", *writer(f'Reflect.get(globalThis, "Bun").main = {to_contract};\n'), []),
            ("a module loaded by a name the check cannot read", base,
             {**guarded, "x.test.ts": test_file('await import(process.env.EXTRA ?? "./utils");\n')}, []),
            ("a writer under its own guard in an imported file", *writer(guard(f"Bun.main = {to_contract};") + "export {};\n"), []),
            ("a file that reads Bun", *writer('export const spawn = Bun.spawn;\nBun.file("x");\n'), []),
            ("a static write to globalThis", *writer("globalThis.fetch = (() => {}) as any;\nexport {};\n"), []),
            # What a guarded mock or object loader replaces.
            ("mock.module guarded", limited, {"contract.ts": mock_import + guard(mock)}, []),
            ("mock.module outside the guard", limited, {"contract.ts": mock_import + mock}, [unknown_limit]),
            ("a guarded mock that a changed file opens", flip, {"setter.ts": f"Bun.main = {to_contract};\n"}, [unknown_limit]),
            ("a guarded unread binding", limited, {"contract.ts": 'import * as bt from "bun:test";\n' + guard("const { [key]: m } = bt;")},
             ["contract.ts:3: computed Bun registration or mock binding is UNKNOWN"]),
            ("an unread binding outside the guard", limited,
             {"contract.ts": 'import * as bt from "bun:test";\nconst { [key]: m } = bt;\n'},
             ["contract.ts:2: computed Bun registration or mock binding is UNKNOWN", unknown_limit]),
            ("object loader guarded", virtual, {"host.ts": override.replace("plugin({", "if (import.meta.main) plugin({")}, []),
            ("object loader outside the guard", virtual, {"host.ts": override}, [unknown_virtual]),
            # A name declared more than once with a value is an alias of none of its values.
            ("a name declared twice, the global object then Bun", base,
             {"contract.ts": redeclared("var x: any = globalThis;\nvar x: any = Bun;\n")}, refused + [twice(3), twice(4)]),
            ("a name declared twice, Bun.spawn then Bun", base,
             {"contract.ts": redeclared("var x: any = Bun.spawn;\nvar x: any = Bun;\n")}, refused + [twice(3), twice(4)]),
            ("a name declared in two branches", base,
             {"contract.ts": redeclared("if (process.argv.length > 9) {\n  var x: any = self;\n} else {\n  var x: any = Bun;\n}\n")},
             refused + [twice(4), twice(6)]),
            ("a name declared twice, the second the global object", base,
             {"contract.ts": redeclared("var x: any = 1;\nvar x: any = globalThis;\n").replace("x.plugin(", "x.Bun.plugin(")},
             refused + [twice(4)]),
            # A define can make the guard true in every file.
            ("a command that defines import.meta.main", base, guarded, refused, ["--define", "import.meta.main:true"]),
            ("a command that defines with -d=", base, guarded, refused, ["-d=import.meta.main:true"]),
            ("a command that defines with -d", base, guarded, refused, ["-d", "import.meta.main:true"]),
            # Bun's other names for --preload.
            ("a preload named with -r", {**base, "pre.ts": "export {};\n"},
             {"x.test.ts": IMP + imports.replace("export const MARKER", "const MARKER") + loader + "\n" + row},
             ["//test:rows: Bun module loader in x.test.ts is UNKNOWN"], ["-r", "./{dir}/pre.ts"]),
            ("a preload named with --import=", base, guarded, refused, ["--import=./{dir}/contract.ts"]),
            ("a command that defines another name", base, guarded, refused, ["--define=DEBUG:false"]),
        )
        results = self.check_cases(cases)
        for name, _, _, expected, *_ in cases:
            with self.subTest(name):
                self.assertEqual(sorted(results[name]), sorted(expected))

        # A preload is a file Bun runs, so its guard is not trusted. Its bunfig.toml holds for every
        # command, so it runs alone.
        err, _, _ = self.check_change(
            {"test/" + path: text for path, text in base.items()},
            {"test/bunfig.toml": '[test]\npreload = ["./contract.ts"]\n', "test/contract.ts": imports + guard(loader)},
            [tuple(f"test/{path}" for path in base)])
        self.assertEqual(err.splitlines(), ["//test:rows0: Bun module loader in test/contract.ts is UNKNOWN"])

        # A test file outside every command that reaches registrations through a name declared twice.
        err, _, _ = self.check_change(
            {"test/x.test.ts": test_file(), "test/contract.ts": 'export const MARKER = "m";\n'},
            {"test/free.test.ts": 'var b: any = Bun;\nvar b: any = Bun;\nconst { test: t } = b.jest(import.meta.path);\n'
                                  't("marker", () => {}, 600_000);\n'},
            [("test/contract.ts", "test/x.test.ts")])
        self.assertIn("test/free.test.ts:2: a Bun registration bound to a name declared more than once is UNKNOWN", err.splitlines())

        # A [define] table in the command's bunfig.toml can make the guard true in every file.
        err, _, _ = self.check_change(
            {"test/" + path: text for path, text in base.items()},
            {"test/bunfig.toml": '[define]\n"import.meta.main" = "true"\n', "test/contract.ts": imports + guard(loader)},
            [tuple(f"test/{path}" for path in base)])
        self.assertEqual(err.splitlines(), ["//test:rows0: Bun module loader in test/contract.ts is UNKNOWN"])

        scan = self.scans["guarded-object-loader"]
        self.assertEqual(scan["virtualModules"], ["@probe/external"])
        self.assertEqual(scan["onImport"]["virtualModules"], [])
        self.assertEqual(self.scans["scoped-object-loader"]["onImport"]["virtualModules"], ["@probe/external"])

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
