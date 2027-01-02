"""Small controls for the Bun syntax and comparison checks; no test bodies are run."""

import contextlib
import io
import json
import os
import re
import shlex
import shutil
import subprocess
from pathlib import Path
from tempfile import TemporaryDirectory
from typing import ClassVar
from unittest import TestCase, main, mock

from bazel_patterns import RuleGraph
from casecap.bun_timeouts import (
    EQUALS_FLAGS,
    FLAGS,
    PLAIN_FLAGS,
    PRELOAD_FLAGS,
    UNREAD_FLAGS,
    VALUE_FLAGS,
    Unjudged,
    applies,
    apply_bootstrap_bounds,
    check,
    command_timeout,
    compare_sources,
    config_values,
    files_run,
    graph_commands,
    held_files,
    inherited_default,
    literal_rows,
    parse_sources,
    path_words,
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

    def test_a_timeout_word_that_a_flag_takes_as_its_value_is_no_timeout(self):
        """Bun 1.4.4 takes the next word as the value of a VALUE_FLAGS flag whatever it is, so
        `--conditions --timeout=60000` sets no timeout; bazel/bun/case-timeout.sh passes it on so
        (CaseTimeoutTest)."""
        self.assertEqual(command_timeout(["--conditions", "--timeout=60000", "--conditions", "./a.test.ts"]), 5_000)
        self.assertEqual(command_timeout(["-t", "--timeout=60000", "a.test"]), 5_000)
        self.assertEqual(command_timeout(["--smol", "--timeout=60000", "a.test"]), 60_000)
        self.assertEqual(command_timeout(["--", "--timeout=60000"], enforce=False), 5_000)

    def test_a_capped_run_refuses_a_word_bun_test_does_not_read(self):
        """A word that starts with `-` and that no flag table holds, a PLAIN_FLAGS flag given a value,
        and a VALUE_FLAGS flag with no word left to take: a capped run refuses each, as
        bazel/bun/case-timeout.sh does. A run that is not capped (a package script, the change base)
        passes over such a word, as Bun 1.4.4 passes over a long flag that it does not read."""
        for words in (["--no-such-flag", "a.test"], ["-ut", "name"], ["-tname"], ["--todo=1"], ["--filter", "x"],
                      ["-F", "x"], ["-="], ["--conditions"]):
            with self.subTest(words=words):
                with self.assertRaises(ValueError):
                    command_timeout(words)
                self.assertEqual(command_timeout(words, enforce=False), 5_000)
        self.assertEqual(command_timeout(["--no-such-flag", "--timeout=9000"], enforce=False), 9_000)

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

    def test_a_new_target_keeps_the_limit_that_the_base_gave_a_row(self):
        compiler = (
            Path(os.environ["TEST_SRCDIR"], os.environ["BUN_TIMEOUT_TYPESCRIPT_RUNFILE"])
            if "BUN_TIMEOUT_TYPESCRIPT_RUNFILE" in os.environ
            else Path(os.environ["BUN_TIMEOUT_TYPESCRIPT"])
        ).resolve()
        row = 'import {test} from "bun:test";\ntest("a row", () => {});\n'

        def graph(**limits):
            return RuleGraph([json.dumps({"type": "RULE", "rule": {
                "name": f"//test:{name}", "ruleClass": "sh_test", "ruleInput": [f"//test:{file}.test.ts"],
                "attribute": [{"name": "args", "stringListValue": [
                    "$(rlocationpath @bun//:bun)", "members", "test", "--junit", "--", "bun", "test",
                    f"--timeout={limit}", f"{file}.test.ts",
                ]}],
            }}) for name, (file, limit) in limits.items()])

        def found(base, head):
            problems = []
            with contextlib.redirect_stdout(io.StringIO()):
                check(head, "HEAD", base, problems)
            return problems

        def refused(file, before):
            return [f'test/{file}.test.ts:2: Bun row ["a row",1]: timeout rose from {before} to 55000 ms or is not listed']

        with (
            TemporaryDirectory(dir=os.environ.get("TEST_TMPDIR")) as directory,
            contextlib.chdir(directory),
            mock.patch.dict(os.environ, {"GITHUB_ACTIONS": "false"}),
        ):
            local_compiler = Path("node_modules/typescript/lib/typescript.js")
            local_compiler.parent.mkdir(parents=True)
            local_compiler.symlink_to(compiler)
            files = {
                "bazel/casecap/bun_timeouts.py": "", "bazel/test-case-exceptions.tsv": "",
                "test/BUILD.bazel": "", "test/old.test.ts": row,
            }
            for name, contents in files.items():
                Path(name).parent.mkdir(parents=True, exist_ok=True)
                Path(name).write_text(contents)
            subprocess.run(["git", "init", "-q", "--template="], check=True)
            subprocess.run(["git", "add", "--", *files], check=True)
            subprocess.run([
                "git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
                "-c", "core.hooksPath=/dev/null", "commit", "-qm", "comparison base", "--no-gpg-sign",
            ], check=True)
            Path("test/BUILD.bazel").write_text("# a changed target\n")
            Path("test/new.test.ts").write_text(row)
            subprocess.run(["git", "add", "-A", "--", "test"], check=True)
            for case, base, head, expected in (
                ("a target of the base gave the row this limit",
                 graph(first=("old", 55_000)), graph(first=("old", 55_000), second=("old", 55_000)), []),
                ("the highest limit of the base counts",
                 graph(first=("old", 20_000), high=("old", 55_000), last=("old", 20_000)),
                 graph(first=("old", 20_000), high=("old", 55_000), last=("old", 20_000), second=("old", 55_000)), []),
                ("the target of the base has a new name",
                 graph(first=("old", 55_000)), graph(second=("old", 55_000)), []),
                ("each target of the base gave the row less",
                 graph(first=("old", 20_000)), graph(first=("old", 20_000), second=("old", 55_000)), refused("old", 20_000)),
                ("no target of the base ran the file",
                 graph(), graph(second=("old", 55_000)), refused("old", 5_000)),
            ):
                with self.subTest(case=case):
                    self.assertEqual(found(base, head), expected)
            Path("test/new.test.ts").write_text(row.replace("{});", "{}, 55000);"))
            with self.subTest(case="a limit in a new file starts at Bun's default"):
                self.assertEqual(
                    found(graph(first=("old", 55_000)), graph(first=("old", 55_000), second=("new", 5_000))),
                    refused("new", 5_000),
                )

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


class HelperCaseTest(TestCase):
    """A row that a helper registers is judged where the helper is called, with the guard the helper
    gives it: each case runs check() over a git base and a staged head, as the inventory does."""

    HELPER = (
        'import { describe, test } from "bun:test";\n'
        "export const processRowMs = 20_000;\n"
        "export function processRow(name: string, body: () => Promise<void>): void {\n"
        "  test(name, body, processRowMs);\n"
        "}\n"
        "export function processRowWithSetup(name: string, body: () => Promise<void>): void {\n"
        '  describe("", () => {\n'
        "    processRow(name, body);\n"
        "  });\n"
        "}\n"
    )
    PAGE = (
        'import { test } from "bun:test";\n'
        'import { processRow } from "./process-row";\n'
        'test("reads every page field", async () => {});\n'
        'processRow("starts the service", async () => {});\n'
    )

    @staticmethod
    def graph(inputs, timeout=None):
        words = [f"--timeout={timeout}"] if timeout else []
        return RuleGraph([json.dumps({"type": "RULE", "rule": {
            "name": "//test:rows", "ruleClass": "sh_test",
            "ruleInput": [f"//test:{name}" for name in inputs],
            "attribute": [{"name": "args", "stringListValue": [
                "$(rlocationpath @bun//:bun)", "members", "test", "--junit", "--", "bun", "test", *words,
            ]}],
        }})])

    def run_check(self, head, base=None, *, inputs=("page.test.ts",), head_inputs=None, timeout=None):
        """The findings and the summary of check() where the base holds `base` (the helper module and the
        page by default) and the head writes `head` over it: a text replaces a file, None deletes it."""
        compiler = (
            Path(os.environ["TEST_SRCDIR"], os.environ["BUN_TIMEOUT_TYPESCRIPT_RUNFILE"])
            if "BUN_TIMEOUT_TYPESCRIPT_RUNFILE" in os.environ
            else Path(os.environ["BUN_TIMEOUT_TYPESCRIPT"])
        ).resolve()
        files = {
            "bazel/casecap/bun_timeouts.py": "", "bazel/test-case-exceptions.tsv": "", "test/BUILD.bazel": "",
            "test/process-row.ts": self.HELPER, "test/page.test.ts": self.PAGE, **(base or {}),
        }
        with (
            TemporaryDirectory(dir=os.environ.get("TEST_TMPDIR")) as directory,
            contextlib.chdir(directory),
            mock.patch.dict(os.environ, {"GITHUB_ACTIONS": "false"}),
        ):
            local_compiler = Path("node_modules/typescript/lib/typescript.js")
            local_compiler.parent.mkdir(parents=True)
            local_compiler.symlink_to(compiler)
            for name, contents in files.items():
                Path(name).parent.mkdir(parents=True, exist_ok=True)
                Path(name).write_text(contents)
            subprocess.run(["git", "init", "-q", "--template="], check=True)
            subprocess.run(["git", "add", "--", *files], check=True)
            subprocess.run([
                "git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
                "-c", "core.hooksPath=/dev/null", "commit", "-qm", "comparison base", "--no-gpg-sign",
            ], check=True)
            for name, contents in head.items():
                if contents is None:
                    Path(name).unlink()
                else:
                    Path(name).write_text(contents)
            subprocess.run(["git", "add", "-A", "--", "test"], check=True)
            self.assertTrue(subprocess.run(["git", "diff", "--cached", "--quiet"]).returncode, "the head changes nothing")
            problems, output = [], io.StringIO()
            with contextlib.redirect_stdout(output):
                check(self.graph(head_inputs or inputs, timeout), "HEAD", self.graph(inputs, timeout), problems)
            return problems, output.getvalue()

    @staticmethod
    def refused(line, name, before, after):
        return f'test/page.test.ts:{line}: Bun row {name}: timeout rose from {before} to {after} ms or is not listed'

    def test_a_row_moved_into_a_helper_takes_the_helper_guard_at_its_call(self):
        moved = self.PAGE.replace('test("reads every page field"', 'processRow("reads every page field"')
        problems, _ = self.run_check({"test/page.test.ts": moved})
        self.assertEqual(problems, [self.refused(3, '["reads every page field",1]', 5000, 20000)])

    def test_a_literal_guard_raise_is_still_refused(self):
        raised = self.PAGE.replace("async () => {});\nprocessRow", "async () => {}, 8_000);\nprocessRow")
        problems, _ = self.run_check({"test/page.test.ts": raised})
        self.assertEqual(problems, [self.refused(3, '["reads every page field",1]', 5000, 8000)])

    def test_an_unchanged_helper_row_stays_quiet(self):
        plain = self.PAGE + 'test("a new plain row", async () => {});\n'
        problems, output = self.run_check({"test/page.test.ts": plain})
        self.assertEqual(problems, [])
        self.assertIn("compared 1 commands and 1 changed registration sources", output)
        problems, output = self.run_check({"test/process-row.ts": "\n" + self.HELPER})
        self.assertEqual(problems, [])
        self.assertIn("registration sources with HEAD", output)
        self.assertNotIn("changed registration sources", output)

    def test_a_new_helper_row_is_listed_as_a_new_literal_row_must_be(self):
        added = self.PAGE + 'processRow("a new process row", async () => {});\n'
        literal = self.PAGE + 'test("a new literal row", async () => {}, 20_000);\n'
        self.assertEqual(self.run_check({"test/page.test.ts": added})[0],
                         [self.refused(5, '["a new process row",1]', 5000, 20000)])
        self.assertEqual(self.run_check({"test/page.test.ts": literal})[0],
                         [self.refused(5, '["a new literal row",1]', 5000, 20000)])
        self.assertEqual(self.run_check({"test/page.test.ts": added}, timeout=20_000)[0], [])
        self.assertEqual(self.run_check({"test/page.test.ts": literal}, timeout=20_000)[0], [])

    def test_a_helper_that_calls_a_helper_gives_its_guard_at_the_outer_call(self):
        page = self.PAGE.replace('import { processRow }', 'import { processRow, processRowWithSetup }')
        moved = page.replace('test("reads every page field"', 'processRowWithSetup("reads every page field"')
        problems, _ = self.run_check({"test/page.test.ts": moved}, {"test/page.test.ts": page})
        self.assertEqual(problems, [self.refused(3, '["","reads every page field",1]', 5000, 20000)])

    def test_a_guard_parameter_of_a_helper_is_judged_at_each_call(self):
        helper = (
            'import { test } from "bun:test";\n'
            "export function processRow(name: string, body: () => Promise<void>, ms = 20_000): void {\n"
            "  test(name, body, ms);\n"
            "}\n"
        )
        problems, _ = self.run_check(
            {"test/process-row.ts": helper.replace("20_000", "30_000")}, {"test/process-row.ts": helper})
        self.assertEqual(problems, [self.refused(4, '["starts the service",1]', 20000, 30000)])
        row = 'processRow("starts the service", async () => {}'
        for passed, expected in (
            ("30_000", [self.refused(4, '["starts the service",1]', 20000, 30000)]),
            ("15_000", []),
            ("limit", ['test/page.test.ts:4: Bun row ["starts the service",1]: timeout must be a positive integer '
                       "literal, got limit"]),
        ):
            with self.subTest(passed=passed):
                page = self.PAGE.replace(row, f"{row}, {passed}") + "const limit = 30_000;\n"
                problems, _ = self.run_check({"test/page.test.ts": page}, {"test/process-row.ts": helper})
                self.assertEqual(problems, expected)

    def test_a_helper_of_the_same_file_is_judged_at_its_call(self):
        page = self.PAGE.replace(
            'test("reads every page field"',
            "function slowRow(name: string, body: () => Promise<void>) {\n  test(name, body, 9_000);\n}\n"
            'slowRow("an old slow row", async () => {});\ntest("reads every page field"',
        )
        moved = page.replace('test("reads every page field"', 'slowRow("reads every page field"')
        problems, _ = self.run_check({"test/page.test.ts": moved}, {"test/page.test.ts": page})
        self.assertEqual(problems, [self.refused(7, '["reads every page field",1]', 5000, 9000)])

    def test_a_moved_file_keeps_the_guards_of_its_helper_rows(self):
        moved = "test/pages.test.ts"
        problems, _ = self.run_check(
            {"test/page.test.ts": None, moved: self.PAGE}, head_inputs=("pages.test.ts",))
        self.assertEqual(problems, [])
        problems, _ = self.run_check(
            {"test/page.test.ts": None, moved: self.PAGE + 'processRow("a new process row", async () => {});\n'},
            head_inputs=("pages.test.ts",))
        self.assertEqual(problems, [
            'test/pages.test.ts:5: Bun row ["a new process row",1]: timeout rose from 5000 to 20000 ms or is not listed'])


BUN = "$(rlocationpath @bun//:bun)"


def rule_graph(records):
    return RuleGraph(json.dumps({"type": "RULE", "rule": {
        "name": name, "ruleClass": kind, "attribute": [
            {"name": key, "stringListValue": list(values)} for key, values in attributes.items()
        ],
    }}) for name, kind, attributes in records)


class FilesRunTest(TestCase):
    """The test files a Bun runner runs, as bazel/test-inventory.sh counts them."""

    TRACKED = {"pkg/package.json", "pkg/a.test.ts", "pkg/b.test.ts", "pkg/e2e/c.test.ts", "pkg/src/main.ts",
               "pkg/tsconfig.json", "pkg/check.sh", "other/d.test.ts", "pkg/xa.test.ts", "pkg/setup.ts",
               "pkg/sub/a.test.ts", "pkg/sub/b.test.ts", "pkg/sub/helper.ts", "pkg/other/sub/c.test.ts",
               "pkg/sub2/f.test.ts", "pkg/sub/deep/d.test.ts", "pkg/node_modules/m.test.ts", "pkg/NODE_MODULES/u.test.ts",
               "pkg/sub/node_modules/m.test.ts", "pkg/.cache/h.test.ts", "pkg/sub/.hid/h.test.ts",
               "pkg/onlydot/.h/x.test.ts"}
    MANY = ["//pkg:a.test.ts", "//pkg:xa.test.ts", "//pkg:sub/a.test.ts", "//pkg:sub/b.test.ts", "//pkg:sub/helper.ts",
            "//pkg:sub/deep/d.test.ts", "//pkg:other/sub/c.test.ts", "//pkg:sub2/f.test.ts", "//other:d.test.ts"]
    TESTS = {"pkg/a.test.ts", "pkg/xa.test.ts", "pkg/sub/a.test.ts", "pkg/sub/b.test.ts", "pkg/sub/deep/d.test.ts",
             "pkg/other/sub/c.test.ts", "pkg/sub2/f.test.ts"}
    MANIFEST = json.dumps({"scripts": {"test": "bun test --path-ignore-patterns=e2e/**", "lint": "biome check ."}})
    CAPPED = ("bun-runner", "bun-case-cap")
    HIDDEN = ["//pkg:node_modules/m.test.ts", "//pkg:NODE_MODULES/u.test.ts", "//pkg:sub/node_modules/m.test.ts",
              "//pkg:.cache/h.test.ts", "//pkg:sub/.hid/h.test.ts"]

    def graph(self, command, data, tags=CAPPED, service=False, directory="pkg"):
        args = [BUN, "members", directory, "--junit", "--", *command]
        held = {"srcs": ["//bazel/bun:runner.sh"], "data": data, "tags": tags}
        if service:
            return rule_graph([("//pkg:t", "service_test", {"args": args, "test": ["//pkg:t_inner"]}),
                               ("//pkg:t_inner", "sh_binary", held)]), "//pkg:t_inner", ["//pkg:t"]
        return rule_graph([("//pkg:t", "sh_test", {**held, "args": args})]), "//pkg:t", []

    def runs(self, command, data, **kwargs):
        graph, name, wrappers = self.graph(command, data, **kwargs)
        return files_run(graph, name, {"pkg/package.json": self.MANIFEST}.get, self.TRACKED, wrappers)

    def test_a_run_that_names_its_files_runs_only_those(self):
        data = ["//pkg:a.test.ts", "//pkg:b.test.ts", "//pkg:src/main.ts"]
        self.assertEqual(self.runs(["bun", "test", "a.test.ts"], data), {"pkg/a.test.ts"})
        self.assertEqual(self.runs(["bun", "test", "./a.test.ts", "--timeout", "9000"], data), {"pkg/a.test.ts"})

    def test_a_named_file_the_target_does_not_declare_runs_nowhere(self):
        """Bun skips a filter that matches no file of its sandbox when another one matches, so a
        file named in bun_args and missing from srcs and data never runs."""
        self.assertEqual(self.runs(["bun", "test", "a.test.ts", "e2e/c.test.ts"], ["//pkg:a.test.ts"]),
                         {"pkg/a.test.ts"})

    def test_a_path_word_names_one_file_or_the_test_files_of_one_directory(self):
        """Bun reads a word that starts with ./, ../ or / as a path, not as a filter a path holds:
        it runs that one file, whatever its name, or the test files that its scan of that
        directory finds (test_a_scan_passes_over_node_modules_and_dot_directories)."""
        files = ["//pkg:a.test.ts", "//pkg:xa.test.ts", "//pkg:sub/a.test.ts", "//pkg:sub/b.test.ts",
                 "//pkg:sub/helper.ts", "//pkg:other/sub/c.test.ts", "//pkg:sub2/f.test.ts", "//other:d.test.ts"]
        for words, run in (
            (["./a.test.ts"], {"pkg/a.test.ts"}),
            (["./sub"], {"pkg/sub/a.test.ts", "pkg/sub/b.test.ts"}),
            (["./sub/"], {"pkg/sub/a.test.ts", "pkg/sub/b.test.ts"}),
            (["./sub/helper.ts"], {"pkg/sub/helper.ts"}),
            (["../other/d.test.ts"], {"other/d.test.ts"}),
            (["./sub", "--path-ignore-patterns", "sub/b.test.ts"], {"pkg/sub/a.test.ts"}),
            (["./a.test.ts", "--path-ignore-patterns=a.test.ts"], set()),
        ):
            with self.subTest(words=words):
                self.assertEqual(self.runs(["bun", "test", *words], files), run)
        self.assertEqual(self.runs(["bun", "test", "./a.test.ts", "./sub/b.test.ts"], ["//pkg:a.test.ts"]),
                         {"pkg/a.test.ts"})

    def test_once_one_word_is_a_path_every_word_is_a_path(self):
        """Where one word is a path word, Bun 1.4.4 reads each word that is no flag and no flag's
        value as a path from its working directory, and skips one that names nothing."""
        for words, run in (
            (["./a.test.ts", "sub"], {"pkg/a.test.ts", "pkg/sub/a.test.ts", "pkg/sub/b.test.ts", "pkg/sub/deep/d.test.ts"}),
            (["./a.test.ts", "b.test"], {"pkg/a.test.ts"}),
            (["./sub", "a.test"], {"pkg/sub/a.test.ts", "pkg/sub/b.test.ts", "pkg/sub/deep/d.test.ts"}),
            (["a.test.ts", "./sub"], {"pkg/a.test.ts", "pkg/sub/a.test.ts", "pkg/sub/b.test.ts", "pkg/sub/deep/d.test.ts"}),
            (["./a.test.ts", "sub/helper.ts"], {"pkg/a.test.ts", "pkg/sub/helper.ts"}),
            (["./a.test.ts", "other"], {"pkg/a.test.ts", "pkg/other/sub/c.test.ts"}),
            (["./a.test.ts", "."], self.TESTS),
        ):
            with self.subTest(words=words):
                self.assertEqual(self.runs(["bun", "test", *words], self.MANY), run)

    def test_dot_and_dot_dot_alone_are_filters(self):
        """Bun reads `.` alone as a filter that every test file's path holds, and `..` alone as a
        filter that none holds (it fails), not as the directory either names."""
        self.assertEqual(self.runs(["bun", "test", "."], self.MANY), self.TESTS)
        self.assertEqual(self.runs(["bun", "test", ".."], self.MANY), set())
        self.assertEqual(self.runs(["bun", "test", "sub"], self.MANY),
                         {"pkg/sub/a.test.ts", "pkg/sub/b.test.ts", "pkg/sub/deep/d.test.ts", "pkg/other/sub/c.test.ts",
                          "pkg/sub2/f.test.ts"})

    def test_a_scan_passes_over_node_modules_and_dot_directories(self):
        """Bun's scan of a directory, where it has no word, a filter or a path that names a
        directory, walks no directory below it that is named node_modules, in any case, or whose
        name starts with `.`. It walks such a directory that a path names, and runs a file in one
        that a path names."""
        sub = {"pkg/sub/a.test.ts", "pkg/sub/b.test.ts", "pkg/sub/deep/d.test.ts"}
        for words, run in (
            ([], self.TESTS),
            (["."], self.TESTS),
            (["./"], self.TESTS),
            (["sub"], sub | {"pkg/other/sub/c.test.ts", "pkg/sub2/f.test.ts"}),
            (["m.test"], set()),
            (["./sub"], sub),
            (["./a.test.ts", "sub"], sub | {"pkg/a.test.ts"}),
            (["./node_modules"], {"pkg/node_modules/m.test.ts"}),
            (["./NODE_MODULES"], {"pkg/NODE_MODULES/u.test.ts"}),
            (["./sub/.hid"], {"pkg/sub/.hid/h.test.ts"}),
            (["./a.test.ts", ".cache"], {"pkg/a.test.ts", "pkg/.cache/h.test.ts"}),
            (["./sub/node_modules/m.test.ts"], {"pkg/sub/node_modules/m.test.ts"}),
        ):
            with self.subTest(words=words):
                self.assertEqual(self.runs(["bun", "test", *words], self.MANY + self.HIDDEN), run)

    def test_a_scan_walks_no_directory_bun_has_read(self):
        """Bun reads its working directory and each directory above it before it scans, and
        walks no directory it has read. So a path above the working directory does not run the
        test files of the directory below it that holds the working directory, and a path that
        names a directory Bun has read runs nothing once a scan has met a file or directory."""
        sub = {"pkg/sub/a.test.ts", "pkg/sub/b.test.ts", "pkg/sub/deep/d.test.ts"}
        for words, run in (
            (["./a.test.ts", ".."], {"pkg/a.test.ts", "other/d.test.ts"}),
            (["../"], {"other/d.test.ts"}),
            (["..", "./sub"], sub | {"other/d.test.ts"}),
            (["./sub", ".."], sub),
            (["./sub", "."], sub),
            (["../pkg"], self.TESTS),
            (["../", "../pkg"], {"other/d.test.ts"}),
            (["../other", "./"], {"other/d.test.ts"}),
        ):
            with self.subTest(words=words):
                self.assertEqual(self.runs(["bun", "test", *words], self.MANY), run)
        self.assertEqual(self.runs(["bun", "test", "./a.test.ts", "../.."], self.MANY, directory="pkg/sub"),
                         {"pkg/sub/a.test.ts", "other/d.test.ts"})

    def test_a_bare_parallel_takes_no_value(self):
        """Bun 1.4.4 takes the value of --parallel only after `=`."""
        self.assertEqual(self.runs(["bun", "test", "--parallel", "./a.test.ts"], self.MANY), {"pkg/a.test.ts"})
        self.assertEqual(self.runs(["bun", "test", "--parallel=2", "./a.test.ts"], self.MANY), {"pkg/a.test.ts"})
        self.assertEqual(self.runs(["bun", "test", "--parallel", "xa"], self.MANY), {"pkg/xa.test.ts"})

    def test_ignore_patterns_are_globs_that_drop_a_directory_they_match(self):
        """Bun reads an ignore pattern as a glob from its working directory, in which `*` stops at
        `/`, and skips a directory the pattern matches with every file under it."""
        for pattern, dropped in (
            ("*.test.ts", {"pkg/a.test.ts", "pkg/xa.test.ts"}),
            ("*/a.test.ts", {"pkg/sub/a.test.ts"}),
            ("**/a.test.ts", {"pkg/a.test.ts", "pkg/sub/a.test.ts"}),
            ("sub", {"pkg/sub/a.test.ts", "pkg/sub/b.test.ts", "pkg/sub/deep/d.test.ts"}),
            ("sub/*", {"pkg/sub/a.test.ts", "pkg/sub/b.test.ts", "pkg/sub/deep/d.test.ts"}),
            ("sub/deep", {"pkg/sub/deep/d.test.ts"}),
            ("sub/", set()),
            ("**/sub", {"pkg/sub/a.test.ts", "pkg/sub/b.test.ts", "pkg/sub/deep/d.test.ts", "pkg/other/sub/c.test.ts"}),
            ("sub/{a,b}.test.ts", {"pkg/sub/a.test.ts", "pkg/sub/b.test.ts"}),
            ("?.test.ts", {"pkg/a.test.ts"}),
            ("[ab].test.ts", {"pkg/a.test.ts"}),
            ("!a.test.ts", self.TESTS - {"pkg/a.test.ts"}),
        ):
            with self.subTest(pattern=pattern):
                self.assertEqual(self.runs(["bun", "test", f"--path-ignore-patterns={pattern}"], self.MANY),
                                 self.TESTS - dropped)
        self.assertEqual(self.runs(["bun", "test", "./sub/helper.ts", "--path-ignore-patterns=sub/*.ts"], self.MANY),
                         set())
        self.assertFalse(applies("pkg/sub/deep/d.test.ts", "pkg", ["--path-ignore-patterns=sub"]))
        self.assertTrue(applies("pkg/sub/a.test.ts", "pkg", ["--path-ignore-patterns=*.test.ts"]))

    def test_a_preload_runs_whatever_the_other_words_say(self):
        """Bun loads each --preload, `./setup.ts` as written, even where an ignore pattern
        matches it, and reads the word after --preload as its value, not as a path word."""
        data = ["//pkg:a.test.ts", "//pkg:xa.test.ts", "//pkg:setup.ts", "//pkg:sub/a.test.ts", "//pkg:sub/helper.ts"]
        for words, run in (
            (["--preload", "./setup.ts", "a.test.ts"],
             {"pkg/a.test.ts", "pkg/xa.test.ts", "pkg/sub/a.test.ts", "pkg/setup.ts"}),
            (["--preload", "./setup.ts", "--path-ignore-patterns=setup.ts", "./a.test.ts"],
             {"pkg/a.test.ts", "pkg/setup.ts"}),
            (["--preload=./sub/helper.ts", "--path-ignore-patterns=sub", "a.test"],
             {"pkg/a.test.ts", "pkg/xa.test.ts", "pkg/sub/helper.ts"}),
        ):
            with self.subTest(words=words):
                self.assertEqual(self.runs(["bun", "test", *words], data), run)
        self.assertTrue(applies("pkg/setup.ts", "pkg", ["--preload", "./setup.ts", "a.test.ts"]))
        self.assertTrue(applies("pkg/setup.ts", "pkg", ["--preload", "./setup.ts", "--path-ignore-patterns=setup.ts", "a.test"]))
        self.assertTrue(applies("pkg/sub/helper.ts", "pkg", ["--preload=./sub/helper.ts", "--path-ignore-patterns=sub", "a.test"]))

    # A value Bun 1.4.4 takes for each flag of VALUE_FLAGS but UNREAD_FLAGS and the preloads (each
    # probed: `bun test FLAG VALUE` runs every test file, exit 0), after the flags it needs beside it.
    VALUE_WORDS: ClassVar[dict[str, list[str]]] = {
        "--conditions": ["cond"], "--console-depth": ["3"], "--coverage-dir": ["covd"], "--coverage-reporter": ["text"],
        "--cpu-prof-dir": ["--cpu-prof", "profd"], "--cpu-prof-interval": ["--cpu-prof", "1000"],
        "--cpu-prof-name": ["--cpu-prof", "p.cpuprofile"], "--cron-period": ["--cron-title", "ct", "1m"],
        "--cron-title": ["--cron-period", "1m", "ct"], "-d": ["X:1"], "--define": ["X:1"],
        "--disable-warning": ["DEP0040"], "--dns-result-order": ["ipv4first"], "--drop": ["dbg"], "-e": ["1"],
        "--env-file": ["e.env"], "--eval": ["1"], "--extension-order": [".ts,.js"], "--feature": ["FEAT"],
        "--fetch-preconnect": ["http://127.0.0.1:9"], "--heap-prof-dir": ["--heap-prof", "heapd"],
        "--heap-prof-interval": ["--heap-prof", "524288"], "--heap-prof-name": ["--heap-prof", "h.heapprofile"],
        "--install": ["auto"], "--jsx-factory": ["h"], "--jsx-fragment": ["Frag"], "--jsx-import-source": ["preact"],
        "--jsx-runtime": ["classic"], "-l": [".txt:text"], "--loader": [".txt:text"], "--main-fields": ["main"],
        "--max-concurrency": ["20"], "--max-http-header-size": ["16384"], "-p": ["1"], "--parallel-delay": ["5"],
        "--path-ignore-patterns": ["zz"], "--port": ["31977"], "--print": ["1"], "--redirect-warnings": ["warn.txt"],
        "--reporter": ["dots"], "--reporter-outfile": ["out.xml"], "--rerun-each": ["1"], "--retry": ["1"],
        "--seed": ["7"], "-t": ["^t$"], "--test-name-pattern": ["^t$"], "--timeout": ["9000"], "--timings": ["t.json"],
        "--title": ["ttl"], "--tsconfig-override": ["tsc.json"], "--unhandled-rejections": ["warn"],
        "--user-agent": ["agent1"], "--watch-kill-signal": ["SIGTERM"],
    }

    def test_the_word_after_a_value_flag_is_its_value(self):
        """Bun 1.4.4 takes the next word as the value of each flag of VALUE_FLAGS where no `=` gives
        one, so that word is no filter and no path; it takes the value of EQUALS_FLAGS (--bail,
        --config, -c, --parallel, --inspect...) only after `=`, and PLAIN_FLAGS take none. Alone, `2`
        and `sub2` are filters that sub2/f.test.ts holds, and the values of VALUE_WORDS are filters
        that no path holds, so Bun would run no file."""
        named = {"pkg/a.test.ts", "pkg/xa.test.ts", "pkg/sub/a.test.ts"}
        for flag, value in (("--retry", "2"), ("--rerun-each", "2"), ("--seed", "2"), ("--parallel-delay", "2"),
                            ("--max-concurrency", "2"), ("--coverage-dir", "sub2"), ("--reporter-outfile", "sub2"),
                            ("--env-file", "sub2"), ("--tsconfig-override", "sub2"), ("--conditions", "sub2"),
                            ("--console-depth", "2"), ("--port", "2"), ("--title", "sub2"), ("--user-agent", "sub2"),
                            ("--jsx-factory", "sub2"), ("--drop", "sub2"), ("--feature", "sub2"), ("-e", "2"),
                            ("--eval", "2"), ("-p", "2"), ("--print", "2"), ("--disable-warning", "sub2")):
            with self.subTest(flag=flag):
                self.assertEqual(self.runs(["bun", "test", flag, value, "a.test"], self.MANY), named)
        self.assertEqual(set(self.VALUE_WORDS), VALUE_FLAGS - UNREAD_FLAGS - PRELOAD_FLAGS)
        for flag, words in sorted(self.VALUE_WORDS.items()):
            with self.subTest(flag=flag):
                self.assertEqual(self.runs(["bun", "test", *words[:-1], flag, words[-1]], self.MANY), self.TESTS)
        for words in (["a.test", "2"], ["--bail", "2", "a.test"], ["-c", "sub2", "a.test"], ["--config", "sub2", "a.test"],
                      ["--inspect", "sub2", "a.test"], ["--smol", "sub2", "a.test"], ["-u", "sub2", "a.test"],
                      ["--cpu-prof", "sub2", "a.test"]):
            with self.subTest(words=words):
                self.assertEqual(self.runs(["bun", "test", *words], self.MANY), named | {"pkg/sub2/f.test.ts"})
        for flag, value in (("--coverage-reporter", "text"), ("--reporter", "junit"), ("--define", "x:1"),
                            ("-d", "x:1"), ("--timings", "t.json"), ("--shard", "1/2"), ("-t", "name")):
            with self.subTest(flag=flag):
                self.assertEqual(path_words([flag, value, "a.test"]), ([], ["a.test"], [flag, value]))

    def test_a_timeout_word_that_a_flag_takes_is_its_value_here_too(self):
        """`--conditions --timeout=60000 --conditions ./a.test.ts`: each --conditions takes the
        word after it, so Bun runs every test file of its directory (with no --timeout), and no word
        is a path."""
        self.assertEqual(self.runs(["bun", "test", "--conditions", "--timeout=60000", "--conditions", "./a.test.ts"],
                                   self.MANY), self.TESTS)

    def test_each_spelling_of_a_preload_is_a_preload(self):
        """Bun reads -r, --require and --import as --preload, with the value after a space or `=`."""
        data = [*self.MANY, "//pkg:setup.ts"]
        for words in (["-r", "./setup.ts", "sub2"], ["--require", "./setup.ts", "sub2"],
                      ["--import", "./setup.ts", "sub2"], ["-r=./setup.ts", "sub2"], ["--preload=./setup.ts", "sub2"]):
            with self.subTest(words=words):
                self.assertEqual(self.runs(["bun", "test", *words], data), {"pkg/setup.ts", "pkg/sub2/f.test.ts"})
                self.assertTrue(applies("pkg/setup.ts", "pkg", words))
                self.assertFalse(applies("pkg/a.test.ts", "pkg", words))
        # Beside a filter, a path reading of ./setup.ts would run setup.ts alone: `a.test` would be a
        # path that names nothing. So each spelling of a preload must be read as one here.
        for flag in ("--preload", "-r", "--require", "--import"):
            with self.subTest(flag=flag):
                self.assertEqual(self.runs(["bun", "test", flag, "./setup.ts", "a.test"], data),
                                 {"pkg/setup.ts", "pkg/a.test.ts", "pkg/xa.test.ts", "pkg/sub/a.test.ts"})

    def test_a_script_run_finds_test_files_in_its_directory_less_its_ignore_patterns(self):
        data = ["//pkg:a.test.ts", "//pkg:b.test.ts", "//pkg:e2e/c.test.ts", "//pkg:src/main.ts", "//other:d.test.ts"]
        self.assertEqual(self.runs(["bun", "run", "test"], data), {"pkg/a.test.ts", "pkg/b.test.ts"})

    def test_a_service_wrapper_gives_the_command_of_its_runner(self):
        data = ["//pkg:a.test.ts", "//pkg:b.test.ts"]
        self.assertEqual(self.runs(["bun", "test", "b.test.ts"], data, service=True), {"pkg/b.test.ts"})

    def test_a_step_runs_only_the_declared_files_its_command_names(self):
        data = ["//pkg:a.test.ts", "//pkg:tsconfig.json"]
        step = ("bun-runner",)
        self.assertEqual(self.runs(["bun", "x", "--no-install", "tsgo", "-p", "tsconfig.json"], data, tags=step),
                         {"pkg/tsconfig.json"})
        self.assertEqual(self.runs(["bun", "run", "lint"], data, tags=step), set())
        self.assertEqual(self.runs(["bun", "a.test.ts"], ["//pkg:tsconfig.json"], tags=step), set())

    def test_its_data_counts_where_the_command_cannot_say(self):
        data = ["//pkg:a.test.ts", "//pkg:check.sh"]
        self.assertIsNone(self.runs(["bash", "check.sh"], data, tags=("bun-runner",)))
        self.assertIsNone(self.runs(["bun", "test", "a.test.ts"], data, tags=("other",)))
        graph, name, _ = self.graph(["bun", "run", "missing"], data)
        self.assertIsNone(files_run(graph, name, {"pkg/package.json": self.MANIFEST}.get, self.TRACKED))
        problems = []
        list(graph_commands(graph, {"pkg/package.json": self.MANIFEST}, problems))
        self.assertEqual(problems, ["//pkg:t: 'missing' is not one literal bun test command"])

    def test_any_entry_a_scan_meets_counts_as_met(self):
        """A scan meets each entry of a directory it walks, one it passes over too: so a directory
        that holds only a dot directory, or only a file that is no test file, stops a later path
        that names a directory Bun has read."""
        self.assertEqual(self.runs(["bun", "test", "./a.test.ts", "./onlydot", "."],
                                   [*self.MANY, "//pkg:onlydot/.h/x.test.ts"]), {"pkg/a.test.ts"})
        self.assertEqual(self.runs(["bun", "test", "./a.test.ts", "./src", ".."], [*self.MANY, "//pkg:src/main.ts"]),
                         {"pkg/a.test.ts"})

    def test_dash_alone_and_the_words_after_two_dashes_are_filters(self):
        """Bun 1.4.4 reads `-` alone as a filter, and each word after `--` as one, `--nope` too."""
        self.assertEqual(self.runs(["bun", "test", "-"], self.MANY), set())
        self.assertEqual(self.runs(["bun", "test", "--", "--nope"], self.MANY), set())
        self.assertEqual(self.runs(["bun", "test", "--", "--nope", "xa"], self.MANY), {"pkg/xa.test.ts"})

    def test_a_command_this_reader_cannot_judge_is_unjudged(self):
        """files_run does not judge a command that gives a word these readers do not read, a flag that
        picks the files in a way it does not read, or a path that names none of the declared files
        before a path that Bun scans only while no scan has met an entry: Bun's tree may hold a
        file there that the declared files do not, as a generated file or an absolute path."""
        for words in (["--no-such-flag", "a.test"], ["-ut", "a.test"], ["-tname", "a.test"], ["--todo=1", "a.test"],
                      ["--filter", "x", "a.test"], ["-F", "x"], ["--shard=1/2"], ["--changed"], ["-h"], ["--help"],
                      ["--cwd", "sub"], ["--test-worker"], ["./a.test.ts", "./gen", "."], ["./nope", ".."],
                      ["/abs/pkg/sub2", "."], ["./a.test.ts", "./onlyhelper", ".."], ["./sub/none.ts", "."]):
            with self.subTest(words=words), self.assertRaises(Unjudged):
                self.runs(["bun", "test", *words], self.MANY)
        with self.assertRaisesRegex(Unjudged, "pkg/gen names no declared file"):
            self.runs(["bun", "test", "./a.test.ts", "./gen", "."], self.MANY)
        # A path that names none of the declared files, with no later path of that kind, is judged.
        sub = {"pkg/sub/a.test.ts", "pkg/sub/b.test.ts", "pkg/sub/deep/d.test.ts"}
        for words, run in ((["./a.test.ts", "./gen"], {"pkg/a.test.ts"}), (["./nope", "./sub"], sub),
                           (["./gen", "./sub", "."], sub), (["./a.test.ts", ".."], {"pkg/a.test.ts", "other/d.test.ts"})):
            with self.subTest(words=words):
                self.assertEqual(self.runs(["bun", "test", *words], self.MANY), run)

    def test_the_inventory_counts_none_of_the_data_of_an_unjudged_command(self):
        """held_files, which bazel/test-inventory.sh reads: the runner of a command that files_run
        does not judge holds none of its data, and a problem names it, so the inventory fails."""
        problems = []
        graph, name, wrappers = self.graph(["bun", "test", "./nope", ".."], self.MANY)
        self.assertEqual(held_files(graph, name, {}.get, self.TRACKED, wrappers, problems), set())
        self.assertEqual(len(problems), 1)
        self.assertRegex(problems[0], r"^//pkg:t: the inventory cannot tell which files its Bun command runs: "
                                      r"pkg/nope names no declared file .*; so it counts none of the target's data as run$")
        graph, name, wrappers = self.graph(["bun", "test", "./a.test.ts", ".."], self.MANY)
        self.assertEqual(held_files(graph, name, {}.get, self.TRACKED, wrappers, problems),
                         {"pkg/a.test.ts", "other/d.test.ts"})
        self.assertEqual(len(problems), 1)


class CaseTimeoutTest(TestCase):
    """bazel/bun/case-timeout.sh, which gives a capped run's words to Bun, holds the flag tables of
    casecap.bun_timeouts and reads each word as they do, so the timeout ratchet and the inventory
    read the command that Bun gets."""

    SCRIPT = Path(__file__).resolve().parent.parent / "bun" / "case-timeout.sh"

    def shell(self, *cases):
        """For each list of words, (exit status, the words that bun_case_timeout_args gives Bun), read
        in one bash that sources the script, as bazel/bun/runner.sh does."""
        program = [f"source {shlex.quote(str(self.SCRIPT))}"]
        for words in cases:
            program.append(
                f"if bun_case_timeout_args {' '.join(map(shlex.quote, words))} 2>/dev/null; then printf '0\\0'; "
                "if ((${#capped_args[@]})); then printf '%s\\0' \"${capped_args[@]}\"; fi; "
                "else printf '%s\\0' \"$?\"; fi; printf '\\036\\0'")
        output = subprocess.run(["bash", "-c", "\n".join(program)], capture_output=True, check=True).stdout
        results = []
        for record in output.split(b"\x1e\0")[:-1]:
            status, *given = record.split(b"\0")[:-1]
            results.append((int(status), [word.decode() for word in given]))
        self.assertEqual(len(results), len(cases))
        return results

    def test_the_script_lists_the_flags_of_the_tables(self):
        text = re.sub(r"\\\n\s*", "", self.SCRIPT.read_text())
        listed = set()
        for patterns in re.findall(r"^\s*(-[^\s()]*)\)", text, re.MULTILINE):
            listed.update(pattern for pattern in patterns.split("|") if pattern != "-*")
        self.assertGreater(len(listed), 100)
        self.assertEqual(listed, FLAGS | VALUE_FLAGS | EQUALS_FLAGS | PLAIN_FLAGS)

    def test_the_script_reads_each_flag_as_the_tables_do(self):
        """For each flag, [flag, --timeout=60000, a.test]: a flag of FLAGS is refused; one of
        VALUE_FLAGS takes --timeout=60000 as its value, and alone is refused; one of EQUALS_FLAGS or
        PLAIN_FLAGS leaves --timeout=60000 a timeout, and PLAIN_FLAGS refuse a value after `=`."""
        flags = sorted(FLAGS | VALUE_FLAGS | EQUALS_FLAGS | PLAIN_FLAGS)
        cases = [[flag, "--timeout=60000", "a.test"] for flag in flags]
        alone = [[flag] for flag in flags]
        equals = [[f"{flag}=1", "a.test"] for flag in flags]
        results = self.shell(*cases, *alone, *equals)
        for at, flag in enumerate(flags):
            words, (status, given) = cases[at], results[at]
            with self.subTest(flag=flag):
                if flag in FLAGS or flag == "--timeout":
                    self.assertEqual(status, 2)
                    with self.assertRaises(ValueError):
                        command_timeout(words)
                elif flag in VALUE_FLAGS:
                    self.assertEqual((status, given), (0, words))
                    self.assertEqual(command_timeout(words), 5_000)
                    self.assertEqual(results[len(flags) + at][0], 2)
                    with self.assertRaises(ValueError):
                        command_timeout([flag])
                else:
                    self.assertEqual((status, given), (0, [flag, "a.test", "--timeout=60000"]))
                    self.assertEqual(command_timeout(words), 60_000)
                    if flag in PLAIN_FLAGS:
                        self.assertEqual(results[2 * len(flags) + at][0], 2)
                        with self.assertRaises(ValueError):
                            command_timeout(equals[at])
                    else:
                        self.assertEqual(results[2 * len(flags) + at], (0, equals[at]))
                        self.assertEqual(command_timeout(equals[at]), 5_000)
        self.assertGreater(len(flags), 100)

    def test_the_script_refuses_what_bun_test_does_not_read(self):
        refused = (["--no-such-flag", "a.test"], ["-ut", "a.test"], ["-tname"], ["-F", "x"], ["--filter", "x"],
                   ["--silent"], ["-="], ["--=x"])
        for words, (status, _) in zip(refused, self.shell(*refused)):
            with self.subTest(words=words):
                self.assertEqual(status, 2)
                with self.assertRaises(ValueError):
                    command_timeout(words)
        self.assertEqual(self.shell(["-", "--timeout=7000", "a.test"]), [(0, ["-", "a.test", "--timeout=7000"])])
        self.assertEqual(command_timeout(["-", "--timeout=7000", "a.test"]), 7_000)

    def test_a_timeout_word_that_a_flag_takes_reaches_bun_as_its_value(self):
        """The script, run by itself as a CI step runs it, gives Bun `--conditions --timeout=60000
        --conditions ./a.test.ts` as it is: Bun runs every test file of its directory with no
        --timeout, as both readers say."""
        words = ["--conditions", "--timeout=60000", "--conditions", "./a.test.ts"]
        done = subprocess.run(["bash", str(self.SCRIPT), *words], capture_output=True, check=True)
        self.assertEqual(done.stdout.split(b"\0")[:-1], [word.encode() for word in words])
        self.assertEqual(command_timeout(words), 5_000)

    def test_a_flag_that_takes_a_value_only_after_equals_leaves_the_next_word_a_timeout(self):
        """Bun 1.4.4 takes the value of --bail, --changed, --inspect and --parallel only after `=`
        (probed: `bun test FLAG --timeout=9000 a.test` runs a 6.5 s test to a pass, as
        `bun test --timeout=9000 a.test` does), so both readers keep the word after one of them as
        the timeout. The flags are named here, not read from the tables, so a flag moved to
        VALUE_FLAGS and the script's value list fails this test."""
        cases = [[flag, "--timeout=9000", "a.test"] for flag in ("--bail", "--changed", "--inspect", "--parallel")]
        for words, result in zip(cases, self.shell(*cases)):
            with self.subTest(words=words):
                self.assertEqual(command_timeout(words), 9_000)
                self.assertEqual(result, (0, [words[0], "a.test", "--timeout=9000"]))


class BunFlagTableTest(TestCase):
    """The flag tables of casecap.bun_timeouts hold each flag of the pinned Bun's `bun test --help`
    and `bun run --help`, but those of RUN_ONLY, and no other."""

    # `bun run --help` flags that Bun 1.4.4's `bun test` does not read (probed): it refuses -F and -b,
    # and passes over the others with no value, so the readers refuse each one as they refuse any
    # flag of no table.
    RUN_ONLY = frozenset(("--silent", "--elide-lines", "-F", "--filter", "-b", "--bun", "--shell", "--workspaces",
                          "--sequential", "--no-exit-on-error"))

    def help(self, command):
        """{spelling: whether the help shows `=<val>` after it} of `bun <command> --help`."""
        bun = os.environ.get("BUN_BINARY") or shutil.which("bun")
        if not bun:
            if os.environ.get("TEST_SRCDIR"):
                self.fail("no bun on PATH: the test target names the pinned Bun as a tool")
            self.skipTest("no bun on PATH or in BUN_BINARY to read the flags of")
        pinned = (Path(__file__).resolve().parents[2] / ".bun-version").read_text().strip()
        version = subprocess.run([bun, "--version"], capture_output=True, text=True, check=True).stdout.strip()
        self.assertEqual(version, pinned, f"{bun} is not the pinned Bun")
        text = subprocess.run([bun, command, "--help"], capture_output=True, text=True, check=True).stdout
        rows = {}
        for line in text.splitlines():
            if line.startswith("  ") and line.strip().startswith("-"):
                head = re.split(r"\s{2,}", line.strip())[0]
                for spelling in head.removesuffix("=<val>").split(","):
                    rows[spelling.strip()] = head.endswith("=<val>")
        return rows

    def test_the_tables_are_the_flags_of_the_pinned_bun(self):
        # `bun test --help` last: its own --parallel takes a value, `bun run`'s takes none.
        rows = {**self.help("run"), **self.help("test")}
        self.assertGreater(len(rows), 100)
        self.assertLessEqual(self.RUN_ONLY, rows.keys())
        valued = {spelling for spelling, value in rows.items() if value} - self.RUN_ONLY
        plain = {spelling for spelling, value in rows.items() if not value} - self.RUN_ONLY
        self.assertEqual(VALUE_FLAGS & EQUALS_FLAGS, set())
        self.assertEqual(VALUE_FLAGS | EQUALS_FLAGS, valued)
        self.assertEqual(PLAIN_FLAGS, plain)
        self.assertLessEqual(FLAGS - {"--"}, VALUE_FLAGS | EQUALS_FLAGS | PLAIN_FLAGS)
        self.assertLessEqual(UNREAD_FLAGS | PRELOAD_FLAGS, VALUE_FLAGS | EQUALS_FLAGS | PLAIN_FLAGS)


if __name__ == "__main__":
    main()
