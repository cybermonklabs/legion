"""Controls for the recorded Bun launch, registration order and action budgets."""

import contextlib
from copy import deepcopy
import hashlib
import io
import json
import os
import subprocess
import sys
from pathlib import Path
from tempfile import TemporaryDirectory
from textwrap import dedent
from unittest import TestCase, main, mock
from uuid import uuid4

from bazel_patterns import RuleGraph
from casecap.bun_action_timeouts import (
    UNKNOWN_FAILS_PACKAGES, OwnershipSources, action_defaults, check, command_timeout, enforced_package,
    fixture_hook_grants, graph_commands, parse_sources, route_findings, runtime_findings, syntax_inputs,
    target_findings, unknown_fails_packages,
)
from casecap.bun_action_timeouts import main as action_main
from casecap.bun_timeouts import tracked_files
from casecap.capture_bun_registrations_test import write_build_events
from casecap.registrations import Unknown, UnresolvedCallbacks, compare_target, source_positions, valid_receipt


_DEPLOYS_PATH = "packages/activity/server/surfaces/overview/deploys.test.ts"


def phase_fixture_graph(target, entry, args):
    package, _, _ = target.partition(":")
    path = Path(entry)
    return RuleGraph([json.dumps({"type": "RULE", "rule": {
        "name": target, "ruleClass": "sh_test", "ruleInput": [f"{package}:{path.name}"],
        "attribute": [{"name": "args", "stringListValue": [
            "$(rlocationpath @bun//:bun)", "members", str(path.parent), "--junit", "--", "bun", "test", *args,
        ]}],
    }})])


