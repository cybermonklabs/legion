"""The Bun timeout ratchet's move rule in a real Git repository; no test bodies are run."""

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
from casecap.bun_timeouts import applies, check, parse_sources, worktree_files
from casecap.capture_bun_registrations import GitRevisions
from casecap.git_fixture_test_helper import REGULAR, Repository


class BunTimeoutMoveTest(TestCase):
    def test_a_declaration_moved_from_a_deleted_file_keeps_its_limit(self):
        compiler = (
            Path(os.environ["TEST_SRCDIR"], os.environ["BUN_TIMEOUT_TYPESCRIPT_RUNFILE"])
            if "BUN_TIMEOUT_TYPESCRIPT_RUNFILE" in os.environ
            else Path(os.environ["BUN_TIMEOUT_TYPESCRIPT"])
        ).resolve()

        def graph(files, timeout, twice=()):
            args = ["$(rlocationpath @bun//:bun)", "members", "test", "--junit", "--", "bun", "test"]
            args += [f"--timeout={timeout}"] if timeout else []
            rules = [(file.split(".")[0], file) for file in files]
            rules += [(f"{file.split('.')[0]}_again", file) for file in twice]
            return RuleGraph([json.dumps({"type": "RULE", "rule": {
                "name": f"//test:{name}", "ruleClass": "sh_test",
                "ruleInput": [f"//test:{file}", "//test:.keep"],
                "attribute": [{"name": "args", "stringListValue": args}],
            }}) for name, file in rules])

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
        jest = 'import {jest, test} from "bun:test";\nconst setTimeout = "setTimeout" as const;\n'
        jest_default = jest + "jest[setTimeout](5_000);\n" + row("existing")
        jest_call_key = (
            'import {jest, test} from "bun:test";\n'
            'function pick() { return "setTimeout" as const }\n'
            'const setTimeout = pick();\njest[setTimeout](5_000);\n'
            'test("existing", async () => { await Bun.sleep(5500) });\n'
        )
        spec = 'import {test as spec} from "bun:test";\n'
        slow_row = '("two", async () => { await Bun.sleep(5500) }, 5_000);\n'
        inline_if = spec + "spec.serial.if(true)" + slow_row
        parenthesized_each = (
            header + '(test.serial.each([(setDefaultTimeout(5_000), 1)]))("two", () => {});\n'
        )
        namespace_row = 'import * as bun from "bun:test";\nconst test = "test" as const;\nbun[test]("two", () => {}, 5_000);\n'
        describe_table = (
            'import {beforeEach, describe, setDefaultTimeout, test} from "bun:test";\n'
            'setDefaultTimeout(60_000);\nbeforeEach(() => {});\n'
        )
        other = {"other.test.ts": 'import {test} from "bun:test";\n' + row("other")}
        each = 'test.each([1])("nested %s", () => {});\n'
        each_reset = each.replace("[1]", "[(setDefaultTimeout(5_000), 1)]")
        slow_body = "async () => { await Bun.sleep(5500) }"
        held = 'import {setDefaultTimeout, test as spec} from "bun:test";\nsetDefaultTimeout(60_000);\n'
        reset = "setDefaultTimeout(5_000);\n"
        namespace = (
            'import * as bun from "bun:test";\nfunction pick() { return "test" as const }\n'
            "const test = pick();\nbun.setDefaultTimeout(60_000);\n"
        )
        def handed(file, line, *factories):
            return [f"test/{file}:{line}: call {factory} where it is made: this scan cannot follow it further"
                    for factory in factories]

        def unread(file, line):
            return f"test/{file}:{line}: computed Bun test method is not allowed"

        made = "const register = spec.serial.if(true);\n"
        call = f'("two", {slow_body});\n'
        indirect = {
            "object.test.ts": "const suite = {register: spec.serial.if(true)};\nsuite.register" + call,
            "array.test.ts": "const suite = [spec.serial.if(true)];\nsuite[0]" + call,
            "made.test.ts": "const make = () => spec.serial.if(true);\nmake()" + call,
            "passed.test.ts": f"const run = (register) => register{call[:-2]};\nrun(spec.serial.if(true));\n",
            "ternary.test.ts": "const register = globalThis.flag ? spec.serial.if(true) : spec.concurrent.if(true);\nregister" + call,
            "shorthand.test.ts": made + "const suite = {register};\nsuite.register" + call,
            "exported.test.ts": made + 'export {register};\nawait import("./registers-two");\n',
            "hoisted.test.ts": "function define() {\n  const run = register;\n  run" + call + "}\n" + made + "define();\n",
        }
        computed = {
            "jestkey.test.ts": (
                'import {jest, test} from "bun:test";\n'
                'function pick() { return "setTimeout" as const }\n'
                "const setTimeout = pick();\nconst delay = 5_000;\njest[setTimeout](delay);\n"
                f'test("existing", {slow_body});\n'
            ),
            "nskey.test.ts": namespace + "const delay = 5_000;\n" + f'bun[test]("two", {slow_body}, delay);\n',
        }
        deferred = held + 'spec.each([{fn: () => setDefaultTimeout(5_000)}])("case", () => {});\n'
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
            ("a row moved into a file that two targets run", old, split, {"twice": {"b.test.ts"}}, [
                rose("b.test.ts", 2, "default", default, 5000, 60000),
                rose("b.test.ts", 3, "hook", hook, 5000, 60000),
                rose("b.test.ts", 4, "row", two, 5000, 60000),
            ]),
            ("a new file whose only row is a cast", old, {
                "a.test.ts": source("60_000", row("one"), row("two")),
                "b.test.ts": source("60_000") + '(test as typeof test)("fresh", () => {});\n',
            }, {}, [
                rose("b.test.ts", 2, "default", default, 5000, 60000),
                rose("b.test.ts", 3, "hook", hook, 5000, 60000),
                rose("b.test.ts", 4, "row", '["fresh",1]', 5000, 60000),
            ]),
            ("a reset inside an each table, dropped in the move", {"old.test.ts": source(
                "60_000", 'test.each([(setDefaultTimeout(5_000), 1)])("nested %s", () => {});\n', row("existing"),
            )}, {
                "one.test.ts": source("60_000", row("existing")),
                "two.test.ts": source("60_000") + 'test.each([1])("nested %s", () => {});\n',
            }, {}, [
                rose("one.test.ts", 3, "hook", hook, 5000, 60000),
                rose("one.test.ts", 4, "row", '["existing",1]', 5000, 60000),
                rose("two.test.ts", 2, "default", default, 5000, 60000),
                rose("two.test.ts", 3, "hook", hook, 5000, 60000),
                rose("two.test.ts", 4, "row", '["nested %s","each",1]', 5000, 60000),
            ]),
            ("a head file TypeScript cannot read", old, {
                "a.test.ts": source("60_000", row("one"), row("two")) + "/* unterminated\n",
            }, {}, [
                ("test/a.test.ts:7: TypeScript cannot read this file (TS1010: '*/' expected.), so the Bun "
                 "registrations of this file are unknown and this comparison reads none of them"),
            ]),
            ("an opaque timeout whose helper changed", {"old.test.ts": source(
                "60_000", row("two", ", wait()"),
            ) + "function wait() { return 5_000; }\n"}, {"old.test.ts": source(
                "60_000", row("two", ", wait()"),
            ) + "function wait() { return 90_000; }\n"}, {}, [
                'test/old.test.ts:4: Bun row ["two",1]: timeout must be a positive integer literal, got wait()',
            ]),
            ("a computed member of the bun:test namespace", old, {
                "a.test.ts": source("60_000", row("one"), row("two")),
                "c.test.ts": 'import * as bun from "bun:test";\nconst name = "test";\nbun[name]("x", () => {});\n',
            }, {}, [
                "test/c.test.ts:3: computed Bun test method is not allowed",
            ]),
            ("a file that reaches bun:test through require", old, {
                "a.test.ts": source("60_000", row("one"), row("two")),
                "r.test.ts": 'const {setDefaultTimeout, test} = require("bun:test");\n'
                             "setDefaultTimeout(60_000);\n" + 'test("req", () => {});\n',
            }, {}, [
                rose("r.test.ts", 2, "default", default, 5000, 60000),
                rose("r.test.ts", 3, "row", '["req",1]', 5000, 60000),
            ]),
            ("an edited default through a const-bound Jest member",
             {"one.test.ts": jest_default}, {"one.test.ts": jest_default.replace("5_000", "60_000")}, {}, [
                rose("one.test.ts", 3, "default", '["jest",1]', 5000, 60000),
                rose("one.test.ts", 4, "row", '["existing",1]', 5000, 60000),
            ]),
            ("an unrecognized Jest member and a known Jest helper",
             {"one.test.ts": jest + "jest.unknown(5_000);\n" + row("existing")},
             {"one.test.ts": jest + "jest.unknown(60_000);\njest.fn(() => {});\n" + row("existing")}, {}, [
                "test/one.test.ts:3: unknown Bun test method: jest.unknown",
            ]),
            ("an edited row through a const-bound namespace member",
             {"one.test.ts": namespace_row}, {"one.test.ts": namespace_row.replace("5_000", "60_000")}, {}, [
                unread("one.test.ts", 3),
                rose("one.test.ts", 3, "row", two, 5000, 60000),
            ]),
            ("a reset inside a describe table, dropped in the move", {
                "old.test.ts": describe_table + each_reset.replace("test.each", "describe.each") + row("existing"),
            }, {"one.test.ts": describe_table + row("existing")}, {}, [
                rose("one.test.ts", 3, "hook", hook, 5000, 60000),
                rose("one.test.ts", 4, "row", '["existing",1]', 5000, 60000),
            ]),
            ("a move that neither graph runs", {**other, **old}, {**other, "a.test.ts": old["old.test.ts"]},
             {"unselected": {"old.test.ts"}, "head_unselected": {"a.test.ts"}}, [
                rose("a.test.ts", 2, "default", default, 5000, 60000),
                rose("a.test.ts", 3, "hook", hook, 5000, 60000),
                rose("a.test.ts", 4, "row", one, 5000, 60000),
                rose("a.test.ts", 5, "row", two, 5000, 60000),
            ]),
            ("a reset before registration inside the last each table",
             {"one.test.ts": source("60_000", each_reset)}, {"one.test.ts": source("60_000", each)}, {}, [
                rose("one.test.ts", 4, "row", '["nested %s","each",1]', 5000, 60000),
            ]),
            ("an edited default through a Jest member returned by a function",
             {"one.test.ts": jest_call_key}, {"one.test.ts": jest_call_key.replace("5_000", "60_000")}, {}, [
                unread("one.test.ts", 4),
            ]),
            *((name, {"one.test.ts": registration}, {"one.test.ts": registration.replace("5_000", "60_000")},
               {}, [*handed("one.test.ts", 2, f"spec.{factory}"), rose("one.test.ts", 3, "row", key, 5000, 60000)])
              for name, factory, key in (
                  ("an edited row registered by an aliased serial.if", "serial.if(true)", two),
                  ("an edited row registered by an aliased serial.each", "serial.each([1])", '["two","each",1]'),
                  ("an edited row registered by an aliased concurrent.if", "concurrent.if(true)", two),
              )
              for registration in [spec + f"const register = spec.{factory};\nregister" + slow_row]),
            ("an edited row registered by an inline serial.if",
             {"one.test.ts": inline_if}, {"one.test.ts": inline_if.replace("5_000", "60_000")}, {}, [
                rose("one.test.ts", 2, "row", two, 5000, 60000),
            ]),
            ("a reset inside a parenthesized each table before registration",
             {"one.test.ts": parenthesized_each},
             {"one.test.ts": parenthesized_each.replace("(setDefaultTimeout(5_000), 1)", "1")}, {}, [
                rose("one.test.ts", 3, "row", '["two","each",1]', 5000, 60000),
            ]),
            ("a reset removed above a registration that is handed on",
             {name: held + reset + body for name, body in indirect.items()},
             {name: held + body for name, body in indirect.items()}, {}, [
                problem for name in indirect for problem in handed(
                    name, {"passed.test.ts": 4, "hoisted.test.ts": 7}.get(name, 3), "spec.serial.if(true)",
                    *(["spec.concurrent.if(true)"] if name == "ternary.test.ts" else []))
            ]),
            ("a renamed import beside a registration that is handed on",
             {"one.test.ts": held + reset + indirect["object.test.ts"]},
             {"one.test.ts": (held + indirect["object.test.ts"]).replace("spec", "other")}, {},
             handed("one.test.ts", 3, "other.serial.if(true)")),
            ("an edited binding behind a computed Bun call", computed,
             {name: text.replace("5_000", "60_000") for name, text in computed.items()}, {},
             [unread("jestkey.test.ts", 5), unread("nskey.test.ts", 6)]),
            ("a reset dropped from the first of two modifiers",
             {"one.test.ts": held + 'spec.if((setDefaultTimeout(5_000), true)).each([1])("nested", () => {});\n' + 'spec' + call},
             {"one.test.ts": held + 'spec.if((setDefaultTimeout(9_000), true)).each([1])("nested", () => {});\n' + 'spec' + call}, {}, [
                "test/one.test.ts:3: set the Bun default in a statement of its own, not in a modifier's arguments",
            ]),
            ("a default set inside a table's function, beside a removed limit",
             {"one.test.ts": deferred + f'spec("two", {slow_body}, 5_000);\n'},
             {"one.test.ts": deferred + f'spec("two", {slow_body});\n'}, {}, [
                "test/one.test.ts:3: set the Bun default in a statement of its own, not in a modifier's arguments",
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
        fixed = ("bazel/casecap/bun_timeouts.py", "bazel/test-case-exceptions.tsv", "test/.keep")
        results = {}
        popen, readers = subprocess.Popen, []

        def record(command, *args, **kwargs):
            if tuple(command) == GitRevisions.COMMAND:
                readers.append(command)
            return popen(command, *args, **kwargs)

        sides, compared = {}, []

        def working_tree(base, old_files):
            # What worktree_files reads with `git diff` against the base, from the files that stage() wrote: the
            # paths whose mode or bytes differ, and the files of the index. WorkingTreeParityTest compares
            # worktree_files with git; here its process would start once for each scenario. The first scenario
            # that adds a file and deletes one compares this with worktree_files, so that a difference fails.
            committed, staged = sides["base"], sides["head"]
            self.assertEqual((base, old_files), ("HEAD", set(committed)))
            result = ({path for path in staged.keys() | committed.keys() if staged.get(path) != committed.get(path)},
                      set(staged))
            if not compared and staged.keys() - committed.keys() and committed.keys() - staged.keys():
                compared.append(base)
                self.assertEqual(worktree_files(base, old_files), result)
            return result

        with (
            TemporaryDirectory(dir=os.environ.get("TEST_TMPDIR")) as directory,
            contextlib.chdir(directory),
            mock.patch.dict(os.environ, {"GITHUB_ACTIONS": "false"}),
            mock.patch("casecap.bun_timeouts.parse_sources", side_effect=shared_parse),
            mock.patch("casecap.bun_timeouts.applies", wraps=applies) as matches,
            mock.patch.object(subprocess, "Popen", record),
            mock.patch("casecap.bun_timeouts.worktree_files", side_effect=working_tree),
            GitRevisions() as revisions,
        ):
            local_compiler = Path("node_modules/typescript/lib/typescript.js")
            local_compiler.parent.mkdir(parents=True)
            local_compiler.symlink_to(compiler)
            for name in fixed:
                Path(name).parent.mkdir(parents=True, exist_ok=True)
                Path(name).write_text("")
            # Each comparison base is a commit and each head an index written with no git process
            # (git_fixture_test_helper). A scenario starts no process of its own: the check's working tree comes
            # from working_tree, and the checks read every base through one `git cat-file` process.
            repository, base_commit = Repository("."), None
            for name, base, head, options, expected in scenarios:
                files = {**dict.fromkeys(fixed, b""), **{f"test/{file}": text.encode() for file, text in base.items()}}
                base_commit = repository.commit(files, base_commit, b"comparison base")
                repository.detach_head(base_commit)
                for file in Path("test").glob("*.test.ts"):
                    file.unlink()
                for file, text in head.items():
                    Path(f"test/{file}").write_text(text)
                sides["base"] = {path: (REGULAR, data) for path, data in files.items()}
                sides["head"] = repository.stage(".", ("bazel", "test"))
                problems = []
                bounds = (
                    mock.patch("casecap.bun_timeouts.bootstrap_table_bounds", return_value=options["tables"])
                    if "tables" in options else contextlib.nullcontext()
                )
                with contextlib.redirect_stdout(io.StringIO()), bounds:
                    check(graph(head.keys() - options.get("head_unselected", set()), options.get("timeout"),
                                options.get("twice", ())), "HEAD",
                          graph(base.keys() - options.get("unselected", set()), options.get("timeout")), problems,
                          revisions=revisions)
                results[name] = problems
        self.assertEqual(len(readers), 1, "each check reads its base through the one git process it was given")
        self.assertEqual(len(compared), 1, "no scenario both adds and deletes a file")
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
        with self.subTest(case="move detection does not match unrelated dependencies against Bun commands"):
            self.assertNotIn("test/.keep", {call.args[0] for call in matches.call_args_list})


if __name__ == "__main__":
    main()
