"""Small controls for the Bun syntax and comparison checks; no test bodies are run."""

import contextlib
import hashlib
import io
import json
import os
import struct
import subprocess
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest import TestCase, main, mock

from bazel_patterns import RuleGraph
from casecap import bun_timeouts
from casecap.ast_server_test_helper import AstServers, serve_ast_answers
from casecap.bun_timeouts import (
    apply_bootstrap_bounds,
    check,
    command_timeout,
    compare_sources,
    config_values,
    files_run,
    graph_commands,
    inherited_default,
    literal_rows,
    parse_sources,
    preload_paths,
    registration_scope,
    stale_source_rows,
    syntax_inputs,
)
from casecap.bun_timeouts import ast_answers as ast_answers_alone
from casecap.capture_bun_registrations import GitRevisions
from casecap.git_fixture_test_helper import Repository, working_files


def setUpModule():
    serve_ast_answers("casecap.bun_timeouts", "bun-timeout-ast.cjs")


def commit_fixture(directories):
    """Make the files of the working tree below `directories` the comparison base, as `git init`, `git add` and
    `git commit` do, with no git process (git_fixture_test_helper): a commit at a detached HEAD, and an index that
    holds the same files. Return the repository, the commit and its files."""
    repository = Repository(".")
    files = repository.stage(".", directories)
    commit = repository.commit(files)
    repository.detach_head(commit)
    return repository, commit, files


def changed_paths(files, base):
    """The paths where the files of `files` and `base` differ, as `git diff --name-only` lists them."""
    return sorted(path for path in files.keys() | base.keys() if files.get(path) != base.get(path))


def no_other_reader():
    """A block in which bun_timeouts starts no GitRevisions of its own, so that a check given a reader reads every
    revision through it."""
    return mock.patch("casecap.bun_timeouts.GitRevisions",
                      side_effect=AssertionError("the check started a git reader of its own"))


def index_paths():
    """The paths that .git/index holds, as stage() writes it: index-format version 2 with no extension."""
    data = Path(".git/index").read_bytes()
    paths, offset = [], 12
    for _ in range(struct.unpack(">I", data[8:12])[0]):
        end = data.index(b"\0", offset + 62)
        paths.append(os.fsdecode(data[offset + 62:end]))
        # 62 bytes of stat data, id and flags, the name, and 1 to 8 NUL bytes to a multiple of 8.
        offset += (end - offset + 8) // 8 * 8
    return paths