class BunActionTimeoutTest(TestCase):
    def compiler(self):
        return (
            Path(os.environ["TEST_SRCDIR"], os.environ["BUN_TIMEOUT_TYPESCRIPT_RUNFILE"])
            if "BUN_TIMEOUT_TYPESCRIPT_RUNFILE" in os.environ
            else Path(os.environ["BUN_TIMEOUT_TYPESCRIPT"])
        )

    def parse(self, sources):
        return parse_sources(sources, self.compiler())

    def test_literal_body_edit_keeps_its_site_across_other_input_changes(self):
        target, entry = "//pkg:test", "pkg/phase.test.ts"
        args = ["./phase.test.ts"]
        graph = phase_fixture_graph(target, entry, args)
        graph.dependencies[target].append("//pkg:unrelated.txt")
        before = 'import { test } from "bun:test";\ntest("kept", () => {}, 20000);\n'
        after = before.replace("() => {}", '() => { console.log("cleanup"); }')
        launches = {target: (("pkg", args), ())}

        def receipt(limit):
            return {target: {
                "format": 2, "target": target, "bun": "1.4.4", "directory": "pkg", "arguments": args,
                "entries": [entry], "scopes": [], "defaults": [{"entry": entry, "worker": False, "setters": []}],
                "rows": [{"entry": entry, "site": [entry, 2, 1], "kind": "row", "name": "kept",
                          "suite": [], "occurrence": 1, "caller": None, "preload": False,
                          "default": 5000, "operand": limit, "timeout": limit}],
            }}

        prior, head = receipt(20000), receipt(20000)
        inputs, before_ids, after_ids = syntax_inputs({entry}, {entry: before}, {entry: after},
                                                      positions=source_positions(prior, head))
        findings = list(runtime_findings((prior, head), (before_ids, launches), (after_ids, launches),
                                         self.parse(inputs), graphs=(graph, graph),
                                         changed_paths={"pkg/unrelated.txt"}))
        self.assertEqual(findings, [])

    def test_same_title_literal_sites_with_unequal_budgets_keep_what_each_callback_runs(self):
        target, entry = "//pkg:test", "pkg/phase.test.ts"
        args = ["./phase.test.ts"]
        launches = {target: (("pkg", args), ())}

        def compare(before, after, titles, limits, support=({}, {})):
            lines = [number for number, text in enumerate(before.splitlines(), 1) if text.startswith("test(")]
            seen, rows = {}, []
            for line, title, limit in zip(lines, titles, limits, strict=True):
                seen[title] = seen.get(title, 0) + 1
                rows.append({"entry": entry, "site": [entry, line, 1], "kind": "row", "name": title, "suite": [],
                             "occurrence": seen[title], "caller": None, "preload": False,
                             "default": 5000, "operand": limit, "timeout": limit})
            record = {target: {"format": 2, "target": target, "bun": "1.4.4", "directory": "pkg",
                               "arguments": args, "entries": [entry], "scopes": [],
                               "defaults": [{"entry": entry, "worker": False, "setters": []}], "rows": rows}}
            graph = phase_fixture_graph(target, entry, args)
            graph.dependencies[target].extend(f"//pkg:{Path(path).name}" for path in support[0])
            contents = tuple({entry: text, **files} for text, files in zip((before, after), support, strict=True))
            sources = tuple(OwnershipSources(set(files), files, lambda paths, files=files: {
                path: files[path] for path in paths if path in files}, self.compiler()) for files in contents)
            changed = {path for path in support[0].keys() | support[1].keys()
                       if support[0].get(path) != support[1].get(path)}
            inputs, before_ids, after_ids = syntax_inputs({entry}, {entry: before}, {entry: after},
                                                          positions=source_positions(record, record))
            return list(runtime_findings((record, record), (before_ids, launches), (after_ids, launches),
                                         self.parse(inputs), graphs=(graph, graph), changed_paths=changed,
                                         ownership_sources=sources))

        imports = 'import { test } from "bun:test";\n'

        def cases(first, second, titles=("same", "same"), limits=(5000, 20000)):
            return (imports + f'test("{titles[0]}", () => {{ {first} }}, {limits[0]});\n'
                    f'test("{titles[1]}", () => {{ {second} }}, {limits[1]});\n')

        slow, fast = 'void "slow";', 'void "fast";'
        helpers = (imports + 'test("same", () => first(), 5000);\ntest("same", () => second(), 20000);\n'
                   'function first() { void "slow"; }\nfunction second() { void "fast"; }\n')
        configured = (imports + 'import { configure, work } from "./work";\nconfigure("slow first");\n'
                      'test("same", () => work(1), 5000);\ntest("same", () => work(2), 20000);\n')
        work = {"pkg/work.ts": 'export function configure(mode: string) { void mode; }\n'
                               'export function work(step: number) { void step; }\n'}
        edited = {"pkg/work.ts": work["pkg/work.ts"].replace("void step;", "void step; void step;")}
        captured = (imports + 'const label = "slow";\n'
                    'test("same", () => { void label; }, 5000);\ntest("same", () => { void "fast"; }, 20000);\n')
        unknown = f"UNKNOWN: {target}: indistinguishable Bun case registrations for 'same' in {entry}"
        for shape, before, after, support in (
            ("swap", cases(slow, fast), cases(fast, slow), ({}, {})),
            ("move plus one character", cases(slow, fast), cases(fast, 'void "slow!";'), ({}, {})),
            ("local helper bodies swap", helpers,
             helpers.replace('first() { void "slow"; }', 'first() { void "fast"; }')
             .replace('second() { void "fast"; }', 'second() { void "slow"; }'), ({}, {})),
            ("entry reconfigures an import", configured, configured.replace("slow first", "fast first"),
             (work, work)),
            ("imported body changes", configured, configured, (work, edited)),
            ("captured data binding", captured, captured.replace('"slow"', '"slower"'), ({}, {})),
        ):
            with self.subTest(shape=shape):
                findings = compare(before, after, ("same", "same"), (5000, 20000), support)
                self.assertEqual(len(findings), 1, findings)
                self.assertIn(unknown, findings[0])
                self.assertIn("Give the cases distinct titles.", findings[0])

        for shape, before, after, titles, limits in (
            ("equal budgets", cases(slow, fast, limits=(20000, 20000)),
             cases(slow, 'void "fast!";', limits=(20000, 20000)), ("same", "same"), (20000, 20000)),
            ("distinct titles", cases(slow, fast, ("A", "B")), cases(fast, slow, ("A", "B")), ("A", "B"),
             (5000, 20000)),
            ("other entry text", cases(slow, fast), cases(slow, fast) + "// unrelated note\n", ("same", "same"),
             (5000, 20000)),
        ):
            with self.subTest(shape=shape):
                self.assertEqual(compare(before, after, titles, limits), [])

    def test_static_ownership_inputs_follow_reexports_and_literal_reads(self):
        entry = "pkg/entry.test.ts"
        files = {
            entry: 'import { rows } from "./relay";\nconsole.log(rows);\n',
            "pkg/relay.ts": 'export { rows } from "./data";\n',
            "pkg/data.ts": 'export const rows = await Bun.file("./rows.json").json();\n',
            "pkg/rows.json": "[]",
            "pkg/unrelated.ts": "export const unrelated = true;\n",
        }

        def inputs(contents):
            return OwnershipSources(set(contents), {}, lambda paths: {p: contents[p] for p in paths},
                                    self.compiler())

        self.assertEqual(inputs(files).closure({entry}, set(files), "pkg"),
                         {entry, "pkg/relay.ts", "pkg/data.ts", "pkg/rows.json"})
        self.assertIsNone(inputs(files).closure({entry}, set(files) - {entry}, "pkg"))
        self.assertIsNone(inputs(files).closure({entry}, set(files) - {"pkg/rows.json"}, "pkg"))
        for expression in ('Bun.file(path).json()', 'import("./data")', 'require(path)'):
            with self.subTest(expression=expression):
                opaque = files | {"pkg/data.ts": f"export const rows = {expression};\n"}
                self.assertIsNone(inputs(opaque).closure({entry}, set(opaque), "pkg"))

    def test_timeout_option_cannot_be_consumed_as_an_env_file_operand(self):
        before = ["--env-file", "fixture.env", "./fixed.test.ts", "--preload=./clock.ts"]
        planted = [before[0], "--timeout=20000", *before[1:]]
        self.assertEqual(command_timeout(before), 5000)
        self.assertEqual(command_timeout([*before, "--timeout=20000"]), 20000)
        self.assertEqual(command_timeout(["--env-file=--timeout=20000", "./fixed.test.ts"]), 5000)
        for runtime in (False, True):
            with self.subTest(runtime=runtime):
                with self.assertRaisesRegex(ValueError, "--env-file expects its value before --timeout"):
                    command_timeout(planted, runtime=runtime)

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

        def launch_graph(args):
            return RuleGraph([json.dumps({"type": "RULE", "rule": {
                "name": target, "ruleClass": "sh_test",
                "ruleInput": [f"//{package}:{name}" for name in (entry, second)],
                "attribute": [{"name": "args", "stringListValue": [
                    "$(rlocationpath @bun//:bun)", "members", package, "--junit", "--",
                    "bun", "test", *args,
                ]}],
            }})])

        graph = launch_graph(arguments)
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

        def bind(side, ref, rows, args=arguments):
            relative = f"{side}/{label_digest}.json"
            (bundle / side).mkdir(exist_ok=True)
            records = [
                {"entry": path, "kind": "row", "name": name, "suite": [], "occurrence": 1,
                 "site": [path, line, 1], "caller": None, "operand": operand, "default": 300_000,
                 "timeout": timeout, "preload": False}
                for line, name, operand, timeout in rows
            ]
            records.append({**records[0], "entry": second_path, "name": "second replay", "site": [second_path, 2, 1]})
            launch = {"target": target, "bun": "1.4.4", "directory": package, "arguments": args,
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
                 [f"{target}: Bun case budget 1 is 300001 ms, above the base allowance of "
                  "300000 ms (1 head and 0 base above 300000 ms)"]),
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
                    if expected:
                        self.assertEqual(len(problems), 2, problems)
                        self.assertIn(f"UNKNOWN: {target}: indistinguishable Bun callbacks in {path}", problems[0])
                        self.assertEqual(problems[1:], expected)
                    else:
                        self.assertEqual(problems, [])

            explicit = (2, "existing replay", 5000, 5000)
            Path(path).write_text(original.replace("() => {});", "() => {}, 5000);"))
            Path(second_path).write_text(files[second_path].replace("() => {});", "() => {}, 5000);"))
            commit()
            before = bind("base", "HEAD", [explicit])
            raised = ["--timeout", "20000", *arguments]
            after = bind("head", "HEAD", [explicit], args=raised)
            (bundle / "manifest.json").write_text(json.dumps({"format": 2, "base": before, "head": after}))
            problems = []
            with mock.patch.dict(os.environ, {
                "GITHUB_ACTIONS": "false", "LEGION_BUN_RECEIPTS": str(bundle),
                "LEGION_BUN_RECEIPT_SIDE": "head",
            }):
                os.environ.pop("LEGION_BUN_RECEIPT_PACKAGES", None)
                check(launch_graph(raised), "HEAD", graph, problems)
            self.assertEqual(problems, [f"{target}: --timeout rose from 5000 to 20000 ms"])

    def test_action_uses_the_proved_preload_default_and_validates_registration_order(self):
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

        timeline(before, before_ids)
        timeline(head, after_ids)
        launch = {target: (("pkg", arguments), [preload])}
        findings = list(runtime_findings(
            ({target: before}, {target: head}),
            (before_ids, launch), (after_ids, launch), scanned,
        ))
        self.assertEqual(len(findings), 2, findings)
        for finding, entry in zip(findings, entries, strict=True):
            self.assertIn(f"UNKNOWN: {target}: indistinguishable Bun callbacks in {entry}", finding)
        self.assertEqual(list(runtime_findings(
            ({target: head}, {target: head}),
            (after_ids, launch), (after_ids, launch), scanned,
        )), [])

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
            return list(runtime_findings((prior, head), (old_ids, launch), (new_ids, launch),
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
                self.assertEqual(findings[0].targets, {target})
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
        self.assertEqual(findings[0].targets, {target})

        # The same competing setter on the base side is an UNKNOWN about this target too.
        prior, head = {target: current}, {target: deepcopy(observed)}
        inputs, old_ids, new_ids = syntax_inputs(
            (entry, helper), {entry: competing, helper: helper_source}, {entry: test_source, helper: helper_source},
            positions=source_positions(prior, head))
        launch = {target: (("pkg", args), ())}
        findings = list(runtime_findings((prior, head), (old_ids, launch), (new_ids, launch), self.parse(inputs),
                                         graphs=(phase_graph(True), phase_graph(True))))
        base_unknowns = [finding for finding in findings if finding.startswith(f"UNKNOWN: base {target}:")]
        self.assertEqual(len(base_unknowns), 1, findings)
        self.assertEqual(base_unknowns[0].targets, {target})

    def test_resolved_launch_does_not_prove_an_elevated_callbacks_ownership(self):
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

        before = imports + 'test("kept", console.log, 20000);\n'
        after = imports + 'test("kept", () => {}, 20000);\n'
        base, head = receipt(old_args, 2), receipt(new_args, 2)
        inputs, before_ids, after_ids = syntax_inputs({entry}, {entry: before}, {entry: after},
                                                      positions=source_positions(base, head))
        scanned = self.parse(inputs)
        findings = list(runtime_findings((base, head), (before_ids, old_launch), (after_ids, new_launch),
                                         scanned, graphs=(old_graph, new_graph)))
        self.assertEqual(len(findings), 1, findings)
        self.assertIn(f"UNKNOWN: {target}: indistinguishable Bun callbacks in {entry}", findings[0])

    def test_duplicate_case_addresses_only_survive_unchanged_source(self):
        target, entry = "//pkg:test", "pkg/phase.test.ts"
        args = ["./phase.test.ts"]
        launches = {target: (("pkg", args), ())}
        source = dedent("""\
            import { test } from "bun:test";
            import { first, second, other } from "./limits.ts";
            test("duplicate", () => {}, first);
            test("duplicate", () => {}, second);
            test("independent", () => {}, other);
        """)

        def snapshot(limits):
            return {target: {
                "format": 2, "target": target, "bun": "1.4.4", "directory": "pkg", "arguments": args,
                "entries": [entry], "scopes": [], "defaults": [{"entry": entry, "worker": False, "setters": []}],
                "rows": [{"entry": entry, "site": [entry, line, 1], "kind": "row", "name": title,
                          "suite": [], "occurrence": occurrence, "caller": None, "preload": False,
                          "default": 5000, "operand": limit, "timeout": limit}
                         for (line, title, occurrence), limit in zip(
                             [(3, "duplicate", 1), (4, "duplicate", 2), (5, "independent", 1)], limits, strict=True)],
            }}

        base, head = snapshot([25000, 5000, 5000]), snapshot([5000, 15000, 18000])
        caps = {(target, entry, "duplicate"): [15000]}
        refusal = (f"UNKNOWN: {target}: Bun case exception for 'duplicate' in {entry} could match multiple "
                   "registrations. Give the duplicate tests distinct titles or keep the cap at its original registration.")
        moved = source.replace("first, second, other", "first, replacement, other").replace("second);", "replacement);")
        for after in (source, moved):
            with self.subTest(source_changed=after != source):
                inputs, before_ids, after_ids = syntax_inputs({entry}, {entry: source}, {entry: after},
                                                              positions=source_positions(base, head))
                findings = list(runtime_findings((base, head), (before_ids, launches), (after_ids, launches),
                                                 self.parse(inputs), caps=(None, caps)))
                if after == source:
                    self.assertEqual(findings, [])
                else:
                    # The literal sites keep their identities across the operand rename, so the
                    # independent case's rise is a definite refusal at its own site.
                    self.assertEqual(findings, [
                        f"{entry}:5:1: {target}: Bun case 'independent' timeout rose from 5000 ms to 18000 ms",
                        refusal,
                    ])

    def test_changed_duplicate_registrations_with_held_budgets(self):
        target, entry = "//pkg:test", "pkg/phase.test.ts"
        args = ["./phase.test.ts"]
        launch = {target: (("pkg", args), ())}
        sources = (
            'import { test } from "bun:test";\n'
            'const bodies = [() => "first", () => "second"];\n'
            'for (let i = 0; i < 2; i++) test("duplicate", bodies[i], limits[i]);\n'
        )
        changed = sources.replace('() => "first", () => "second"', '() => "second", () => "first"')
        for limits, ambiguous in (((5000, 20000), True), ((20000, 20000), True), ((5000, 5000), False)):
            prior = f"const limits = {json.dumps(limits)};\n" + sources
            proposal = f"const limits = {json.dumps(limits)};\n" + changed
            captured = {target: {
                "format": 2, "target": target, "bun": "1.4.4", "directory": "pkg", "arguments": args,
                "entries": [entry], "scopes": [], "defaults": [{"entry": entry, "worker": False, "setters": []}],
                "rows": [{"entry": entry, "site": [entry, 4, 29], "kind": "row", "name": "duplicate", "suite": [],
                          "occurrence": ordinal, "caller": None, "preload": False, "default": 5000,
                          "operand": timeout, "timeout": timeout}
                         for ordinal, timeout in enumerate(limits, start=1)],
            }}
            for current, reports_unknown in ((prior, False), (proposal, ambiguous)):
                with self.subTest(limits=limits, source_changed=current != prior):
                    inputs, before_ids, after_ids = syntax_inputs({entry}, {entry: prior}, {entry: current})
                    findings = list(runtime_findings((captured, captured), (before_ids, launch), (after_ids, launch),
                                                     self.parse(inputs)))
                    if reports_unknown:
                        self.assertEqual(len(findings), 1, findings)
                        self.assertTrue(findings[0].startswith("UNKNOWN:"), findings)
                        self.assertIn("indistinguishable", findings[0])
                        self.assertIn("duplicate", findings[0])
                    else:
                        self.assertEqual(findings, [])

    def test_literal_wrappers_over_changed_transitive_callback_data_are_indistinguishable(self):
        target, entry, imported = "//pkg:test", "pkg/phase.test.ts", "support/cases.ts"
        args = ["./phase.test.ts"]
        graph = phase_fixture_graph(target, entry, args)
        graph.dependencies[target].append("//support:inputs")
        graph.dependencies["//support:inputs"] = ["//support:cases.ts"]
        source = dedent('''\
            import { test } from "bun:test";
            import { bodies } from "../support/cases.ts";
            test("duplicate", () => bodies[0](), 5000);
            test("duplicate", () => bodies[1](), 20000);
        ''')
        captured = {target: {
            "format": 2, "target": target, "bun": "1.4.4", "directory": "pkg", "arguments": args,
            "entries": [entry], "scopes": [], "defaults": [{"entry": entry, "worker": False, "setters": []}],
            "rows": [{"entry": entry, "site": [entry, line, 1], "kind": "row", "name": "duplicate", "suite": [],
                      "occurrence": line - 2, "caller": None, "preload": False, "default": 5000,
                      "operand": timeout, "timeout": timeout}
                     for line, timeout in ((3, 5000), (4, 20000))],
        }}
        delegated = source.replace("bodies[0]()", "run(0)").replace("bodies[1]()", "run(1)")
        delegated += "function run(index: number) { return bodies[index](); }\n"
        launch = {target: (("pkg", args), ())}
        for registration in (source, delegated):
            inputs, before_ids, after_ids = syntax_inputs({entry}, {entry: registration}, {entry: registration})
            scanned = self.parse(inputs)
            for changed in ({imported}, {"support/unrelated.ts"}, set()):
                with self.subTest(registration=registration, changed=changed):
                    findings = list(runtime_findings((captured, captured), (before_ids, launch), (after_ids, launch),
                                                     scanned, graphs=(graph, graph), changed_paths=changed))
                    if changed == {imported}:
                        self.assertEqual(len(findings), 1, findings)
                        self.assertIn(f"UNKNOWN: {target}: indistinguishable Bun case registrations for 'duplicate'",
                                      findings[0])
                    else:
                        self.assertEqual(findings, [])

        local = delegated.replace('import { bodies } from "../support/cases.ts";\n', "\n")
        local = local.replace("return bodies[index]();", "const callback = index === 0 ? slow : fast; callback();")
        local += "function slow() {}\nfunction fast() {}\n"
        for current in (local, local.replace("index === 0", "index === 1")):
            inputs, before_ids, after_ids = syntax_inputs({entry}, {entry: local}, {entry: current})
            findings = list(runtime_findings((captured, captured), (before_ids, launch), (after_ids, launch),
                                             self.parse(inputs), graphs=(graph, graph)))
            if current == local:
                self.assertEqual(findings, [])
            else:
                self.assertEqual(len(findings), 1, findings)
                self.assertIn(f"UNKNOWN: {target}: indistinguishable Bun case registrations for 'duplicate'",
                              findings[0])

        inputs, before_ids, after_ids = syntax_inputs({entry}, {entry: local}, {entry: local})
        edited = deepcopy(graph)
        edited.rules[target].attrs["env"] = {"stringDictValue": [{"key": "CASE_ORDER", "value": "reverse"}]}
        findings = list(runtime_findings((captured, captured), (before_ids, launch), (after_ids, launch),
                                         self.parse(inputs), graphs=(graph, edited)))
        self.assertEqual(len(findings), 1, findings)
        self.assertIn(f"UNKNOWN: {target}: indistinguishable Bun case registrations for 'duplicate'", findings[0])

        generated = RuleGraph([json.dumps({"type": "RULE", "rule": {
            "name": "//support:choose_order", "ruleClass": "genrule",
            "ruleOutput": ["//support:order.ts"], "ruleInput": [], "attribute": [],
        }})])
        generated.rules.update(graph.rules)
        generated.dependencies.update(graph.dependencies)
        generated.dependencies[target] = [*graph.dependencies[target], "//support:order.ts"]
        for changed in ({"support/BUILD.bazel"}, {"rules/order.bzl"}, {"other/BUILD.bazel"}):
            with self.subTest(changed=changed):
                findings = list(runtime_findings((captured, captured), (before_ids, launch), (after_ids, launch),
                                                 self.parse(inputs), graphs=(generated, generated), changed_paths=changed))
                if changed == {"other/BUILD.bazel"}:
                    self.assertEqual(findings, [])
                else:
                    self.assertEqual(len(findings), 1, findings)
                    self.assertIn(f"UNKNOWN: {target}: indistinguishable Bun case registrations for 'duplicate'",
                                  findings[0])

        renamed = local.replace('test("duplicate",', 'test("fast",', 1).replace('test("duplicate",', 'test("slow",', 1)
        renamed = renamed.replace("index === 0", "index === 1")
        renamed_receipt = deepcopy(captured)
        for row, title in zip(renamed_receipt[target]["rows"], ("fast", "slow"), strict=True):
            row.update(name=title, occurrence=1)
        inputs, before_ids, after_ids = syntax_inputs({entry}, {entry: local}, {entry: renamed})
        findings = list(runtime_findings((captured, renamed_receipt), (before_ids, launch), (after_ids, launch),
                                         self.parse(inputs), graphs=(graph, graph)))
        self.assertEqual(len(findings), 1, findings)
        self.assertIn(f"UNKNOWN: {target}: cannot match the above-default Bun timeouts", findings[0])
        self.assertIsInstance(findings[0], Unknown)
        self.assertEqual(findings[0].targets, {target})

    def test_same_literal_text_in_distinct_scopes_keeps_its_own_budget(self):
        target, entry = "//pkg:test", "pkg/phase.test.ts"
        args = ["./phase.test.ts"]
        source = dedent('''\
            import { describe, test } from "bun:test";
            describe("suite", () => {
              const run = () => 1;
              test("same", () => run(), 20000);
            });
            describe("suite", () => {
              const run = () => 2;
              test("same", () => run(), 5000);
            });
        ''')

        def recorded(first_limit):
            suites = [{"title": "suite", "occurrence": ordinal, "site": [entry, line, 1], "caller": None}
                      for ordinal, line in ((1, 2), (2, 6))]
            return {target: {"format": 2, "target": target, "bun": "1.4.4", "directory": "pkg", "arguments": args,
                             "entries": [entry], "scopes": [{"entry": entry, "suite": [suite]} for suite in suites],
                             "defaults": [{"entry": entry, "worker": False, "setters": []}],
                             "rows": [{"entry": entry, "kind": "row", "name": "same", "occurrence": 1,
                                       "site": [entry, suite["site"][1] + 2, 3], "suite": [suite], "caller": None,
                                       "preload": False, "default": 5000, "timeout": timeout, "operand": timeout}
                                      for suite, timeout in zip(suites, (first_limit, 5000), strict=True)]}}

        prior, head = recorded(20000), recorded(19000)
        inputs, before_ids, after_ids = syntax_inputs({entry}, {entry: source},
                                                      {entry: source.replace("20000", "19000")})
        launch = {target: (("pkg", args), ())}
        graph = phase_fixture_graph(target, entry, args)
        findings = list(runtime_findings((prior, head), (before_ids, launch), (after_ids, launch),
                                         self.parse(inputs), graphs=(graph, graph)))
        self.assertEqual(findings, [])

    def test_literal_hook_stays_distinct_from_opaque_default_hooks_when_its_line_moves(self):
        target, entry = "//pkg:test", "pkg/phase.test.ts"
        args = ["./phase.test.ts"]
        launch = {target: (("pkg", args), ())}
        source = (
            'import { beforeAll, test } from "bun:test";\n'
            'import { register } from "./fixtures";\n'
            'register();\n'
            'beforeAll(() => prepare("mirror"), 20000);\n'
            'test("case", () => {});\n'
            'function prepare(name: string) { return name; }\n'
        )

        def record(line):
            rows = [
                ("hook", "beforeAll", 1, ["pkg/fixtures.ts", 3, 1], [entry, 3, 1], 5000),
                ("hook", "beforeAll", 2, [entry, line, 1], None, 20000),
                ("row", "case", 1, [entry, line + 1, 1], None, 5000),
            ]
            return {target: {
                "format": 2, "target": target, "bun": "1.4.4", "directory": "pkg", "arguments": args,
                "entries": [entry], "scopes": [], "defaults": [{"entry": entry, "worker": False, "setters": []}],
                "rows": [{"entry": entry, "site": site, "kind": kind, "name": name, "caller": caller, "suite": [],
                          "occurrence": ordinal, "preload": False, "default": 5000, "operand": limit, "timeout": limit}
                         for kind, name, ordinal, site, caller, limit in rows],
            }}

        before, after = record(4), record(5)
        moved = source.replace("register();\n", "register();\n\n")
        for current, ambiguous in ((moved, False), (moved.replace('prepare("mirror")', 'pick().prepare()'), True)):
            with self.subTest(ambiguous=ambiguous):
                inputs, old_ids, new_ids = syntax_inputs({entry}, {entry: source}, {entry: current})
                findings = list(runtime_findings((before, after), (old_ids, launch), (new_ids, launch), self.parse(inputs)))
                if ambiguous:
                    self.assertEqual(len(findings), 1, findings)
                    self.assertTrue(findings[0].startswith("UNKNOWN:"), findings)
                    self.assertIn("beforeAll", findings[0])
                else:
                    self.assertEqual(findings, [])

    def test_action_wide_preload_cannot_raise_the_default_with_fixed_case_timeouts(self):
        target, entry, preload = "//pkg:test", "pkg/phase.test.ts", "pkg/preload.ts"
        args = ["--preload=./preload.ts", "./phase.test.ts"]
        launches = {target: (("pkg", args), (preload,))}

        def snapshot(limit):
            texts = {
                entry: 'import { test } from "bun:test";\ntest("fixed", () => {}, 5000);\n',
                preload: 'import { setDefaultTimeout } from "bun:test";\n'
                         f'setDefaultTimeout({limit});\n',
            }
            receipt = {
                "format": 2, "target": target, "bun": "1.4.4", "directory": "pkg", "arguments": args,
                "entries": [entry], "scopes": [],
                "defaults": [{"entry": entry, "worker": False, "setters": [
                    {"site": [preload, 2, 1], "position": 0, "preload": True, "timeout": limit},
                ]}],
                "rows": [{"entry": entry, "site": [entry, 2, 1], "kind": "row", "name": "fixed",
                          "suite": [], "occurrence": 1, "caller": None, "preload": False,
                          "default": limit, "operand": 5000, "timeout": 5000}],
            }
            return texts, {target: receipt}

        original, base = snapshot(5000)
        raised, head = snapshot(20000)
        refusal = f"{target}: inherited Bun default rose from 5000 to 20000 ms"
        for before, receipts, prior_launches, current, recorded, expected in (
            (original, base, launches, original, base, []),
            (original, base, launches, raised, head, [refusal]),
            (raised, head, launches, original, base, []),
            ({}, {}, {}, raised, head, [refusal]),
        ):
            with self.subTest(base_present=bool(receipts), raised=recorded is head):
                inputs, before_ids, after_ids = syntax_inputs(set(before), before, current,
                                                              positions=source_positions(receipts, recorded))
                findings = runtime_findings((receipts, recorded), (before_ids, prior_launches),
                                            (after_ids, launches), self.parse(inputs))
                self.assertEqual(list(findings), expected)

    def test_clamped_launch_default_cannot_be_raised_by_a_preload(self):
        target, entry, preload = "//pkg:test", "pkg/phase.test.ts", "pkg/preload.ts"
        args = ["--timeout", "70000", "--preload=./preload.ts", "./phase.test.ts"]
        launches = {target: (("pkg", args), (preload,))}
        texts = {entry: 'import {test} from "bun:test";\ntest("fixed", () => {}, 5000);\n',
                 preload: "export {};\n"}
        after = {**texts, preload: 'import {setDefaultTimeout} from "bun:test";\nsetDefaultTimeout(70000);\n'}
        base = {
            "format": 2, "target": target, "bun": "1.4.4", "directory": "pkg", "arguments": args,
            "entries": [entry], "scopes": [], "defaults": [{"entry": entry, "worker": False, "setters": []}],
            "rows": [{"entry": entry, "site": [entry, 2, 1], "kind": "row", "name": "fixed",
                      "suite": [], "occurrence": 1, "caller": None, "preload": False,
                      "default": 60000, "operand": 5000, "timeout": 5000}],
        }
        head = deepcopy(base)
        head["rows"][0]["default"] = 70000
        head["defaults"][0]["setters"].append({
            "site": [preload, 2, 1], "position": 0, "preload": True, "timeout": 70000,
        })
        receipts = ({target: base}, {target: head})
        inputs, before_ids, after_ids = syntax_inputs(set(texts), texts, after, positions=source_positions(*receipts))
        scanned = self.parse(inputs)
        self.assertEqual(list(runtime_findings(receipts, (before_ids, launches), (after_ids, launches), scanned)),
                         [f"{target}: inherited Bun default rose from 60000 to 70000 ms"])
        legacy_base = deepcopy(base)
        legacy_base["rows"][0]["default"] = 70000
        with self.assertRaisesRegex(ValueError, "recorded Bun default 70000 ms differs from 60000 ms"):
            action_defaults(legacy_base, ("pkg", args), (preload,), before_ids, scanned)

    def test_an_entry_setter_does_not_raise_the_action_threshold(self):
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
                findings = list(runtime_findings(sides, (before_ids, launches),
                                                 (current_ids, launches), self.parse(inputs), graphs=(graph, graph)))
                self.assertEqual(len(findings), 2, findings)
                self.assertIn(f"UNKNOWN: {target}: indistinguishable Bun hook registrations for 'beforeAll'",
                              findings[0])
                self.assertEqual(findings[1], f"{target}: Bun hook budget 2 is 20000 ms, above the base allowance of "
                                 "5000 ms (2 head and 1 base above 5000 ms)")

    def test_suite_setter_counts_later_registrations_without_changing_the_threshold(self):
        target, entry = "//pkg:test", "pkg/phase.test.ts"
        launch = ("pkg", ["./phase.test.ts"])
        source = dedent("""\
            import { describe, setDefaultTimeout, test } from "bun:test";
            describe("first", () => {
              test("early", () => {});
              setDefaultTimeout(20000);
              test("late", () => {});
            });
            describe("second", () => {
              test("sibling", () => {});
            });
            test("root", () => {});
            """)
        first, second = [
            {"title": title, "occurrence": 1, "site": [entry, line, 1], "caller": None}
            for title, line in (("first", 2), ("second", 7))
        ]
        rows = [
            {"entry": entry, "kind": "row", "name": name, "site": [entry, line, column], "caller": None,
             "suite": suite, "occurrence": 1, "default": value, "timeout": value, "operand": None, "preload": False}
            for name, line, column, suite, value in (
                ("root", 10, 1, [], 5000),
                ("early", 3, 3, [first], 5000),
                ("late", 5, 3, [first], 20000),
                ("sibling", 8, 3, [second], 20000),
            )
        ]
        recorded = {"format": 2, "target": target, "directory": launch[0], "arguments": launch[1],
                    "bun": "1.4.4", "entries": [entry], "rows": rows,
                    "scopes": [{"entry": entry, "suite": [suite]} for suite in (first, second)],
                    "defaults": [{"entry": entry, "worker": False, "setters": [
                        {"site": [entry, 4, 3], "timeout": 20000, "preload": False, "position": 2},
                    ]}]}
        inputs, ids, _ = syntax_inputs({entry}, {entry: source}, {entry: source})
        scanned = self.parse(inputs)
        self.assertTrue(valid_receipt(recorded, target))
        self.assertEqual(action_defaults(recorded, launch, (), ids, scanned), 5000)

        for position in (0, 1, 3, 4):
            with self.subTest(position=position):
                forged = deepcopy(recorded)
                forged["defaults"][0]["setters"][0]["position"] = position
                with self.assertRaisesRegex(ValueError, "different phase or order"):
                    action_defaults(forged, launch, (), ids, scanned)
        forged = deepcopy(recorded)
        forged["rows"][-1].update(default=5000, timeout=5000)
        with self.assertRaisesRegex(ValueError, "recorded Bun default"):
            action_defaults(forged, launch, (), ids, scanned)

    def test_later_setter_changes_only_subsequent_registration_budgets(self):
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
            return list(runtime_findings(receipts, (before_ids, launches),
                                         (after_ids, launches), self.parse(inputs), graphs=(graph, graph)))

        for operand, other, occurrence in ((None, "later", 1), (40000, "later", 1), (None, "retained", 2)):
            with self.subTest(operand=operand, other=other):
                first, last = declaration("retained", operand), declaration(other, None)
                old = receipt(3, 1, [row(2, "retained", 5000, operand), row(4, other, 30000, occurrence=occurrence)])
                current = receipt(2, 0, [row(3, "retained", 30000, operand), row(4, other, 30000, occurrence=occurrence)])
                findings = compare(imports + first + setter + last, imports + setter + first + last, old, current)
                self.assertEqual(len(findings), 2 if operand is None else 1, findings)
                if occurrence == 2:
                    self.assertIn(f"UNKNOWN: {target}: indistinguishable Bun case registrations for 'retained'",
                                  findings[0])
                else:
                    self.assertIn(f"UNKNOWN: {target}: indistinguishable Bun callbacks in {entry}", findings[0])
                if operand is None:
                    self.assertIn("Bun case budget 2 is 30000 ms", findings[-1])

        early = declaration("retained", None, "early")
        late = declaration("retained", None, "late")
        lowered = declaration("retained", 5000, "late")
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
                self.assertIn(f"UNKNOWN: {target}: indistinguishable Bun case registrations for 'retained'",
                              findings[0])
        findings = compare(imports + early + setter + late, imports + setter + late,
                           prior, receipt(2, 0, [row(3, "retained", 30000)]))
        self.assertEqual(len(findings), 1, findings)
        self.assertIn(f"UNKNOWN: {target}: indistinguishable Bun case registrations for 'retained'", findings[0])
        self.assertEqual(compare(imports + early + setter + late, imports + early + setter + late, prior, prior), [])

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
                findings = list(runtime_findings(({target: prior}, {target: head}),
                                                 (before_ids, launches), (after_ids, launches), parsed))
                if count == 2:
                    self.assertEqual(len(findings), 2, findings)
                    self.assertIn(f"UNKNOWN: {target}: indistinguishable Bun callbacks in {entry}", findings[0])
                    self.assertEqual(
                        findings[1], f"{target}: Bun case budget 2 is 20000 ms, above the base allowance of "
                        "5000 ms (3 head and 1 base above 5000 ms)",
                    )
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
                findings = list(runtime_findings(({target: clean}, {target: head}),
                                                 (before_ids, launches), (after_ids, launches), self.parse(inputs)))
                if refuse:
                    self.assertEqual(len(findings), 1, findings)
                    self.assertTrue(findings[0].startswith(f"UNKNOWN: head {target}:"), findings)
                else:
                    self.assertEqual(len(findings), 1, findings)
                    self.assertIn(f"UNKNOWN: {target}: indistinguishable Bun callbacks in {entry}", findings[0])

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
        grants = fixture_hook_grants(new_ids, scanned)
        prior = fixture_hook_grants(old_ids, scanned, legacy_families={grant[0] for grant in grants.values()})
        return compare_target(before, after, 5000, hook_grants=grants, prior_hook_grants=prior)

    def test_runtime_fixture_grant_requires_a_literal_at_the_observed_site(self):
        imports = 'import { beforeAll } from "bun:test";\nconst setupMs = 20_000;\n'
        provider = imports + "beforeAll(setup, setupMs);\n"
        literal = imports + "beforeAll(setup, 20_000);\n"
        self.assertEqual(self.compare_runtime_hooks(_DEPLOYS_PATH, literal, literal, [], [(3, 20000)]), [])
        problems = self.compare_runtime_hooks(_DEPLOYS_PATH, provider, provider, [], [(3, 20000)])
        self.assertEqual(len(problems), 1, problems)
        self.assertIn("budget 1 is 20000 ms", problems[0])
        mismatched = self.compare_runtime_hooks(_DEPLOYS_PATH, literal, literal, [], [(3, 19999)])
        self.assertEqual(len(mismatched), 1, mismatched)
        self.assertIn("budget 1 is 19999 ms", mismatched[0])

    def test_runtime_fixture_grant_covers_a_larger_literal_within_the_approved_cap(self):
        imports = 'import { beforeAll } from "bun:test";\n'
        reduced = imports + "beforeAll(setup, 19_999);\n"
        relocated = imports + "\nbeforeAll(setup, 19_999);\n"
        raised = relocated.replace("19_999", "20_000")
        self.assertEqual(self.compare_runtime_hooks(_DEPLOYS_PATH, reduced, relocated, [(2, 19999)], [(3, 19999)]), [])
        self.assertEqual(self.compare_runtime_hooks(_DEPLOYS_PATH, reduced, raised, [(2, 19999)], [(3, 20000)]), [])

    def test_a_legacy_fixture_hook_cannot_pay_for_an_unlisted_hook(self):
        imports = 'import { beforeAll } from "bun:test";\nconst setupMs = 20_000;\n'
        named = imports + "beforeAll(setup, setupMs);\n"
        literal = imports + "beforeAll(setup, 20_000);\n"
        extra = literal + "{\nbeforeAll(other, 20_000);\n}\n"
        existing = [(3, 20000)]
        self.assertEqual(self.compare_runtime_hooks(_DEPLOYS_PATH, named, named, existing, existing), [])
        self.assertEqual(self.compare_runtime_hooks(_DEPLOYS_PATH, named, literal, existing, existing), [])
        self.assertEqual(self.compare_runtime_hooks(_DEPLOYS_PATH, named, extra, existing, [(3, 20000), (5, 20000)]), [
            "//pkg:test: Bun hook budget 1 is 20000 ms, above the base allowance of 5000 ms "
            "(1 head and 0 base above 5000 ms)",
        ])

    def test_a_second_direct_root_hook_does_not_remove_the_first_hooks_reservation(self):
        imports = 'import { beforeAll } from "bun:test";\nconst setupMs = 20_000;\n'
        base = imports + "beforeAll(setup, setupMs);\nbeforeAll(other, 5_000);\n"
        literal = imports + "beforeAll(setup, 20_000);\n"
        for scope, extra, line in (("root", "beforeAll(other, 20_000);\n", 4),
                                   ("block", "{\nbeforeAll(other, 20_000);\n}\n", 5)):
            with self.subTest(scope=scope):
                self.assertEqual(self.compare_runtime_hooks(_DEPLOYS_PATH, base, literal + extra,
                                                            [(3, 20000), (4, 5000)], [(3, 20000), (line, 20000)]), [
                    "//pkg:test: Bun hook budget 1 is 20000 ms, above the base allowance of 5000 ms "
                    "(1 head and 0 base above 5000 ms)",
                ])

    def test_runtime_fixture_grant_stops_at_the_approved_bound(self):
        source = 'import { beforeAll } from "bun:test";\nbeforeAll(setup, 20_001);\n'
        self.assertEqual(self.compare_runtime_hooks(_DEPLOYS_PATH, source, source, [], [(2, 20001)]), [
            "//pkg:test: Bun hook budget 1 is 20001 ms, above the base allowance of 5000 ms "
            "(1 head and 0 base above 5000 ms)",
        ])

    def test_runtime_fixture_grant_cannot_follow_a_hook_into_a_block(self):
        imports = 'import { beforeAll } from "bun:test";\n'
        direct = imports + "beforeAll(setup, 20_000);\n"
        displaced = imports + "{\nbeforeAll(setup, 20_000);\n}\n"
        problems = self.compare_runtime_hooks(_DEPLOYS_PATH, direct, displaced, [], [(3, 20000)])
        self.assertEqual(len(problems), 1, problems)
        self.assertIn("budget 1 is 20000 ms", problems[0])

    def action_main_runs(self, runs):
        """Run the action check's command once per (base list, head list) in `runs`, in one repository.
        Each run changes the callback input of one unresolved registration above the default in
        Activity and in another package. A list of None is no list."""
        compiler = self.compiler().resolve()
        name, args = "phase.test.ts", ["./phase.test.ts"]
        packages = ("packages/activity", "packages/other")
        targets = {package: (f"//{package}:test", f"{package}/{name}") for package in packages}
        recorder = {"bazel/bun/registration-mode.sh": "#!/usr/bin/env bash\n",
                    "bazel/bun/registrations.ts": "export {};\n"}
        recorder_digest = hashlib.sha256(b"\0".join(text.encode() for text in recorder.values())).hexdigest()

        def source(body):
            return ('import { test } from "bun:test";\ntest("planted", run, 20000);\n'
                    f'function run() {{ void "{body}"; }}\n')

        def commit(files):
            for path, text in files.items():
                if text is None:
                    Path(path).unlink(missing_ok=True)
                else:
                    Path(path).parent.mkdir(parents=True, exist_ok=True)
                    Path(path).write_text(text)
            subprocess.run(["git", "add", "-A", "--", "bazel", "packages"], check=True)
            subprocess.run(["git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
                            "-c", "core.hooksPath=/dev/null", "commit", "-qm", "fixture", "--no-gpg-sign"],
                           check=True)
            return subprocess.check_output(["git", "rev-parse", "HEAD"], text=True).strip()

        def bind(bundle, side, ref):
            tree = subprocess.check_output(["git", "rev-parse", f"{ref}^{{tree}}"], text=True).strip()
            invocation, registration = str(uuid4()), str(uuid4())
            (bundle / side).mkdir()
            selected, events = {}, {}
            for target, entry in targets.values():
                label_digest = hashlib.sha256(target.encode()).hexdigest()
                launch = {"target": target, "bun": "1.4.4", "directory": entry.rpartition("/")[0], "arguments": args,
                          "entries": [entry]}
                rows = [{"entry": entry, "kind": "row", "name": "planted", "suite": [], "occurrence": 1,
                         "site": [entry, 2, 1], "caller": None, "operand": 20000, "default": 5000, "timeout": 20000,
                         "preload": False}]
                content = json.dumps({**launch, "format": 2, "scopes": [], "rows": rows,
                                      "defaults": [{"entry": entry, "worker": False, "setters": []}]}).encode()
                relative, found = f"{side}/{label_digest}.json", f"{side}/{label_digest}.discovery.json"
                (bundle / relative).write_bytes(content)
                discovery = json.dumps({**launch, "format": 1}).encode()
                (bundle / found).write_bytes(discovery)
                digest = hashlib.sha256(discovery).hexdigest()
                events[target] = {"name": "test.outputs/discovery.json", "digest": digest}
                selected[target] = {"file": relative, "digest": hashlib.sha256(content).hexdigest(), "discovery": {
                    "file": found, "digest": digest, "side": side, "snapshot": tree, "invocation": invocation}}
            write_build_events(bundle / f"{side}.discovery.bep.json", invocation, bundle, events, metadata={
                "LEGION_BUN_DISCOVERY": json.dumps([side, tree, registration, None], sort_keys=True,
                                                   separators=(",", ":"))})
            return {"snapshot": tree, "side": side, "invocation": registration, "discovery_invocation": invocation,
                    "recorder_digest": recorder_digest, "targets": selected}

        results = []
        with TemporaryDirectory(dir=os.environ.get("TEST_TMPDIR")) as directory:
            root = Path(directory, "repo")
            root.mkdir()
            rules = Path(directory, "rules.jsonl")
            rules.write_text("".join(json.dumps({"type": "RULE", "rule": {
                "name": target, "ruleClass": "sh_test", "ruleInput": [f"//{package}:{name}"],
                "attribute": [{"name": "args", "stringListValue": [
                    "$(rlocationpath @bun//:bun)", "members", package, "--junit", "--", "bun", "test", *args,
                ]}],
            }}) + "\n" for package, (target, _) in targets.items()))
            with contextlib.chdir(root):
                local_compiler = Path("node_modules/typescript/lib/typescript.js")
                local_compiler.parent.mkdir(parents=True)
                local_compiler.symlink_to(compiler)
                subprocess.run(["git", "init", "-q", "--template="], check=True)
                commit({**recorder, "bazel/casecap/bun_timeouts.py": "", "bazel/test-case-exceptions.tsv": "",
                        **{entry: source("initial") for _, entry in targets.values()}})
                for number, (base_list, head_list) in enumerate(runs):
                    base = commit({UNKNOWN_FAILS_PACKAGES: base_list,
                                   **{entry: source(f"base {number}") for _, entry in targets.values()}})
                    commit({UNKNOWN_FAILS_PACKAGES: head_list,
                            **{entry: source(f"head {number}") for _, entry in targets.values()}})
                    bundle = Path(directory, f"receipts-{number}")
                    bundle.mkdir()
                    manifest = {"format": 2, "base": bind(bundle, "base", base), "head": bind(bundle, "head", "HEAD")}
                    (bundle / "manifest.json").write_text(json.dumps(manifest))
                    findings, summary = Path(directory, f"findings-{number}"), Path(directory, f"summary-{number}")
                    summary.write_text("")
                    output = io.StringIO()
                    with mock.patch.dict(os.environ, {
                        "GITHUB_ACTIONS": "false", "LEGION_BUN_RECEIPTS": str(bundle),
                        "LEGION_BUN_RECEIPT_SIDE": "head", "LEGION_BASE_SHA": base,
                        "LEGION_INVENTORY_FINDINGS": str(findings), "GITHUB_STEP_SUMMARY": str(summary),
                    }), mock.patch.object(sys, "argv", ["bun_action_timeouts", "--rules", str(rules),
                                                        "--base-rules", str(rules)]), \
                            contextlib.redirect_stdout(output):
                        os.environ.pop("LEGION_BUN_RECEIPT_PACKAGES", None)
                        status = action_main()
                    lines = output.getvalue().splitlines()
                    self.assertEqual(lines[-1], "test inventory: complete")
                    results.append((status, lines, [json.loads(line)["message"]
                                                    for line in findings.read_text().splitlines()],
                                    summary.read_text()))
        return results

    def test_unresolved_callbacks_fail_only_in_the_listed_packages(self):
        listed = "# Packages where an UNKNOWN fails.\npackages/activity\n"
        unlisted = "# No package.\n"
        finding = ("UNKNOWN: //{package}:test: indistinguishable Bun callbacks in {package}/phase.test.ts have "
                   "unequal or above-default timeouts and their inputs changed.")
        # Activity stays on the base list in the first run, so removing it in the change does not stop it failing.
        runs = {
            "Activity listed at the base and removed in the change": ((listed, unlisted), {"packages/activity"}),
            "Activity absent from both lists": ((unlisted, unlisted), set()),
            "an invalid list line": ((unlisted, unlisted + "packages/activity # converted\n"), None),
        }
        for (shape, (_, enforced)), (status, lines, findings, summary) in zip(
                runs.items(), self.action_main_runs([lists for lists, _ in runs.values()]), strict=True):
            with self.subTest(shape=shape):
                notices = [line for line in lines if line.startswith("::notice::")]
                errors = [line for line in lines if line.startswith("::error::")]
                self.assertEqual(errors, [f"::error::Bun action budget: {finding}" for finding in findings])
                if enforced is None:
                    self.assertTrue(status)
                    self.assertEqual(findings, [f"UNKNOWN: HEAD:{UNKNOWN_FAILS_PACKAGES}:2: expected a package "
                                                "path, got 'packages/activity # converted'"])
                    self.assertEqual((notices, summary), ([], ""))
                    continue
                self.assertIn("Bun registrations: compared 2 base and 2 head receipts", lines)
                self.assertEqual(status, bool(enforced))
                self.assertEqual(len(findings), len(enforced), findings)
                for package, message in zip(sorted(enforced), findings, strict=True):
                    self.assertTrue(message.startswith(finding.format(package=package)), message)
                unenforced = sorted({"packages/activity", "packages/other"} - enforced)
                self.assertEqual(len(notices), len(unenforced), lines)
                for package, notice in zip(unenforced, notices, strict=True):
                    self.assertTrue(notice.startswith(f"::notice::Bun action budget (not enforced in {package}): "
                                                      f"{finding.format(package=package)}"), notice)
                    self.assertIn(f"| {package} | 1 |\n", summary)
                    self.assertIn(f"- {finding.format(package=package)}", summary)
                counts = ", ".join(f"{package} 1" for package in unenforced)
                one = len(unenforced) == 1
                self.assertIn(f"Bun action budget: {len(unenforced)} UNKNOWN {'notice' if one else 'notices'} outside "
                              f"the packages in {UNKNOWN_FAILS_PACKAGES}, which {'does' if one else 'do'} not fail "
                              f"this check: {counts}", lines)
                self.assertIn("This finding in another package does not." if one
                              else f"These {len(unenforced)} findings in other packages do not.", summary)

    def test_the_package_list_is_read_from_both_revisions(self):
        listed = "# Packages where an UNKNOWN fails.\npackages/activity\n"
        unlisted = "# No package.\n"
        cases = (
            ("listed at both revisions", (listed, listed), {"packages/activity"}),
            ("removed only in the change", (listed, unlisted), {"packages/activity"}),
            ("list deleted in the change", (listed, None), {"packages/activity"}),
            ("added in the change", (None, listed), {"packages/activity"}),
            ("added beside the listed package", (listed, listed + "\npackages/dispatch\n"),
             {"packages/activity", "packages/dispatch"}),
            ("absent from both lists", (unlisted, unlisted), set()),
            ("no list at either revision", (None, None), set()),
        )
        invalid = (("head", (listed, listed + "packages/activity # converted\n"), 3),
                   ("base", ("/packages/other\n" + listed, listed), 1),
                   ("base", (listed + "packages/activity/\n", None), 3))
        with TemporaryDirectory(dir=os.environ.get("TEST_TMPDIR")) as directory, contextlib.chdir(directory):
            subprocess.run(["git", "init", "-q", "--template="], check=True)
            path = Path(UNKNOWN_FAILS_PACKAGES)
            path.parent.mkdir(parents=True)
            trees = {}
            for text in {text for _, lists, *_ in (*cases, *invalid) for text in lists}:
                if text is None:
                    path.unlink(missing_ok=True)
                else:
                    path.write_text(text)
                subprocess.run(["git", "add", "-A", "--", "."], check=True)
                trees[text] = subprocess.check_output(["git", "write-tree"], text=True).strip()
            tracked = {tree: tracked_files(tree) for tree in trees.values()}

            def packages(base_list, head_list):
                revisions = trees[base_list], trees[head_list]
                return unknown_fails_packages(revisions, tuple(tracked[tree] for tree in revisions))

            for shape, lists, expected in cases:
                with self.subTest(shape=shape):
                    self.assertEqual(packages(*lists), expected)
            for side, lists, line in invalid:
                with self.subTest(side=side, line=line), self.assertRaisesRegex(
                        ValueError, f"^{trees[lists[side == 'head']]}:{UNKNOWN_FAILS_PACKAGES}:{line}: "
                                    "expected a package path"):
                    packages(*lists)

        enforced = {"packages/activity"}
        self.assertTrue(enforced_package("packages/activity", enforced))
        self.assertTrue(enforced_package("packages/activity/web", enforced))
        self.assertFalse(enforced_package("packages/activity-web", enforced))
        self.assertFalse(enforced_package("packages", enforced))
        self.assertFalse(enforced_package("packages/other", enforced))

    def test_unknown_findings_outside_the_listed_packages_are_notices(self):
        enforced = {"packages/activity"}
        outside = Unknown("UNKNOWN: base //packages/pi-legion:bun_test: Bun default setters differ",
                          "//packages/pi-legion:bun_test")
        callbacks = UnresolvedCallbacks("UNKNOWN: //packages/dispatch:test: indistinguishable Bun callbacks",
                                        "//packages/dispatch:test")
        failing = {
            "an UNKNOWN in a listed package": Unknown("UNKNOWN: head //packages/activity:bun_test: no registrations",
                                                      "//packages/activity:bun_test"),
            "an UNKNOWN in a package below a listed one": Unknown("UNKNOWN: //packages/activity/web:test: x",
                                                                  "//packages/activity/web:test"),
            "an UNKNOWN about a listed and an unlisted package": Unknown(
                "UNKNOWN: two targets", "//packages/activity:bun_test", "//packages/pi-legion:bun_test"),
            "an UNKNOWN that names no target": Unknown("UNKNOWN: no target"),
            "an UNKNOWN of the run itself": "UNKNOWN: invalid Bun registration receipt manifest",
            "a launch timeout that rose": "//packages/pi-legion:bun_test: --timeout rose from 5000 to 6000 ms",
            "an inherited default that rose": (
                "//packages/pi-legion:bun_test: inherited Bun default rose from 5000 to 6000 ms"),
            "a case budget above its allowance": "//packages/pi-legion:bun_test: Bun row budget 1 is 20000 ms, above",
        }
        for shape, finding in failing.items():
            with self.subTest(shape=shape):
                problems, notices = [], []
                route_findings([outside, finding, callbacks], enforced, problems, notices)
                self.assertEqual((problems, notices), ([finding], [outside, callbacks]))
        with self.subTest(shape="no notices list"):
            problems = []
            route_findings([outside, callbacks], enforced, problems, None)
            self.assertEqual(problems, [outside, callbacks])
        with self.subTest(shape="the list was not read"):
            problems, notices = [], []
            route_findings([outside, callbacks], None, problems, notices)
            self.assertEqual((problems, notices), ([outside, callbacks], []))

        target = "//packages/pi-legion:bun_test"
        marked = list(target_findings(target, ["UNKNOWN: missing base registrations for x", callbacks,
                                               f"{target}: Bun row budget 1 is 20000 ms, above the base allowance"]))
        self.assertIsInstance(marked[0], Unknown)
        self.assertEqual(marked[0].targets, {target})
        self.assertIs(marked[1], callbacks)
        self.assertNotIsInstance(marked[2], Unknown)

        problems = []
        broken = RuleGraph([json.dumps({"type": "RULE", "rule": {
            "name": "//pkg:broken", "ruleClass": "sh_test", "attribute": [
                {"name": "args", "stringListValue": ["--junit"]}]}})])
        self.assertEqual(list(graph_commands(broken, {}, problems, side="head ")), [])
        self.assertEqual(len(problems), 1, problems)
        self.assertIsInstance(problems[0], Unknown)
        self.assertEqual(problems[0].targets, {"//pkg:broken"})

    def skip_if_findings(self, *cases, entry="pkg/phase.test.ts"):
        """Compare one action per case, given as `sources` and receipt `rows` (title, site, budget) per side, with
        one scan for every case. No callback here reaches an import, so every changed path is an input of every row."""
        target, args = "//pkg:test", ["./phase.test.ts"]
        launches = {target: (("pkg", args), ())}

        def receipt(side_rows):
            seen, records = {}, []
            for name, site, limit in side_rows:
                seen[name] = seen.get(name, 0) + 1
                records.append({"entry": entry, "site": list(site), "kind": "row", "name": name, "suite": [],
                                "occurrence": seen[name], "caller": None, "preload": False,
                                "default": 5000, "operand": limit, "timeout": limit})
            return {target: {"format": 2, "target": target, "bun": "1.4.4", "directory": "pkg",
                             "arguments": args, "entries": [entry], "scopes": [],
                             "defaults": [{"entry": entry, "worker": False, "setters": []}], "rows": records}}

        prepared, inputs = [], {}
        for number, (sources, rows) in enumerate(cases):
            prior, head = receipt(rows[0]), receipt(rows[1])
            case_inputs, before_ids, after_ids = syntax_inputs(set(sources[0]), sources[0], sources[1],
                                                               positions=source_positions(prior, head))
            inputs.update({f"{number}:{key}": value for key, value in case_inputs.items()})
            prepared.append((sources, (prior, head), before_ids, after_ids))
        scanned = self.parse(inputs)
        results = []
        for number, (sources, receipts, before_ids, after_ids) in enumerate(prepared):
            graph = phase_fixture_graph(target, entry, args)
            graph.dependencies[target].extend(f"//pkg:{Path(path).name}" for path in sources[0] if path != entry)
            changed = {path for path in sources[0].keys() | sources[1].keys()
                       if sources[0].get(path) != sources[1].get(path)}
            own = {key.removeprefix(f"{number}:"): value for key, value in scanned.items()
                   if key.startswith(f"{number}:")}
            results.append(list(runtime_findings(receipts, (before_ids, launches), (after_ids, launches), own,
                                                 graphs=(graph, graph), changed_paths=changed)))
        return results

    def test_inline_skip_if_with_a_literal_callback_is_a_direct_literal_registration(self):
        entry = "pkg/phase.test.ts"
        # Each shape maps to its case and to the one finding it must give, or None for no finding.
        shapes = {}
        for api in ("test", "it"):
            imports = f'import {{ {api} }} from "bun:test";\nconst hasStore = false;\n'
            # Bun reports an inline skipIf at the closing parenthesis of `skipIf(...)`.
            column = len(f"{api}.skipIf(!hasStore)")
            before = (imports + f'{api}.skipIf(!hasStore)("A", async () => {{ void "slow"; }}, 20000);\n'
                      f'{api}.skipIf(!hasStore)("B", async () => {{ void "fast"; }}, 5000);\n')
            edited = before.replace('void "slow";', 'void "slow"; void "cleanup";')
            sites = [("A", (entry, 3, column), 20000), ("B", (entry, 4, column), 5000)]
            shapes[api, "a callback edit keeps its site"] = (({entry: before}, {entry: edited}), (sites, sites)), None
            if api == "test":
                raised = edited.replace('"fast"; }, 5000)', '"fast"; }, 20000)')
                shapes[api, "each site keeps its own budget"] = (
                    (({entry: before}, {entry: raised}), (sites, [sites[0], ("B", (entry, 4, column), 20000)])),
                    f"{entry}:4:{column}: //pkg:test: Bun case 'B' timeout rose from 5000 ms to 20000 ms")

        # A changed condition under one title with unequal budgets: what each callback runs is the same.
        imports = 'import { test } from "bun:test";\nconst hasStore = false;\n'
        same = (imports + 'test.skipIf(!hasStore)("same", async () => { void "slow"; }, 5000);\n'
                'test.skipIf(!hasStore)("same", async () => { void "fast"; }, 20000);\n')
        condition = same.replace("test.skipIf(!hasStore)", "test.skipIf(hasStore === false)", 1)
        shapes["test", "the condition is not part of the callback"] = (({entry: same}, {entry: condition}), (
            [("same", (entry, 3, 22), 5000), ("same", (entry, 4, 22), 20000)],
            [("same", (entry, 3, 31), 5000), ("same", (entry, 4, 22), 20000)])), None

        results = self.skip_if_findings(*(case for case, _ in shapes.values()))
        for ((api, shape), (_, expected)), findings in zip(shapes.items(), results, strict=True):
            with self.subTest(api=api, shape=shape):
                if expected is None:
                    self.assertEqual(findings, [])
                else:
                    self.assertIn(expected, findings)
                    self.assertFalse([item for item in findings if item.startswith("UNKNOWN:")], findings)

    def test_skip_if_registrations_that_are_not_inline_literals_stay_unresolved(self):
        entry, support = "pkg/phase.test.ts", "pkg/support.ts"
        imports = 'import { test } from "bun:test";\nconst hasStore = false;\n'
        literal = imports + 'test.skipIf(!hasStore)("A", async () => { void "slow"; }, 20000);\n'
        relay = 'import "./support";\n'
        shapes = {
            "a stored skipIf alias": ({entry: imports + 'const storeTest = test.skipIf(!hasStore);\n'
                                       'storeTest("A", async () => { void "slow"; }, 20000);\n'}, (entry, 4, 1)),
            "an identifier callback": ({entry: imports + 'test.skipIf(!hasStore)("A", run, 20000);\n'
                                        'function run() { void "slow"; }\n'}, (entry, 3, 22)),
            "a helper call callback": ({entry: imports + 'test.skipIf(!hasStore)("A", body("slow"), 20000);\n'
                                        'function body(label: string) { return async () => { void label; }; }\n'},
                                       (entry, 3, 22)),
            "an inline literal in an imported module": ({entry: relay, support: literal}, (support, 3, 22)),
        }
        cases = []
        for before, site in shapes.values():
            after = {path: text.replace('"slow"', '"fast"') for path, text in before.items()}
            rows = [("A", site, 20000)]
            cases.append(((before, after), (rows, rows)))
        for shape, findings in zip(shapes, self.skip_if_findings(*cases), strict=True):
            with self.subTest(shape=shape):
                self.assertEqual(len(findings), 1, findings)
                self.assertIsInstance(findings[0], UnresolvedCallbacks)
                self.assertIn(f"UNKNOWN: //pkg:test: indistinguishable Bun callbacks in {entry}", findings[0])


if __name__ == "__main__":
    main()
