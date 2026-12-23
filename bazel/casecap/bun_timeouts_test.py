"""Small controls for the Bun syntax and comparison checks; no test bodies are run."""

import os
from pathlib import Path
from unittest import TestCase, main

from bun_timeouts import command_timeout, compare_sources, config_values, parse_sources


class BunTimeoutTest(TestCase):
    def compare(self, base, head):
        file = "test/control.test.ts"
        compiler = (
            Path(os.environ["TEST_SRCDIR"], os.environ["BUN_TIMEOUT_TYPESCRIPT_RUNFILE"])
            if "BUN_TIMEOUT_TYPESCRIPT_RUNFILE" in os.environ
            else Path(os.environ["BUN_TIMEOUT_TYPESCRIPT"])
        )
        parsed = parse_sources({"base": [file, base], "head": [file, head]}, compiler)
        problems = parsed["head"]["problems"]
        compare_sources(file, parsed["base"]["calls"], parsed["head"]["calls"], [("//test:control", 120_000, 60_000)], {}, problems)
        return problems

    def test_cli_literal_and_toml_types(self):
        self.assertEqual(command_timeout(["--timeout", "20000"]), 20_000)
        for args in (["--timeout=61000"], ["--timeout=$WAIT"], ["--rerun-each", "2"], ["--retry=1"]):
            with self.assertRaises(ValueError):
                command_timeout(args)
        with self.assertRaisesRegex(ValueError, "integer literal"):
            dict(config_values({"bunfig.toml": '[test]\ntimeout="20000"'}))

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

    def test_unrelated_shadowed_function_is_not_a_test(self):
        imports = 'import {test as row} from "bun:test";'
        source = imports + "function f(row: Function) { row('unrelated', () => {}, external()); }"
        self.assertEqual(self.compare(imports, source), [])


if __name__ == "__main__":
    main()