@contextlib.contextmanager
def modelled_worktree(test, revisions):
    """A block in which the check reads the working tree's changes against its base from the index, the working
    tree and the base's listing through `revisions`, with no process: what worktree_files reads with one `git diff`
    for each check, which took up to a second to start on a loaded machine. A path differs when its mode or blob id
    differs or one side lacks it, and the head's files are the index's paths that the working tree holds. The first
    check of the block compares this with worktree_files, so that a difference fails; WorkingTreeParityTest
    compares worktree_files with git."""
    real, compared = bun_timeouts.worktree_files, []

    def model(base, old_files):
        listing, files = revisions.listing(base), working_files(".")
        head = {path: (files[path][0], hashlib.sha1(b"blob %d\0%s" % (len(files[path][1]), files[path][1])).hexdigest())
                for path in index_paths() if path in files}
        test.assertEqual(old_files, set(listing))
        result = {path for path in head.keys() | listing.keys() if head.get(path) != listing.get(path)}, set(head)
        if not compared:
            compared.append(base)
            test.assertEqual(real(base, old_files), result)
        return result

    with mock.patch("casecap.bun_timeouts.worktree_files", side_effect=model):
        yield
    test.assertEqual(len(compared), 1, "no check read the working tree")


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

    def test_the_ast_server_answers_as_the_script_run_alone(self):
        """Every other batch of this module goes to the server that setUpModule starts. This control runs
        the script alone as well and fails when the two answers differ."""
        self.assertIsInstance(bun_timeouts.ast_answers, AstServers)
        compiler = (
            Path(os.environ["TEST_SRCDIR"], os.environ["BUN_TIMEOUT_TYPESCRIPT_RUNFILE"])
            if "BUN_TIMEOUT_TYPESCRIPT_RUNFILE" in os.environ
            else Path(os.environ["BUN_TIMEOUT_TYPESCRIPT"])
        )
        file = "pkg/entry.test.ts"
        text = ('import { beforeAll, describe, setDefaultTimeout, test } from "bun:test";\n'
                'setDefaultTimeout(20_000);\nbeforeAll(setup, 20_000);\n'
                'describe("scope", () => {\n  test("row", async () => {}, 5_000);\n});\n')
        batches = (
            {"base": [file, text], "head": [file, text.replace("5_000", "4_999")]},
            {"other": ["pkg/other.test.ts", 'import { test } from "bun:test";\ntest("solo", () => {}, 1_000);\n']},
        )
        for index, batch in enumerate(batches):
            with self.subTest(batch=index):
                alone = ast_answers_alone(compiler, batch)
                self.assertEqual(alone.keys(), batch.keys())
                self.assertTrue(all(answer["calls"] for answer in alone.values()))
                self.assertEqual(bun_timeouts.ast_answers(compiler, batch), alone)
        with self.assertRaises(subprocess.CalledProcessError):
            bun_timeouts.ast_answers(compiler, {"broken": 1})
        self.assertEqual(bun_timeouts.ast_answers(compiler, batches[0]), ast_answers_alone(compiler, batches[0]))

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
            with no_other_reader():
                check(candidate, base, previous, problems, revisions=revisions)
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
            GitRevisions() as revisions,
            modelled_worktree(self, revisions),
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
            repository, base_commit, base_files = commit_fixture(("bazel", "test"))
            literal_enable = Path("test/enable-literal-clock.txt")
            literal_enable.touch()
            staged = repository.stage(".", ("bazel", "test"))
            literal_graph = command_graph([*args, "--preload=./literal-clock.ts"])
            self.assertNotEqual(literal_graph.values(target, "args"), old_graph.values(target, "args"))
            self.assertEqual(changed_paths(staged, base_files), [literal_enable.as_posix()])
            with self.subTest(case="constant-true literal preload"):
                self.assertIn(
                    f"{target}: inherited Bun default rose from 5000 to 55000 ms",
                    findings(literal_graph, old_graph),
                )
            literal_enable.unlink()

            enable = "test/enable-clock.txt"
            Path(enable).touch()
            staged = repository.stage(".", ("bazel", "test"))

            self.assertNotEqual(graph.values(target, "args"), old_graph.values(target, "args"))
            self.assertEqual(changed_paths(staged, base_files), [enable])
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

            # The files staged above become the commit at HEAD, as `git commit` commits the index.
            repository.detach_head(repository.commit(staged, base_commit))
            Path(path).write_text(files[path])
            with self.subTest(case="local run without a comparison graph"):
                self.assertEqual(changed_paths(repository.stage(".", ("bazel", "test")), staged), [])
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
            with contextlib.redirect_stdout(io.StringIO()), no_other_reader():
                check(head, "HEAD", base, problems, revisions=revisions)
            return problems

        def refused(file, before):
            return [f'test/{file}.test.ts:2: Bun row ["a row",1]: timeout rose from {before} to 55000 ms or is not listed']

        with (
            TemporaryDirectory(dir=os.environ.get("TEST_TMPDIR")) as directory,
            contextlib.chdir(directory),
            mock.patch.dict(os.environ, {"GITHUB_ACTIONS": "false"}),
            GitRevisions() as revisions,
            modelled_worktree(self, revisions),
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
            repository, _, _ = commit_fixture(("bazel", "test"))
            Path("test/BUILD.bazel").write_text("# a changed target\n")
            Path("test/new.test.ts").write_text(row)
            repository.stage(".", ("bazel", "test"))
            for case, base, head, expected in (
                ("a target of the base gave the row this limit",
                 graph(first=("old", 55_000)), graph(first=("old", 55_000), second=("old", 55_000)), []),
                ("the highest limit of the base counts",
                 graph(first=("old", 20_000), other=("old", 55_000)),
                 graph(first=("old", 20_000), other=("old", 55_000), second=("old", 55_000)), []),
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

    def test_the_working_tree_changes_pair_each_status_with_its_path(self):
        """worktree_files reads `git diff --name-status -z`: a status and then its path. A path marked D is one the
        working tree no longer has, and output that ends on a status is refused by name."""
        with mock.patch("casecap.bun_timeouts.subprocess.check_output",
                        return_value="M\0kept.ts\0D\0gone.ts\0A\0added.ts\0T\0typed.ts\0"):
            self.assertEqual(bun_timeouts.worktree_files("HEAD", {"kept.ts", "gone.ts", "typed.ts", "same.ts"}), (
                {"kept.ts", "gone.ts", "added.ts", "typed.ts"}, {"kept.ts", "added.ts", "typed.ts", "same.ts"}))
        with mock.patch("casecap.bun_timeouts.subprocess.check_output", return_value="M\0kept.ts\0D\0"), \
                self.assertRaisesRegex(ValueError, "gave a status without a path"):
            bun_timeouts.worktree_files("HEAD", set())

    def test_the_modelled_working_tree_is_what_git_diff_gives(self):
        """modelled_worktree, which the checks of the git tests read their working tree through, gives what
        worktree_files reads with `git diff` for a changed file, a changed mode, a new file, a link, a file that only
        the base has, and a file that the index holds and the working tree does not."""
        with (TemporaryDirectory(dir=os.environ.get("TEST_TMPDIR")) as directory, contextlib.chdir(directory),
              GitRevisions() as revisions):
            for name, text in {"src/same.ts": "same\n", "src/changed.ts": "one\n", "src/run.sh": "#!/bin/sh\n",
                               "src/gone.ts": "gone\n", "src/unstaged.ts": "base\n"}.items():
                Path(name).parent.mkdir(parents=True, exist_ok=True)
                Path(name).write_text(text)
            Path("src/link").symlink_to("same.ts")
            repository, _, _ = commit_fixture(("src",))
            Path("src/gone.ts").unlink()
            Path("src/new.ts").write_text("new\n")
            repository.stage(".", ("src",))
            Path("src/unstaged.ts").unlink()
            Path("src/changed.ts").write_text("two\n")
            Path("src/run.sh").chmod(0o755)
            with modelled_worktree(self, revisions):
                changed, head_files = bun_timeouts.worktree_files("HEAD", revisions.tracked("HEAD"))
        self.assertEqual(changed, {"src/changed.ts", "src/run.sh", "src/new.ts", "src/gone.ts", "src/unstaged.ts"})
        self.assertEqual(head_files, {"src/same.ts", "src/changed.ts", "src/run.sh", "src/new.ts", "src/link"})

    def test_a_source_candidate_is_a_regular_file_of_the_working_tree(self):
        """source_candidates reads the files that `git grep` reads: it passes over a path that the working tree
        holds as a directory (a submodule) or as a link, or does not hold."""
        with TemporaryDirectory(dir=os.environ.get("TEST_TMPDIR")) as directory, contextlib.chdir(directory):
            Path("module.ts").mkdir()
            Path("file.ts").write_text('import { test } from "bun:test";\n')
            Path("link.ts").symlink_to("file.ts")
            self.assertEqual(bun_timeouts.source_candidates({"module.ts", "file.ts", "link.ts", "absent.ts"}),
                             {"file.ts"})

    def test_the_checker_at_the_base_ends_the_bootstrap(self):
        """bootstrap_bounds gives the seed's bounds until the base holds the checker: its file, or a directory at
        its path, which `git ls-tree <base> -- <path>` lists as well."""
        self.assertNotEqual(bun_timeouts.bootstrap_bounds({"bazel/casecap/bun_timeouts.py.orig", "other.py"}), {})
        for files in ({"bazel/casecap/bun_timeouts.py"}, {"bazel/casecap/bun_timeouts.py/inner.py"}):
            with self.subTest(files=files):
                self.assertEqual(bun_timeouts.bootstrap_bounds(files), {})

    def test_registration_scan_scope(self):
        changed = {"web/list.test.ts", "docs/notes.md"}
        self.assertIsNone(registration_scope(changed, introduced=False))
        self.assertEqual(registration_scope(changed, introduced=True), {"web/list.test.ts"})
        self.assertEqual(registration_scope({"docs/notes.md"}, introduced=True), set())
        for launch in ("web/BUILD.bazel", "web/run.bzl", "web/bunfig.toml", "web/package.json", "bun.lock", "bazel/test-case-exceptions.tsv"):
            with self.subTest(launch=launch):
                self.assertIsNone(registration_scope({*changed, launch}, introduced=True))

    def test_source_ratchet_rejects_swap_hook_raise_and_launch_raise(self):
        compiler = (
            Path(os.environ["TEST_SRCDIR"], os.environ["BUN_TIMEOUT_TYPESCRIPT_RUNFILE"])
            if "BUN_TIMEOUT_TYPESCRIPT_RUNFILE" in os.environ
            else Path(os.environ["BUN_TIMEOUT_TYPESCRIPT"])
        ).resolve()
        source = Path("pkg/cases.test.ts")
        original = ('import {beforeEach, test} from "bun:test";\n'
                    'beforeEach(() => {}, 5000);\n'
                    'test("fast", () => {}, 8000);\n'
                    'test("slow", () => {}, 20000);\n')

        def graph(limit):
            return RuleGraph([json.dumps({"type": "RULE", "rule": {
                "name": "//pkg:test", "ruleClass": "sh_test", "ruleInput": ["//pkg:cases.test.ts"],
                "attribute": [{"name": "args", "stringListValue": [
                    "$(rlocationpath @bun//:bun)", "members", "pkg", "--junit", "--",
                    "bun", "test", f"--timeout={limit}", "./cases.test.ts",
                ]}],
            }})])

        with (TemporaryDirectory(dir=os.environ.get("TEST_TMPDIR")) as directory, contextlib.chdir(directory),
              GitRevisions() as revisions, modelled_worktree(self, revisions)):
            local_compiler = Path("node_modules/typescript/lib/typescript.js")
            local_compiler.parent.mkdir(parents=True)
            local_compiler.symlink_to(compiler)
            for path, contents in (("bazel/casecap/bun_timeouts.py", ""), ("bazel/test-case-exceptions.tsv", ""),
                                   ("pkg/BUILD.bazel", 'bun_test(name="test", srcs=["cases.test.ts"])\n'),
                                   (source, original)):
                path = Path(path)
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text(contents)
            commit_fixture(("bazel", "pkg"))
            base = graph(5000)
            swap = original.replace('"fast", () => {}, 8000', '"fast", () => {}, 20000')
            swap = swap.replace('"slow", () => {}, 20000', '"slow", () => {}, 8000')
            for name, head, launch, expected in (
                ("clean", original, base, []),
                ("case swap", swap, base, ["Bun row", "timeout rose from 8000 to 20000 ms"]),
                ("hook raise", original.replace("beforeEach(() => {}, 5000)", "beforeEach(() => {}, 20000)"),
                 base, ["Bun hook", "timeout rose from 5000 to 20000 ms"]),
                ("launch raise", original, graph(20000), ["--timeout rose from 5000 to 20000 ms"]),
            ):
                with self.subTest(change=name), mock.patch.dict(os.environ, {"GITHUB_ACTIONS": "false"}):
                    source.write_text(head)
                    problems = []
                    with no_other_reader():
                        check(launch, "HEAD", base, problems, revisions=revisions)
                    self.assertEqual(bool(problems), bool(expected), problems)
                    for diagnostic in expected:
                        self.assertIn(diagnostic, "\n".join(problems))

    def test_a_newly_visible_row_keeps_the_budget_its_base_receipts_register(self):
        """A case the base registered through a helper this scan cannot read, and the head registers
        directly, is no rise up to the lowest budget at which the base receipts register that case."""
        file, target = "pkg/store.test.ts", "//pkg:test"
        compiler = (
            Path(os.environ["TEST_SRCDIR"], os.environ["BUN_TIMEOUT_TYPESCRIPT_RUNFILE"])
            if "BUN_TIMEOUT_TYPESCRIPT_RUNFILE" in os.environ
            else Path(os.environ["BUN_TIMEOUT_TYPESCRIPT"])
        )
        imports = 'import { describe, test } from "bun:test";\nimport { storeTest } from "./store";\n'
        hidden = imports + 'storeTest("reads", async () => {});\n'
        nested = imports + 'describe("store", () => { storeTest("reads", async () => {}); });\n'

        def visible(budget, title="reads"):
            return imports + f'test("{title}", async () => {{}}, {budget});\n'

        case = (target, file, "reads")
        cases = (
            ("(a) the base receipts register the same budget", hidden, visible(30000), {case: 30000}, None),
            ("(a) the base receipts register a higher budget", hidden, visible(30000), {case: 45000}, None),
            ("(b) the base receipts register a lower budget", hidden, visible(30000), {case: 20000}, (20000, 30000)),
            ("(c) no base receipts", hidden, visible(30000), None, (5000, 30000)),
            ("(c) base receipts without the case", hidden, visible(30000), {}, (5000, 30000)),
            ("(c) the case only in the receipts of another target", hidden, visible(30000),
             {("//pkg:other", file, "reads"): 30000}, (5000, 30000)),
            ("(d) a rename that changes the title path", hidden, visible(30000, "reads twice"), {case: 30000},
             (5000, 30000)),
            ("a receipt below the target default leaves the default", hidden, visible(5000), {case: 1000}, None),
            ("a case above the maximum at its base budget", hidden, visible(90000), {case: 90000}, None),
            ("a row the base already showed", visible(8000), visible(30000), {case: 30000}, (8000, 30000)),
            ("a describe in the title path", nested,
             imports + 'describe("store", () => { test("reads", async () => {}, 30000); });\n',
             {(target, file, "store", "reads"): 30000}, None),
            ("a receipt without the describe", nested,
             imports + 'describe("store", () => { test("reads", async () => {}, 30000); });\n',
             {case: 30000}, (5000, 30000)),
            ("a computed title", imports + "function wrap(reads: string) { storeTest(reads, async () => {}); }\n",
             imports + "function wrap(reads: string) { test(reads, async () => {}, 30000); }\n",
             {case: 30000}, (5000, 30000)),
            ("a table row", hidden, imports + 'test.each([1])("reads", async () => {}, 30000);\n', {case: 30000},
             (5000, 30000)),
        )
        for name, base, head, budgets, rise in cases:
            with self.subTest(case=name):
                parsed = parse_sources({"base": [file, base], "head": [file, head]}, compiler)
                problems = list(parsed["head"]["problems"])
                compare_sources(file, parsed["base"]["calls"], parsed["head"]["calls"], [(target, 5000, 5000)], {},
                                problems, base_budgets=budgets)
                if rise is None:
                    self.assertEqual(problems, [])
                else:
                    self.assertEqual(len(problems), 1, problems)
                    self.assertIn(f"timeout rose from {rise[0]} to {rise[1]} ms", problems[0])

    def test_source_ratchet_reads_the_base_receipts_of_the_workflow_artifact(self):
        compiler = (
            Path(os.environ["TEST_SRCDIR"], os.environ["BUN_TIMEOUT_TYPESCRIPT_RUNFILE"])
            if "BUN_TIMEOUT_TYPESCRIPT_RUNFILE" in os.environ
            else Path(os.environ["BUN_TIMEOUT_TYPESCRIPT"])
        ).resolve()
        source, target = "pkg/store.test.ts", "//pkg:test"
        imports = 'import { test } from "bun:test";\nimport { storeTest } from "./store";\n'
        recorder = {"bazel/bun/registration-mode.sh": "#!/usr/bin/env bash\n", "bazel/bun/registrations.ts": "export {};\n"}
        graph = RuleGraph([json.dumps({"type": "RULE", "rule": {
            "name": target, "ruleClass": "sh_test", "ruleInput": ["//pkg:store.test.ts"],
            "attribute": [{"name": "args", "stringListValue": [
                "$(rlocationpath @bun//:bun)", "members", "pkg", "--junit", "--",
                "bun", "test", "--timeout=5000", "./store.test.ts",
            ]}],
        }})])
        with (TemporaryDirectory(dir=os.environ.get("TEST_TMPDIR")) as directory,
              TemporaryDirectory(dir=os.environ.get("TEST_TMPDIR")) as artifacts, contextlib.chdir(directory),
              GitRevisions() as revisions, modelled_worktree(self, revisions)):
            local_compiler = Path("node_modules/typescript/lib/typescript.js")
            local_compiler.parent.mkdir(parents=True)
            local_compiler.symlink_to(compiler)
            for path, contents in (("bazel/casecap/bun_timeouts.py", ""), ("bazel/test-case-exceptions.tsv", ""),
                                   ("pkg/BUILD.bazel", 'bun_test(name="test", srcs=["store.test.ts"])\n'),
                                   ("pkg/store.ts", 'import { test } from "bun:test";\nexport function storeTest('
                                                    "title: string, body: () => Promise<void>) "
                                                    "{ test(title, body, 30000); }\n"),
                                   (source, imports + 'storeTest("reads", async () => {});\n'), *recorder.items()):
                Path(path).parent.mkdir(parents=True, exist_ok=True)
                Path(path).write_text(contents)
            repository, commit, _ = commit_fixture(("bazel", "pkg"))
            tree = repository.trees[commit]
            digest = hashlib.sha256(b"\0".join(text.encode() for text in recorder.values())).hexdigest()

            def artifact(name, *, snapshot=tree, recorder_digest=digest, budget=30000):
                root = Path(artifacts, name)
                (root / "base").mkdir(parents=True)
                row = {"entry": source, "kind": "row", "name": "reads", "suite": [], "occurrence": 1,
                       "site": ["pkg/store.ts", 3, 72], "caller": [source, 3, 1], "operand": budget,
                       "default": 5000, "timeout": budget, "preload": False}
                blob = json.dumps({"format": 2, "target": target, "bun": "1.4.4", "directory": "pkg",
                                   "arguments": ["./store.test.ts"], "entries": [source], "scopes": [],
                                   "rows": [row], "defaults": [{"entry": source, "worker": False, "setters": []}]})
                relative = f"base/{hashlib.sha256(target.encode()).hexdigest()}.json"
                (root / relative).write_text(blob)
                (root / "manifest.json").write_text(json.dumps({"format": 2, "head": {}, "base": {
                    "snapshot": snapshot, "side": "base", "invocation": "1", "discovery_invocation": "2",
                    "recorder_digest": recorder_digest, "targets": {target: {
                        "file": relative, "digest": hashlib.sha256(blob.encode()).hexdigest()}}}}))
                return str(root)

            Path(source).write_text(imports + 'test("reads", async () => {}, 30000);\n')
            unread = "did not read the base receipts"
            for name, receipts, rise, line in (
                ("no artifact", None, 5000, None),
                ("the base receipts", artifact("clean"), None, "the base receipts register 1 cases"),
                ("a lower base budget", artifact("lower", budget=20000), 20000, "the base receipts register 1 cases"),
                ("the receipts of another tree", artifact("tree", snapshot="0" * 40), 5000, unread),
                ("another recorder", artifact("recorder", recorder_digest="0" * 64), 5000, unread),
                ("a missing artifact", str(Path(artifacts, "missing")), 5000, unread),
            ):
                with self.subTest(change=name), mock.patch.dict(os.environ, {"GITHUB_ACTIONS": "false"}):
                    os.environ.pop("LEGION_BUN_RECEIPTS", None)
                    if receipts is not None:
                        os.environ["LEGION_BUN_RECEIPTS"] = receipts
                    problems, output = [], io.StringIO()
                    with contextlib.redirect_stdout(output), no_other_reader():
                        check(graph, "HEAD", graph, problems, revisions=revisions)
                    if rise is None:
                        self.assertEqual(problems, [])
                    else:
                        self.assertEqual(len(problems), 1, problems)
                        self.assertIn(f"timeout rose from {rise} to 30000 ms", problems[0])
                    if line is None:
                        self.assertNotIn("base receipts", output.getvalue())
                    else:
                        self.assertIn(f"Bun timeout ratchet: {line}", output.getvalue())
            # Before the base holds the exceptions list, the check reads the table bootstrap's audited inputs at
            # the base through the reader it is given; this base has none of them.
            changed = Path(source).read_text()
            Path("bazel/test-case-exceptions.tsv").unlink()
            Path(source).write_text(imports + 'storeTest("reads", async () => {});\n')
            commit_fixture(("bazel", "pkg"))
            Path(source).write_text(changed)
            problems = []
            with (mock.patch.dict(os.environ, {"GITHUB_ACTIONS": "false"}), contextlib.redirect_stdout(io.StringIO()),
                  no_other_reader()):
                os.environ.pop("LEGION_BUN_RECEIPTS", None)
                check(graph, "HEAD", graph, problems, revisions=revisions)
            self.assertEqual(problems, ["HEAD:.bun-version: missing"])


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
               "pkg/tsconfig.json", "pkg/check.sh", "other/d.test.ts"}
    MANIFEST = json.dumps({"scripts": {"test": "bun test --path-ignore-patterns=e2e/**", "lint": "biome check ."}})
    CAPPED = ("bun-runner", "bun-case-cap")

    def graph(self, command, data, tags=CAPPED, service=False):
        args = [BUN, "members", "pkg", "--junit", "--", *command]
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


if __name__ == "__main__":
    main()
