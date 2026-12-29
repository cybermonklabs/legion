"""Small controls for the Bun syntax and comparison checks; no test bodies are run."""

import contextlib
import io
import json
import os
import subprocess
from pathlib import Path
from tempfile import TemporaryDirectory
from textwrap import dedent
from unittest import TestCase, main, mock

from bazel_patterns import RuleGraph
from casecap.bun_timeouts import (
    RuntimeModules,
    apply_bootstrap_bounds,
    check,
    command_timeout,
    compare_imported_rows,
    compare_sources,
    config_values,
    graph_commands,
    inherited_default,
    literal_rows,
    parse_sources,
    preload_paths,
    registration_scope,
    stale_source_rows,
    syntax_inputs,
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


def _process_fixture_wrapper(source, *, name="processRowWithSetup"):
    return f"export function {name}() {{\n{source}\n}}\n"


class BunTimeoutTest(TestCase):
    def parse(self, sources, *, module_facts=False):
        compiler = (
            Path(os.environ["TEST_SRCDIR"], os.environ["BUN_TIMEOUT_TYPESCRIPT_RUNFILE"])
            if "BUN_TIMEOUT_TYPESCRIPT_RUNFILE" in os.environ
            else Path(os.environ["BUN_TIMEOUT_TYPESCRIPT"])
        )
        return parse_sources(sources, compiler, module_facts=module_facts)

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

    def test_describe_in_test_if_callee_cannot_hide_a_registration(self):
        path = "test/control.test.ts"
        imports = 'import { describe, test } from "bun:test";\n'
        install = 'function install() { test("case", () => {}, 20_000); }\n'
        hidden = install + 'test.if((describe("hidden", install), true))("carrier", () => {});'
        visible = install + 'describe("hidden", install); test("carrier", () => {});'
        hook_imports = 'import { beforeAll, describe, test } from "bun:test";\n'
        hidden_hook = hidden.replace('test("case", () => {}, 20_000)', 'beforeAll(() => {}, 20_000)')
        plain, nested, fixture = self.compare_activity_pairs([
            (path, imports, imports + visible),
            (path, imports, imports + hidden),
            (_DEPLOYS_PATH, hook_imports, hook_imports + hidden_hook),
        ])
        for shape, (calls, problems) in (("visible", plain), ("hidden", nested)):
            with self.subTest(shape=shape):
                if shape == "hidden":
                    self.assertEqual(
                        [(call["key"], call["raw"], call["id"]) for call in calls],
                        [('["case",1]', "20_000", [path, "case"]), ('["carrier",1]', None, [path, "carrier"])],
                    )
                self.assertEqual(len(problems), 1, problems)
                self.assertIn("rose from 5000 to 20000 ms", problems[0])
                self.assertIn('"case"', problems[0])
        hook_calls, hook_problems = fixture
        self.assertEqual([call["kind"] for call in hook_calls], ["hook", "row"])
        self.assertEqual(len(hook_problems), 1, hook_problems)
        self.assertIn('Bun hook ["beforeAll",1]: timeout rose from 5000 to 20000 ms', hook_problems[0])

    def test_added_helper_caller_cannot_inherit_the_first_suites_timeout(self):
        path = "test/control.test.ts"
        imports = 'import { describe, test } from "bun:test";\n'
        install = 'function install() { test("case", () => {}, 20_000); }\n'
        first = 'describe("first", () => { install(); });\n'
        second = 'describe("second", () => { test("case", () => {}, 5_000); });'
        new_caller = 'describe("second", () => { install(); });'
        before = imports + install + first + second
        after = imports + install + first + new_caller
        low_helper = 'function installSecond() { test("case", () => {}, 5_000); }\n'
        sources = {
            "before": before,
            "after": after,
            "low": imports + install + low_helper + first + new_caller.replace("install()", "installSecond()"),
            "exported-before": before.replace(install, "export " + install),
            "exported-after": after.replace(install, "export " + install),
        }
        parsed = self.parse({name: [path, text] for name, text in sources.items()})
        cases = (
            ("unchanged", "before", "before", 5_000, False),
            ("within the old bound", "before", "low", 5_000, False),
            ("added caller", "before", "after", 5_000, True),
            ("higher command default", "before", "after", 30_000, True),
            ("higher default with a prior helper", "low", "after", 30_000, True),
            ("previously exported", "exported-before", "exported-after", 5_000, True),
        )
        for name, prior, current, default, refused in cases:
            with self.subTest(name=name):
                calls = parsed[current]["calls"]
                problems = list(parsed[current]["problems"])
                compare_sources(path, parsed[prior]["calls"], calls, [("", default, default)], {}, problems)
                self.assertEqual(len(problems), int(refused), problems)
                if refused:
                    self.assertIn('"second"', problems[0])
                    self.assertIn("rose from 5000 to 20000 ms", problems[0])
                    self.assertEqual([(call["key"], call["id"]) for call in calls], [('["case",1]', [path, "case"])])

    def test_member_helper_cannot_borrow_a_timeout_in_another_suite(self):
        path = "test/control.test.ts"
        imports = 'import { describe, test } from "bun:test";\n'
        helper = 'function install() { test("case", () => {}, 20_000); }'
        object_with_helper = helper + "const helpers = { install };"
        forms = (
            ("shorthand", object_with_helper, "helpers.install();"),
            ("method", 'const helpers = { install() { test("case", () => {}, 20_000); } };', "helpers.install();"),
            ("computed member", object_with_helper + 'const key: string = "install";', "helpers[key]();"),
            ("spread", object_with_helper + "const copy = { ...helpers };", "copy.install();"),
            ("pulled into a variable", object_with_helper + "const run = helpers.install;", "run();"),
            ("reassigned member", helper + "const helpers = { install: () => {} }; helpers.install = install;", "helpers.install();"),
            ("untyped assigned member", 'const helpers: any = {}; helpers["install"] = () => { test("case", () => {}, 20_000); };', "helpers.install();"),
            (
                "nested untyped assigned member",
                'const helpers: any = { sub: {} }; helpers["sub"].install = () => { test("case", () => {}, 20_000); };',
                'helpers.sub["install"]();',
            ),
        )
        sources = {}
        for name, preparation, invocation in forms:
            first = imports + preparation + f'describe("first", () => {{ {invocation} }});'
            sources[name + " base"] = [path, first + 'describe("second", () => { test("case", () => {}, 5_000); });']
            sources[name + " head"] = [path, first + f'describe("second", () => {{ {invocation} }});']
        parsed = self.parse(sources)
        for name, _, _ in forms:
            before, after = parsed[name + " base"], parsed[name + " head"]
            for default in (5_000, 30_000):
                with self.subTest(helper=name, default=default):
                    problems = list(after["problems"])
                    compare_sources(path, before["calls"], after["calls"], [("", default, default)], {}, problems)
                    self.assertEqual(len(problems), 1, problems)
                    self.assertIn("rose from 5000 to 20000 ms", problems[0])
                    self.assertIn('"second"', problems[0])

    def test_fixed_call_cannot_switch_to_a_higher_budget(self):
        path = "test/callbacks.test.ts"
        setup = dedent("""\
            import { describe, test } from "bun:test";
            function fast() { test("case", () => {}, 5_000); }
            function slow() { test("case", () => {}, 20_000); }
            const obj: any = {};
            const key: string = "install";
        """)
        cases = (
            ("plain member", "obj.install = {}", "obj.install()", True),
            ("computed member", "obj.install = {}", "obj[key]()", True),
            ("dynamic write", "obj[key] = {}", "obj.install()", True),
            ("receiver assertion", "obj.install = {}", "obj!.install()", True),
            ("callee assertion", "obj.install = {}", "obj.install!()", True),
            ("optional receiver", "obj.install = {}", "obj?.install()", True),
            ("optional call", "obj.install = {}", "obj.install?.()", True),
            ("optional literal element", "obj.install = {}", 'obj?.["install"]()', True),
            ("optional computed element", "obj.install = {}", "obj?.[key]?.()", True),
            ("immutable member alias", "obj.install = {}; const run = obj.install", "run()", True),
            ("destructured member", "obj.install = {}; const {{ install: run }} = obj", "run()", True),
            ("receiver alias write", "const alias = obj; alias.install = {}", "obj.install()", True),
            ("receiver alias read", "const alias = obj; obj.install = {}", "alias.install()", True),
            ("receiver returned by helper",
             "function getObj() {{ return obj; }} const alias = getObj(); alias.install = {}",
             "obj.install()", True),
            ("sibling of receiver returned by helper",
             "function getObj() {{ return obj; }} const alias = getObj(); obj.install = fast; alias.other = {}",
             "obj.install()", False),
            ("mutable callable alias", "let run = fast; run = {}", "run()", True),
            ("dynamic plus static write", "obj.install = fast; obj[key] = {}", "obj.install()", True),
            ("runtime key plus static write",
             'obj.install = fast; const selected = Bun.env.MEMBER ?? "install"; obj[selected] = {}',
             "obj.install()", True),
            ("disjoint sibling write", "obj.install = fast; obj.spare = {}", "obj.install()", False),
        )
        sources = {}
        for label, preparation, call, _ in cases:
            for selected in ("fast", "slow"):
                body = f'{preparation.format(selected)};\ndescribe("same suite", () => {{ {call}; }});\n'
                sources[label, selected] = [path, setup + body]
        selector = setup + dedent("""\
            obj.install = fast;
            const selected = Bun.env.MEMBER ?? "spare";
            obj[selected] = slow;
            describe("same suite", () => { obj.install(); });
        """)
        sources["selector dependency", "fast"] = [path, selector]
        sources["selector dependency", "slow"] = [path, selector.replace('"spare"', '"install"')]
        writes = setup + dedent("""\
            let run = fast;
            run = slow;
            run = fast;
            describe("same suite", () => { run(); });
        """)
        sources["write order", "fast"] = [path, writes]
        sources["write order", "slow"] = [path, writes.replace("run = slow;\nrun = fast;", "run = fast;\nrun = slow;")]
        guard = setup + dedent("""\
            obj.install = fast;
            if (Bun.env.INSTALL) { obj.install = slow; } else {}
            describe("same suite", () => { obj.install(); });
        """)
        sources["write branch", "fast"] = [path, guard]
        sources["write branch", "slow"] = [
            path, guard.replace("{ obj.install = slow; } else {}", "{} else { obj.install = slow; }"),
        ]
        for selected in ("fast", "slow"):
            source = sources["runtime key plus static write", selected][1]
            sources["within cap", selected] = [path, source.replace("20_000", "5_000")]
        parsed = self.parse({f"{label} {arm}": value for (label, arm), value in sources.items()})
        outcomes = [(label, refused) for label, _, _, refused in cases]
        outcomes.extend((
            ("selector dependency", True), ("write order", True),
            ("write branch", True), ("within cap", False),
        ))
        for label, refused in outcomes:
            before, after = (parsed[f"{label} {selected}"] for selected in ("fast", "slow"))
            with self.subTest(call=label):
                problems = list(after["problems"])
                compare_sources(
                    path, before["calls"], after["calls"], [], {}, problems,
                    unresolved_sites=(before["unresolvedSites"], after["unresolvedSites"]),
                )
                if refused:
                    self.assertTrue(problems)
                    self.assertRegex(problems[0], r"UNKNOWN|5000 to 20000 ms")
                    self.assertIn("same suite", problems[0])
                else:
                    self.assertEqual(problems, [])

    def test_imported_callback_uses_the_prior_direct_row_budget(self):
        path = "test/importer.test.ts"
        gate = "test/gate.ts"
        provider = "test/provider.ts"
        target = "//test:importer"
        imports = 'import { describe, test } from "bun:test";\n'
        prior = imports + 'describe("same suite", () => { test("case", () => {}, 1_000); });'
        importer = imports + 'import { run } from "./gate";\ndescribe("same suite", () => { run(); });'
        declarations = dedent("""\
            import { beforeEach, test } from "bun:test";
            export function slow() { test("case", () => {}, 20_000); }
            export function fast() { test("case", () => {}, 1_000); }
            export function other() { test("another case", () => {}); }
            export function once() { slow(); }
            export function twice() { slow(); slow(); }
            export function withHook() { beforeEach(() => {}, 30_000); slow(); }
            export function noop() {}
            export function hookOnly() { beforeEach(() => {}, 30_000); }
        """)
        revisions = {
            "prior": {path: prior},
            "increase": {path: importer, gate: 'export { slow as run } from "./provider";', provider: declarations},
            "equal": {path: importer, gate: 'export { fast as run } from "./provider";', provider: declarations},
            "different row": {path: importer, gate: 'export { other as run } from "./provider";', provider: declarations},
            "unbounded": {
                path: importer,
                gate: 'import { slow, fast } from "./provider"; export const run = Bun.env.SLOW ? slow : fast;',
                provider: declarations,
            },
            "literal dynamic": {
                path: imports + 'const helpers = await import("./provider");\ndescribe("same suite", () => { helpers.slow(); });',
                provider: declarations,
            },
            "destructured dynamic": {
                path: imports + 'const { slow } = await import("./provider");\ndescribe("same suite", () => { slow(); });',
                provider: declarations,
            },
            "computed dynamic": {
                path: imports + dedent("""\
                    const modulePath = Bun.env.PROVIDER ?? "./provider";
                    const helpers = await import(modulePath);
                    describe("same suite", () => { helpers.slow(); });
                """),
                provider: declarations,
            },
            "one call": {path: importer, gate: 'export { once as run } from "./provider";', provider: declarations},
            "two calls": {path: importer, gate: 'export { twice as run } from "./provider";', provider: declarations},
            "missing provider": {path: importer, gate: 'export { once as run } from "./missing";', provider: declarations},
            "new hook": {path: importer, gate: 'export { withHook as run } from "./provider";', provider: declarations},
            "no rows or hooks": {path: importer, gate: 'export { noop as run } from "./provider";', provider: declarations},
            "hook only": {path: importer, gate: 'export { hookOnly as run } from "./provider";', provider: declarations},
            "pending high": {
                path: importer.replace("run();", ""),
                gate: 'export { slow as run } from "./provider";',
                provider: declarations,
            },
            "pending low": {
                path: importer.replace("run();", ""),
                gate: 'export { fast as run } from "./provider";',
                provider: declarations,
            },
            "repeated import": {
                path: importer.replace("run();", "run(); run();"),
                gate: 'export { slow as run } from "./provider";',
                provider: declarations,
            },
        }
        ids = {
            (file, text): str(index)
            for index, (file, text) in enumerate(dict.fromkeys(
                entry for files in revisions.values() for entry in files.items()
            ))
        }
        sources = {key: [file, text] for (file, text), key in ids.items()}
        facts = self.parse(sources, module_facts=True)
        parsed = self.parse(sources)

        def revision(files, default=5_000):
            entries = {file: ids[file, text] for file, text in files.items()}
            graph = RuntimeModules(
                {target: {path}}, files.keys(), {},
                lambda paths: {file: files[file] for file in paths},
                lambda texts: {file: facts[entries[file]] for file in texts},
            )
            return graph, {file: parsed[key] for file, key in entries.items()}, default

        before = revision(revisions["prior"])
        for label, pattern in (
            ("increase", "1000 to 20000 ms"),
            ("equal", None),
            ("different row", None),
            ("unbounded", "UNKNOWN"),
            ("literal dynamic", "1000 to 20000 ms"),
            ("destructured dynamic", "1000 to 20000 ms"),
            ("computed dynamic", "UNKNOWN"),
        ):
            with self.subTest(revision=label):
                findings = []
                compare_imported_rows(path, target, (before, revision(revisions[label])), findings)
                if pattern:
                    self.assertEqual(len(findings), 1)
                    self.assertIn(pattern, findings[0])
                else:
                    self.assertEqual(findings, [])

        before = revision(revisions["one call"])
        for label, pattern in (
            ("two calls", "5000 to 20000 ms"), ("missing provider", "UNKNOWN"),
            ("new hook", "5000 to 30000 ms"),
        ):
            with self.subTest(revision=label):
                findings = []
                compare_imported_rows(path, target, (before, revision(revisions[label])), findings)
                self.assertEqual(len(findings), 1)
                self.assertIn(pattern, findings[0])

        before = revision(revisions["no rows or hooks"])
        for label, pattern in (("hook only", "5000 to 30000 ms"), ("increase", "5000 to 20000 ms"), ("equal", None)):
            with self.subTest(revision=label, prior="no rows or hooks"):
                findings = []
                compare_imported_rows(path, target, (before, revision(revisions[label])), findings)
                if pattern:
                    self.assertEqual(len(findings), 1)
                    self.assertIn(pattern, findings[0])
                else:
                    self.assertEqual(findings, [])

        for old, new, default, pattern in (
            ("pending high", "increase", 5_000, "5000 to 20000 ms"),
            ("pending high", "increase", 30_000, None),
            ("pending low", "equal", 5_000, None),
            ("increase", "repeated import", 5_000, "5000 to 20000 ms"),
            ("repeated import", "increase", 5_000, None),
        ):
            with self.subTest(initial=old, final=new, default=default):
                findings = []
                compare_imported_rows(
                    path, target, (revision(revisions[old], default), revision(revisions[new], default)), findings,
                )
                if pattern:
                    self.assertEqual(len(findings), 1)
                    self.assertIn(pattern, findings[0])
                else:
                    self.assertEqual(findings, [])

    def test_changed_opaque_binding_requires_a_budget_proof(self):
        path = "test/opaque.test.ts"
        source = dedent("""\
            import { describe, test } from "bun:test";
            function fast() { test("case", () => {}, 5_000); }
            function slow() { test("case", () => {}, 20_000); }
            function choose() { return Bun.env.OTHER ? fast : fast; }
            const methods = Object.assign({}, { install: choose() });
            describe("same suite", () => { methods.install(); });
        """)
        parsed = self.parse({
            "base": [path, source],
            "head": [path, source.replace("? fast :", "? slow :")],
            "unrelated": [path, source + 'describe("another suite", () => {});'],
        })
        before = parsed["base"]
        for label in ("head", "unrelated"):
            with self.subTest(label=label):
                after = parsed[label]
                problems = list(after["problems"])
                compare_sources(
                    path, before["calls"], after["calls"], [], {}, problems,
                    unresolved_sites=(before["unresolvedSites"], after["unresolvedSites"]),
                )
                if label == "head":
                    self.assertEqual(len(problems), 1)
                    self.assertIn("UNKNOWN", problems[0])
                    self.assertIn("methods.install", problems[0])
                else:
                    self.assertEqual(problems, [])

    def test_same_title_suite_deletion_reports_ambiguity(self):
        imports = 'import { describe, test } from "bun:test";\n'
        retired = 'describe("a", () => { test("low", () => {}, 1_000); });\n'
        surviving = dedent("""\
            function install(name: string) { test(name, () => {}, 20_000); }
            describe("a", () => { install("kept"); });
        """)
        problems = self.compare(imports + retired + surviving, imports + surviving)
        self.assertEqual(len(problems), 1)
        self.assertIn("1000 to 20000 ms", problems[0])
        self.assertRegex(problems[0], r"ambiguous.*suite|suite.*ambiguous")
        self.assertEqual(self.compare(imports + retired.replace('"a"', '"b"') + surviving, imports + surviving), [])

    def test_unresolved_helper_cannot_replace_a_lower_bound_row(self):
        path = "test/control.test.ts"
        base = """
            import { describe, test } from "bun:test";
            function install() { test("case", () => {}, 20_000); }
            const helpers = Object.assign({}, { install });
            describe("first", () => { helpers.install(); });
            describe("second", () => { test("case", () => {}, 5_000); });
        """
        row = 'test("case", () => {}, 5_000);'
        mixed = base.replace('describe("first", () => { helpers.install(); });',
                             'describe("first", () => { install(); });')
        sources = {}
        for name, initial in (("opaque only", base), ("mixed callers", mixed)):
            sources[name + " base"] = [path, initial]
            sources[name + " head"] = [path, initial.replace(row, "helpers.install();")]
            sources[name + " renamed"] = [path, initial.replace(row, 'test("other", () => {}, 5_000);')]
            sources[name + " added"] = [path, initial.replace(row, row + " helpers.install();")]
        parsed = self.parse(sources)
        for name in ("opaque only", "mixed callers"):
            before = parsed[name + " base"]
            outcomes = (("base", 0), ("head", 1), ("renamed", 0), ("added", 1))
            for default in (5_000, 30_000):
                for arm, expected in outcomes:
                    current = parsed[name + " " + arm]
                    with self.subTest(name=name, default=default, change=arm):
                        problems = list(current["problems"])
                        compare_sources(
                            path, before["calls"], current["calls"], [("", default, default)], {}, problems,
                            unresolved_sites=(before["unresolvedSites"], current["unresolvedSites"]),
                        )
                        self.assertEqual(len(problems), expected, problems)
                        if expected:
                            self.assertIn("rose from 5000 to 20000 ms", problems[0])

    def test_parameterized_helper_cannot_borrow_another_row_bound(self):
        path = "test/control.test.ts"
        registration = """
            import { describe, test } from "bun:test";
            function install(name: string) { test(name, () => {}, 20_000); }
            describe("first", () => { install("case"); });
        """
        sources = {}
        for index, title in enumerate(("second", "first")):
            sources[f"base{index}"] = [
                path, registration + f'describe("{title}", () => {{ test("case", () => {{}}, 5_000); }});',
            ]
            sources[f"head{index}"] = [
                path, registration + f'describe("{title}", () => {{ install("case"); }});',
            ]
        declaration, first_suite = registration.split('describe("first"', 1)
        sources["swapped"] = [
            path, declaration + 'describe("first", () => { test("case", () => {}, 5_000); });'
            + 'describe("first"' + first_suite,
        ]
        sources["unrelated"] = [
            path, sources["base0"][1] + 'describe("third", () => { install("case"); });',
        ]
        sources["inserted unrelated"] = [
            path,
            sources["base0"][1].replace(
                'describe("second",', 'describe("third", () => { install("case"); }); describe("second",', 1,
            ),
        ]
        sources["renamed-first"] = [
            path, declaration + 'describe("renamed", () => {}); describe("first"' + first_suite,
        ]
        sources["shifted-second"] = [
            path, registration + 'describe("unrelated", () => {}); describe("second"' + first_suite,
        ]
        sources["computed-prior"] = [
            path,
            declaration.replace("test(name,", 'test("case",') + 'describe("first"' + first_suite
            + 'describe("second", () => { const name = "case"; test(name, () => {}, 5_000); });',
        ]
        sources["literal-replacement"] = [
            path,
            declaration.replace("test(name,", 'test("case",') + 'describe("first"' + first_suite
            + 'describe("second", () => { install("case"); });',
        ]
        parsed = self.parse(sources)
        for index, title in enumerate(("second", "first")):
            with self.subTest(second_suite=title):
                before, after = parsed[f"base{index}"], parsed[f"head{index}"]
                self.assertEqual([call["key"] for call in after["calls"]], ['["name",1]'])
                self.assertIsNone(after["staticRows"])
                problems = list(after["problems"])
                compare_sources(path, before["calls"], after["calls"], [("", 30_000, 30_000)], {}, problems)
                self.assertEqual(len(problems), 1, problems)
                self.assertIn("rose from 5000 to 20000 ms", problems[0])
        for name, previous, expected in (
            ("swapped", "base1", 1), ("unrelated", "base0", 0),
            ("inserted unrelated", "base0", 0),
            ("renamed-first", "base1", 1), ("shifted-second", "base0", 1),
            ("literal-replacement", "computed-prior", 1),
        ):
            with self.subTest(change=name):
                before, after = parsed[previous], parsed[name]
                problems = list(after["problems"])
                compare_sources(path, before["calls"], after["calls"], [("", 30_000, 30_000)], {}, problems)
                self.assertEqual(len(problems), expected, problems)
                if expected:
                    self.assertIn("rose from 5000 to 20000 ms", problems[0])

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
        self.assertIsNone(parsed["table replacement"]["staticRows"])
        self.assertEqual(stale_source_rows(previous, parsed["table replacement"]["staticRows"], [grant]), [])
        for case in ("plain replacement", "helper replacement"):
            with self.subTest(case=case):
                current = parsed[case]["staticRows"]
                self.assertEqual(stale_source_rows(previous, current, [grant]), [grant])
                self.assertEqual(current, [[path, "another case"]])

    def test_named_describe_row_cannot_borrow_another_scopes_timeout(self):
        imports = 'import { describe, test } from "bun:test";\n'
        row = 'test("case", () => {}, 20_000);'
        install = f"function install() {{ {row} }}\n"
        cases = (
            ("file to named", row, install + 'describe("new", install);'),
            ("named to named", install + 'describe("old", install);', install + 'describe("new", install);'),
            (
                "file to alias", row,
                f'const install = () => {{ {row} }}; const alias = install; describe("new", alias);',
            ),
            (
                "enclosing suite changes",
                install + 'describe("old", () => { describe("new", install); });',
                install + 'describe("parent", () => { describe("new", install); });',
            ),
        )
        pairs = [(_PROCESS_PATH, imports + base, imports + head) for _, base, head in cases]
        for (scope, _, _), (calls, problems) in zip(cases, self.compare_activity_pairs(pairs), strict=True):
            with self.subTest(scope=scope):
                self.assertEqual([(call["kind"], call["literal"]) for call in calls], [("row", 20_000)])
                self.assertEqual(len(problems), 1, problems)
                self.assertIn("rose from 5000 to 20000 ms", problems[0])

    def test_named_describe_preserves_source_identity_and_checks_each_suite(self):
        path = "test/control.test.ts"
        imports = 'import { describe, test } from "bun:test";\n'
        row = 'test("case", () => {}, 20_000);'
        base = imports + f'describe("first", () => {{ {row} }}); describe("second", () => {{ {row} }});'
        head = imports + f"""
            function install() {{ {row} }}
            const alias = install;
            describe("first", alias);
            describe("second", install);
        """
        pairs = [(path, base, head.replace("20_000", limit)) for limit in ("5_000", "20_000")]
        for limit, (calls, problems) in zip((5_000, 20_000), self.compare_activity_pairs(pairs), strict=True):
            with self.subTest(limit=limit):
                self.assertEqual([call["id"] for call in calls], [[path, "case"]])
                self.assertCountEqual(calls[0]["callerScopes"], [["first"], ["second"]])
                self.assertEqual(len(problems), int(limit > 5_000), problems)
                if problems:
                    self.assertIn("rose from 5000 to 20000 ms", problems[0])

    def test_named_describe_callback_checks_added_helper_and_repeated_invocations(self):
        path = "test/control.test.ts"
        base = """
            import { describe, test } from "bun:test";
            function install() { test("case", () => {}, 20_000); }
            describe("suite", install);
        """
        inline = base.replace('describe("suite", install);', 'describe("suite", () => { install(); });')
        pairs = [
            (path, base, base + "install();"),
            (path, base, base + 'describe("suite", install);'),
            (path, inline, inline.replace("install(); });", "install(); install(); });")),
        ]
        scopes = ([["suite"], []], [["suite"], ["suite"]], [["suite"], ["suite"]])
        for expected, (calls, problems) in zip(scopes, self.compare_activity_pairs(pairs), strict=True):
            with self.subTest(scopes=expected):
                self.assertEqual([call["id"] for call in calls], [[path, "case"]])
                self.assertCountEqual(calls[0]["callerScopes"], expected)
                self.assertEqual(len(problems), 1, problems)
                self.assertIn('Bun row ["case",1]: timeout rose from 5000 to 20000 ms', problems[0])

    def test_export_specifier_keeps_the_callback_registration_outside_its_suite(self):
        path = "test/control.test.ts"
        base = """
            import { describe, test } from "bun:test";
            function install() { test("case", () => {}, 20_000); }
            describe("suite", install);
        """
        exports = (
            "export { install };",
            "export { install as register };",
            "export { install as default };",
            "export type { install };",
        )
        pairs = [(path, base, base + declaration) for declaration in exports]
        for declaration, (calls, problems) in zip(exports, self.compare_activity_pairs(pairs), strict=True):
            with self.subTest(declaration=declaration):
                self.assertEqual([call["id"] for call in calls], [[path, "case"]])
                self.assertEqual(calls[0]["callerScopes"], [["suite"]])
                self.assertEqual(calls[0]["unknownCaller"], not declaration.startswith("export type"))
                if declaration.startswith("export type"):
                    self.assertEqual(problems, [])
                else:
                    self.assertEqual(len(problems), 1, problems)
                    self.assertIn('Bun row ["case",1]: timeout rose from 5000 to 20000 ms', problems[0])

    def test_helper_row_cannot_borrow_a_direct_rows_timeout(self):
        imports = 'import { describe, test } from "bun:test";\n'
        row = 'test("case", () => {}, 20_000);'
        base = imports + row
        cases = (
            ("helper", f"function install() {{ {row} }} install();"),
            ("opaque callback", f'function install() {{ {row} }} describe("other", choose(install));'),
        )
        pairs = [(_PROCESS_PATH, base, imports + registration) for _, registration in cases]
        for (location, _), (calls, problems) in zip(cases, self.compare_activity_pairs(pairs), strict=True):
            with self.subTest(location=location):
                self.assertEqual([(call["kind"], call["literal"]) for call in calls], [("row", 20_000)])
                self.assertEqual(len(problems), 1, problems)
                self.assertIn("rose from 5000 to 20000 ms", problems[0])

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
            unresolved_sites=(before["unresolvedSites"], after["unresolvedSites"]),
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
            unresolved_sites=(before["unresolvedSites"], after["unresolvedSites"]),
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
                    unresolved_sites=(before["unresolvedSites"], after["unresolvedSites"]),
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


if __name__ == "__main__":
    main()
