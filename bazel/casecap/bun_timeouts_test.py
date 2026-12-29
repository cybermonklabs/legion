"""Small controls for the Bun syntax and comparison checks; no test bodies are run."""

import contextlib
import copy
import io
import json
import os
import subprocess
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest import TestCase, main, mock

from bazel_patterns import RuleGraph
from casecap.bun_timeouts import (
    apply_bootstrap_bounds,
    check,
    command_timeout,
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


class BunTimeoutTest(TestCase):
    def compare(self, base, head, measured=None, table_bounds=None):
        file = "test/control.test.ts"
        compiler = (
            Path(os.environ["TEST_SRCDIR"], os.environ["BUN_TIMEOUT_TYPESCRIPT_RUNFILE"])
            if "BUN_TIMEOUT_TYPESCRIPT_RUNFILE" in os.environ
            else Path(os.environ["BUN_TIMEOUT_TYPESCRIPT"])
        )
        parsed = parse_sources({"base": [file, base], "head": [file, head]}, compiler)
        apply_bootstrap_bounds(file, parsed["base"]["calls"], measured or {})
        problems = parsed["head"]["problems"]
        compare_sources(file, parsed["base"]["calls"], parsed["head"]["calls"], [("//test:control", 120_000, 60_000)], {}, problems, table_bounds=table_bounds)
        return problems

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

    def test_a_declaration_moved_from_a_deleted_file_keeps_its_limit(self):
        compiler = (
            Path(os.environ["TEST_SRCDIR"], os.environ["BUN_TIMEOUT_TYPESCRIPT_RUNFILE"])
            if "BUN_TIMEOUT_TYPESCRIPT_RUNFILE" in os.environ
            else Path(os.environ["BUN_TIMEOUT_TYPESCRIPT"])
        ).resolve()

        def graph(files, timeout):
            args = ["$(rlocationpath @bun//:bun)", "members", "test", "--junit", "--", "bun", "test"]
            args += [f"--timeout={timeout}"] if timeout else []
            return RuleGraph([json.dumps({"type": "RULE", "rule": {
                "name": f"//test:{file.split('.')[0]}", "ruleClass": "sh_test",
                "ruleInput": [f"//test:{file}"],
                "attribute": [{"name": "args", "stringListValue": args}],
            }}) for file in files])

        def source(default, *rows):
            return (
                'import {beforeEach, setDefaultTimeout, test} from "bun:test";\n'
                f"setDefaultTimeout({default});\nbeforeEach(() => {{}});\n" + "".join(rows)
            )

        def row(name, timeout=""):
            return f'test("{name}", () => {{}}{timeout});\n'

        def rose(file, line, kind, key, before, after):
            return f"test/{file}:{line}: Bun {kind} {key}: timeout rose from {before} to {after} ms or is not listed"

        default, hook, one, two = '["setDefaultTimeout",1]', '["beforeEach",1]', '["one",1]', '["two",1]'
        old = {"old.test.ts": source("60_000", row("one"), row("two"))}
        split = {"a.test.ts": source("60_000", row("one")), "b.test.ts": source("60_000", row("two"))}
        older = {**old, "older.test.ts": source("60_000", row("two"))}
        renamed = 'import {test} from "bun:test";\ntest("two", () => {});\n'
        opaque = source("60_000", row("two", ", wait()")) + "function wait() { return 5_000; }\n"
        guarded = 'import {{setDefaultTimeout, test}} from "bun:test";\n{}setDefaultTimeout(50_000);{}\ntest("g", () => {{}});\n'
        rebound = (
            'import {{{} as setup, setDefaultTimeout, test}} from "bun:test";\n'
            'setDefaultTimeout(40_000);\nsetup(() => {{ 1; }});\ntest("r", () => {{}});\n'
        )
        skipped = (
            'import {{describe, setDefaultTimeout, test}} from "bun:test";\nsetDefaultTimeout(30_000);\n'
            '{}("scope", () => {{\n  test("s", () => {{}});\n}});\n'
        )
        untouched = {"u.test.ts": renamed, "old.test.ts": source("60_000", row("two"))}
        header = 'import {describe, setDefaultTimeout, test} from "bun:test";\nsetDefaultTimeout(60_000);\n'
        hidden = {
            "e": ('if (globalThis.off) {} else { test("e", () => {}); }\n', 'if (globalThis.off) { test("e", () => {}); }\n'),
            "o": ('false && test("o", () => {});\n', 'true && test("o", () => {});\n'),
            "t": ('try { throw 0; test("t", () => {}); } finally {}\n', 'try {} finally { test("t", () => {}); }\n'),
            "i": ('import {off as enabled} from "./flags";\nif (enabled) { test("i", () => {}); }\n',
                  'import {on as enabled} from "./flags";\nif (enabled) { test("i", () => {}); }\n'),
            "r": ('describe("d", () => {\n  if (globalThis.off) return;\n  test("r", () => {});\n});\n',
                  'describe("d", () => {\n  test("r", () => {});\n});\n'),
            "v": ('let run = test;\nrun("v", () => {});\n', 'let run = test;\nrun("v", () => {});\n'),
            "x": ('const cases = [1, 2];\ntest.each(cases)("x %s", () => {});\n',
                  'const cases = [1, 2];\ntest.each(cases)("x %s", () => {});\n'),
            "s": ('const xs = [1, 2];\ntest.each([...xs])("s %s", () => {});\n',
                  'const xs = [1, 2];\ntest.each([...xs])("s %s", () => {});\n'),
            "p": ('test("p", () => {});\n', 'for (const n of [1, 2, 3]) test("p", () => {});\n'),
            "ex": ('process.exit(0);\ntest("ex", () => {});\n', 'test("ex", () => {});\n'),
            "ki": ('process.kill(process.pid);\ntest("ki", () => {});\n', 'test("ki", () => {});\n'),
            "ab": ('process.abort();\ntest("ab", () => {});\n', 'test("ab", () => {});\n'),
            "bx": ('Bun.exit(0);\ntest("bx", () => {});\n', 'test("bx", () => {});\n'),
            "th": ('throw new Error("stop");\ntest("th", () => {});\n', 'test("th", () => {});\n'),
            "dx": ('describe("dx", () => {\n  process.exit(0);\n  test("dx", () => {});\n});\n',
                   'describe("dx", () => {\n  test("dx", () => {});\n});\n'),
            "na": ('const name = "old case";\ntest(name, () => {});\n', 'const name = "new case";\ntest(name, () => {});\n'),
            "ch": ('const choice = 1;\ntest.each([choice])("ch %s", () => {});\n',
                   'const choice = 2;\ntest.each([choice])("ch %s", () => {});\n'),
            "la": ('let label = "la";\nlabel = "lb";\ntest(label, () => {});\n', 'let label = "la";\ntest(label, () => {});\n'),
            "gl": ('globalThis.gl = "old";\ntest(gl, () => {});\n', 'globalThis.gl = "new";\ntest(gl, () => {});\n'),
            "sa": ('const same = "sa";\ntest(same, () => {});\n', 'const same = "sa";\ntest(same, () => {});\n'),
            "mu": ('let unused = 0, name = "seed";\nname = "old";\ntest(unused + name, () => {});\n',
                   'let unused = 0, name = "seed";\nname = "new";\ntest(unused + name, () => {});\n'),
            "tl": ('process[`exit`](0);\ntest("tl", () => {});\n', 'test("tl", () => {});\n'),
            "cw": ('const exit = "cwd";\nprocess[exit]();\ntest("cw", () => {});\n',
                   'const exit = "cwd";\nprocess[exit]();\ntest("cw", () => {});\n'),
        }
        setter = (
            'import {{beforeEach, setDefaultTimeout, test}} from "bun:test";\nsetDefaultTimeout(60_000);\nbeforeEach(() => {{}});\n'
            '{}\n' + row("one").replace("{", "{{").replace("}", "}}") + row("two").replace("{", "{{").replace("}", "}}")
        )
        resets = {
            "h": ("60_000", 'reset();\ntest("h", () => {});\nfunction reset() { setDefaultTimeout(5_000); }\n'),
            "q": ("50_000", 'if (globalThis.q) setDefaultTimeout(5_000);\ntest("q", () => {});\n'),
            "n": ("40_000", 'describe("n", () => {\n  setDefaultTimeout(5_000);\n});\ntest("n", () => {});\n'),
        }
        scenarios = [
            ("a true move, each new file with its own default and hook", old, split, {}, []),
            ("an added declaration with a changed value", old, {
                "a.test.ts": source("90_000", row("one")),
                "b.test.ts": source("60_000", row("two", ", 90_000")),
            }, {}, [
                rose("a.test.ts", 2, "default", default, 5000, 90000),
                rose("a.test.ts", 3, "hook", hook, 60000, 90000),
                rose("a.test.ts", 4, "row", one, 60000, 90000),
                rose("b.test.ts", 2, "default", default, 5000, 60000),
                rose("b.test.ts", 3, "hook", hook, 5000, 60000),
                rose("b.test.ts", 4, "row", two, 5000, 90000),
            ]),
            ("a second copy of a row or of a default, and new files that copy the default beside new rows", old, {
                "a.test.ts": source("60_000", row("one"), row("two")) + "setDefaultTimeout(60_000);\n",
                "b.test.ts": source("60_000", row("two")),
                "c.test.ts": source("60_000", row("new")),
                "d.test.ts": source("60_000", row("x", ", 5_000")),
            }, {}, [
                rose("a.test.ts", 6, "default", '["setDefaultTimeout",2]', 5000, 60000),
                *(rose(file, 2, "default", default, 5000, 60000) for file in ("b.test.ts", "c.test.ts", "d.test.ts")),
                *(rose(file, 3, "hook", hook, 5000, 60000) for file in ("b.test.ts", "c.test.ts", "d.test.ts")),
                rose("b.test.ts", 4, "row", two, 5000, 60000),
                rose("c.test.ts", 4, "row", '["new",1]', 5000, 60000),
            ]),
            ("the old file kept untouched", old, {**old, **split}, {}, None),
            ("a declaration held by two deleted files", older, split, {}, None),
            ("a declaration held by two deleted files, one with first-adoption table bounds", older, split,
             {"tables": {"test/older.test.ts": {("x", 1): 1}}}, None),
            ("a declaration also held by a changed file that stays",
             {**old, "kept.test.ts": source("60_000", row("two"), row("stays"))},
             {**split, "kept.test.ts": source("60_000", row("stays"))}, {}, None),
            ("a deleted file with first-adoption table bounds", old, split,
             {"tables": {"test/old.test.ts": {("x", 1): 1}}}, None),
            ("a renamed file under a 60 s command default", {"old.test.ts": renamed}, {"new.test.ts": renamed},
             {"timeout": 60_000}, []),
            ("a moved timeout that is not a literal", {"old.test.ts": opaque}, {"b.test.ts": opaque}, {},
             [f"test/b.test.ts:4: Bun row {two}: timeout must be a positive integer literal, got wait()"]),
            ("a guarded default, a rebound hook and a skipped describe", {
                "g.test.ts": guarded.format("if (false) { ", " }"),
                "r.test.ts": rebound.format("beforeAll"),
                "s.test.ts": skipped.format("describe.skip"),
            }, {
                "g2.test.ts": guarded.format("", ""),
                "r2.test.ts": rebound.format("beforeEach"),
                "s2.test.ts": skipped.format("describe"),
            }, {}, [
                rose("g2.test.ts", 2, "default", default, 5000, 50000),
                rose("g2.test.ts", 3, "row", '["g",1]', 5000, 50000),
                rose("r2.test.ts", 3, "hook", hook, 5000, 40000),
                rose("s2.test.ts", 2, "default", default, 5000, 30000),
                rose("s2.test.ts", 4, "row", '["scope","s",1]', 5000, 30000),
            ]),
            ("a row held by an untouched file and a deleted file moves", untouched,
             {"u.test.ts": renamed, "n.test.ts": source("60_000", row("two"))}, {}, []),
            ("a table of literal cases moves", {"y.test.ts": header + 'test.each([1, 2] as const)("y %s", () => {});\n'},
             {"y2.test.ts": header + 'test.each([1, 2] as const)("y %s", () => {});\n'}, {}, []),
            ("the same copy with a 61 s limit", untouched,
             {"u.test.ts": renamed, "n.test.ts": source("60_000", row("two", ", 61_000"))}, {}, None),
            ("a row under a branch, an operator, a try, a rebound condition, a return, a let alias, a table it cannot count, a loop, a stop before it or a changed local name",
             {f"{name}.test.ts": header + base for name, (base, _) in hidden.items()},
             {f"{name}2.test.ts": header + head for name, (_, head) in hidden.items()}, {}, [
                *(rose(f"{name}2.test.ts", 2, "default", default, 5000, 60000) for name in hidden),
                rose("e2.test.ts", 3, "row", '["e",1]', 5000, 60000),
                rose("o2.test.ts", 3, "row", '["o",1]', 5000, 60000),
                rose("t2.test.ts", 3, "row", '["t",1]', 5000, 60000),
                rose("i2.test.ts", 4, "row", '["i",1]', 5000, 60000),
                rose("r2.test.ts", 4, "row", '["d","r",1]', 5000, 60000),
                rose("v2.test.ts", 4, "row", '["v",1]', 5000, 60000),
                rose("x2.test.ts", 4, "row", '["x %s","each",1]', 5000, 60000),
                rose("s2.test.ts", 4, "row", '["s %s","each",1]', 5000, 60000),
                rose("p2.test.ts", 3, "row", '["p",1]', 5000, 60000),
                *(rose(f"{name}2.test.ts", 3, "row", f'["{name}",1]', 5000, 60000) for name in ("ex", "ki", "ab", "bx", "th")),
                rose("dx2.test.ts", 4, "row", '["dx","dx",1]', 5000, 60000),
                rose("na2.test.ts", 4, "row", '["name",1]', 5000, 60000),
                rose("ch2.test.ts", 4, "row", '["ch %s","each",1]', 5000, 60000),
                rose("la2.test.ts", 4, "row", '["label",1]', 5000, 60000),
                rose("gl2.test.ts", 4, "row", '["gl",1]', 5000, 60000),
                rose("mu2.test.ts", 5, "row", '["unused + name",1]', 5000, 60000),
                rose("tl2.test.ts", 3, "row", '["tl",1]', 5000, 60000),
            ]),
            ("a reset of the default in a function, under an if or in a describe, removed in the move", {
                f"{name}.test.ts": f'import {{describe, setDefaultTimeout, test}} from "bun:test";\nsetDefaultTimeout({limit});\n{body}'
                for name, (limit, body) in resets.items()
            }, {
                f"{name}2.test.ts": f'import {{setDefaultTimeout, test}} from "bun:test";\nsetDefaultTimeout({limit});\ntest("{name}", () => {{}});\n'
                for name, (limit, _) in resets.items()
            }, {}, [
                rose("h2.test.ts", 3, "row", '["h",1]', 5000, 60000),
                rose("q2.test.ts", 3, "row", '["q",1]', 5000, 50000),
                rose("n2.test.ts", 3, "row", '["n",1]', 5000, 40000),
            ]),
            ("a deleted file no base target ran", old, split, {"unselected": {"old.test.ts"}}, [
                *(rose(file, 2, "default", default, 5000, 60000) for file in ("a.test.ts", "b.test.ts")),
                *(rose(file, 3, "hook", hook, 5000, 60000) for file in ("a.test.ts", "b.test.ts")),
                rose("a.test.ts", 4, "row", one, 5000, 60000),
                rose("b.test.ts", 4, "row", two, 5000, 60000),
            ]),
            *((f"a reset through the default setter {how}, removed in the move", {"old.test.ts": setter.format(reset)}, split, {}, [
                *(rose(file, 3, "hook", hook, 5000, 60000) for file in ("a.test.ts", "b.test.ts")),
                rose("a.test.ts", 4, "row", one, 5000, 60000),
                rose("b.test.ts", 4, "row", two, 5000, 60000),
            ]) for how, reset in (
                ("passed as a value", "function reset(set) { set(5_000); }\nreset(setDefaultTimeout);"),
                ("in an object", "const configure = {setDefaultTimeout};\nconfigure.setDefaultTimeout(5_000);"),
            )),
            ("a declaration held by a deleted file and a deleted file no base target ran", older, split,
             {"unselected": {"older.test.ts"}}, None),
            ("a moved row beside a new row carries no default or hook", old, {
                "a.test.ts": source("60_000", row("one"), row("fresh", ", 5_000")),
                "b.test.ts": source("60_000", row("two")),
            }, {}, [
                rose("a.test.ts", 2, "default", default, 5000, 60000),
                rose("a.test.ts", 3, "hook", hook, 5000, 60000),
            ]),
        ]
        parsed = {}
        scanner_calls = []

        def shared_parse(inputs, compiler):
            missing = list(dict.fromkeys(tuple(value) for value in inputs.values() if tuple(value) not in parsed))
            if missing:
                scanner_calls.append(len(missing))
                answers = parse_sources({str(i): list(value) for i, value in enumerate(missing)}, compiler)
                parsed.update((value, answers[str(i)]) for i, value in enumerate(missing))
            return {key: copy.deepcopy(parsed[tuple(value)]) for key, value in inputs.items()}

        shared_parse({
            f"{name}:{side}:{file}": [f"test/{file}", text]
            for name, base, head, _, _ in scenarios
            for side, files in (("base", base), ("head", head)) for file, text in files.items()
        }, compiler)
        commit = [
            "git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
            "-c", "core.hooksPath=/dev/null", "commit", "-qm", "comparison base", "--no-gpg-sign", "--allow-empty",
        ]
        results = {}
        with (
            TemporaryDirectory(dir=os.environ.get("TEST_TMPDIR")) as directory,
            contextlib.chdir(directory),
            mock.patch.dict(os.environ, {"GITHUB_ACTIONS": "false"}),
            mock.patch("casecap.bun_timeouts.parse_sources", side_effect=shared_parse),
        ):
            local_compiler = Path("node_modules/typescript/lib/typescript.js")
            local_compiler.parent.mkdir(parents=True)
            local_compiler.symlink_to(compiler)
            for name in ("bazel/casecap/bun_timeouts.py", "bazel/test-case-exceptions.tsv", "test/.keep"):
                Path(name).parent.mkdir(parents=True, exist_ok=True)
                Path(name).write_text("")
            subprocess.run(["git", "init", "-q", "--template="], check=True)
            subprocess.run(["git", "add", "--", "bazel", "test"], check=True)
            for name, base, head, options, expected in scenarios:
                for file in Path("test").glob("*.test.ts"):
                    file.unlink()
                for file, text in base.items():
                    Path(f"test/{file}").write_text(text)
                subprocess.run(["git", "add", "-A", "--", "test"], check=True)
                subprocess.run(commit, check=True)
                for file in base.keys() - head.keys():
                    Path(f"test/{file}").unlink()
                for file, text in head.items():
                    Path(f"test/{file}").write_text(text)
                subprocess.run(["git", "add", "-A", "--", "test"], check=True)
                problems = []
                bounds = (
                    mock.patch("casecap.bun_timeouts.bootstrap_table_bounds", return_value=options["tables"])
                    if "tables" in options else contextlib.nullcontext()
                )
                with contextlib.redirect_stdout(io.StringIO()), bounds:
                    check(graph(head, options.get("timeout")), "HEAD",
                          graph(base.keys() - options.get("unselected", set()), options.get("timeout")), problems)
                results[name] = problems
        for name, _, _, _, expected in scenarios:
            if expected is not None:
                with self.subTest(case=name):
                    self.assertEqual(sorted(results[name]), sorted(expected))
        no_move = {
            "the old file kept untouched": [rose("a.test.ts", 2, "default", default, 5000, 60000)],
            "a declaration held by two deleted files": [rose("a.test.ts", 2, "default", default, 5000, 60000)],
            "a declaration held by a deleted file and a deleted file no base target ran": [
                rose("a.test.ts", 2, "default", default, 5000, 60000),
            ],
            "a declaration held by two deleted files, one with first-adoption table bounds": [
                rose("a.test.ts", 2, "default", default, 5000, 60000),
            ],
            "a declaration also held by a changed file that stays": [],
            "a deleted file with first-adoption table bounds": [rose("a.test.ts", 2, "default", default, 5000, 60000)],
        }
        for name, also in no_move.items():
            with self.subTest(case=name):
                for problem in [rose("b.test.ts", 4, "row", two, 5000, 60000), *also]:
                    self.assertIn(problem, results[name])
                if name != "the old file kept untouched" and name != "a deleted file with first-adoption table bounds":
                    self.assertNotIn(one, "\n".join(results[name]))
        with self.subTest(case="the same copy with a 61 s limit"):
            self.assertIn(rose("n.test.ts", 4, "row", two, 5000, 61000), results["the same copy with a 61 s limit"])
        with self.subTest(case="the scanner runs once"):
            self.assertEqual(len(scanner_calls), 1, scanner_calls)

    def test_only_static_census_rejects_stale_rows(self):
        path = "web/sample.test.ts"
        imports = 'import {describe, test} from "bun:test";'
        sources = {
            "base": [path, imports + "describe('scope', () => { test('removed', () => {}); });"],
            "head": [path, imports + "describe('scope', () => { test('kept', () => {}); });"],
            "table": [path, imports + "test.each([1, 2])('%i', () => {});"],
        }
        compiler = (
            Path(os.environ["TEST_SRCDIR"], os.environ["BUN_TIMEOUT_TYPESCRIPT_RUNFILE"])
            if "BUN_TIMEOUT_TYPESCRIPT_RUNFILE" in os.environ
            else Path(os.environ["BUN_TIMEOUT_TYPESCRIPT"])
        )
        parsed = parse_sources(sources, compiler)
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
