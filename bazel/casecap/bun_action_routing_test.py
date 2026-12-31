"""Controls for where an UNKNOWN from the Bun action check fails and where it prints a notice."""

import contextlib
import hashlib
import io
import json
import os
import posixpath
import subprocess
import sys
from collections import defaultdict
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest import TestCase, main, mock
from uuid import uuid4

from bazel_patterns import RuleGraph
from casecap.bun_action_timeouts import (
    UNKNOWN_FAILS_PACKAGES, enforced_package, graph_commands, launch_inputs, route_findings, unknown_fails_packages,
)
from casecap.bun_action_timeouts import main as action_main
from casecap.bun_timeouts import tracked_files
from casecap.capture_bun_registrations_test import write_build_events
from casecap.registrations import Unknown, UnresolvedCallbacks, compare_target


def planted_row(entry, timeout, *, site=None, caller=None):
    """The case "planted" as the recorder writes it, registered at `site` (by default line 2 of the entry)."""
    return {"entry": entry, "kind": "row", "name": "planted", "suite": [], "occurrence": 1,
            "site": site or [entry, 2, 1], "caller": caller, "operand": timeout, "default": 5000,
            "timeout": timeout, "preload": False}


def changed_callback(entry, number):
    """An entry whose one unresolved registration above the default runs a callback whose input changes."""
    return entry, {side: ('import { test } from "bun:test";\ntest("planted", run, 20000);\n'
                          f'function run() {{ void "{side} {number}"; }}\n', [planted_row(entry, 20000)])
                   for side in ("base", "head")}


class BunActionRoutingTest(TestCase):
    def compiler(self):
        return (
            Path(os.environ["TEST_SRCDIR"], os.environ["BUN_TIMEOUT_TYPESCRIPT_RUNFILE"])
            if "BUN_TIMEOUT_TYPESCRIPT_RUNFILE" in os.environ
            else Path(os.environ["BUN_TIMEOUT_TYPESCRIPT"])
        )

    def action_main_runs(self, runs, *, files=None, inputs=None, directories=None):
        """Run the action check's command once per run, in one repository, and return its status, output lines,
        findings and step summary.

        A run gives the list at the base and at the head (None is no list) and, for each target, its entry
        and the entry's source and receipt rows at both revisions:
        {"lists": (base, head), "targets": {label: (entry, {"base": (text, rows), "head": (text, rows)})}}.
        Every run names the same targets. `files` are committed before the first run. `inputs` maps a target
        to its other rule inputs. `directories` maps a target to its Bun directory, by default its entry's."""
        compiler = self.compiler().resolve()
        targets = {label: entry for label, (entry, _) in runs[0]["targets"].items()}

        def launch_of(target, entry):
            """The target's Bun directory and the argument that names its entry from there."""
            directory = (directories or {}).get(target, entry.rpartition("/")[0])
            return directory, f"./{posixpath.relpath(entry, directory or '.')}"

        recorder = {"bazel/bun/registration-mode.sh": "#!/usr/bin/env bash\n",
                    "bazel/bun/registrations.ts": "export {};\n"}
        recorder_digest = hashlib.sha256(b"\0".join(text.encode() for text in recorder.values())).hexdigest()

        def commit(files):
            for path, text in files.items():
                if text is None:
                    Path(path).unlink(missing_ok=True)
                else:
                    Path(path).parent.mkdir(parents=True, exist_ok=True)
                    Path(path).write_text(text)
            subprocess.run(["git", "add", "-A", "--", *files], check=True)
            subprocess.run(["git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
                            "-c", "core.hooksPath=/dev/null", "commit", "-qm", "fixture", "--no-gpg-sign",
                            "--allow-empty"], check=True)
            return subprocess.check_output(["git", "rev-parse", "HEAD"], text=True).strip()

        def bind(bundle, side, ref, run):
            tree = subprocess.check_output(["git", "rev-parse", f"{ref}^{{tree}}"], text=True).strip()
            invocation, registration = str(uuid4()), str(uuid4())
            (bundle / side).mkdir()
            selected, events = {}, {}
            for target, (entry, sides) in run["targets"].items():
                label_digest = hashlib.sha256(target.encode()).hexdigest()
                directory, argument = launch_of(target, entry)
                launch = {"target": target, "bun": "1.4.4", "directory": directory, "arguments": [argument],
                          "entries": [entry]}
                content = json.dumps({**launch, "format": 2, "scopes": [], "rows": sides[side][1],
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
                "name": target, "ruleClass": "sh_test",
                "ruleInput": [f"//{entry.rpartition('/')[0]}:{entry.rpartition('/')[2]}",
                              *(inputs or {}).get(target, ())],
                "attribute": [{"name": "args", "stringListValue": [
                    "$(rlocationpath @bun//:bun)", "members", launch_of(target, entry)[0] or ".", "--junit", "--",
                    "bun", "test", launch_of(target, entry)[1],
                ]}],
            }}) + "\n" for target, entry in targets.items()))
            with contextlib.chdir(root):
                local_compiler = Path("node_modules/typescript/lib/typescript.js")
                local_compiler.parent.mkdir(parents=True)
                local_compiler.symlink_to(compiler)
                subprocess.run(["git", "init", "-q", "--template="], check=True)
                commit({**recorder, "bazel/casecap/bun_timeouts.py": "", "bazel/test-case-exceptions.tsv": "",
                        **(files or {})})
                for number, run in enumerate(runs):
                    self.assertEqual(run["targets"].keys(), targets.keys())
                    base_list, head_list = run["lists"]
                    base = commit({UNKNOWN_FAILS_PACKAGES: base_list,
                                   **{entry: sides["base"][0] for entry, sides in run["targets"].values()}})
                    commit({UNKNOWN_FAILS_PACKAGES: head_list,
                            **{entry: sides["head"][0] for entry, sides in run["targets"].values()}})
                    bundle = Path(directory, f"receipts-{number}")
                    bundle.mkdir()
                    manifest = {"format": 2, "base": bind(bundle, "base", base, run),
                                "head": bind(bundle, "head", "HEAD", run)}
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

    def test_an_unknown_fails_where_its_target_runs_a_listed_package(self):
        """A target outside the list fails on an UNKNOWN about it when its Bun directory or one of its entry files
        is in a listed package. Routing reads both, as well as the target's label: of the three targets here, one
        has both in the listed package, one only its entry file and one only its Bun directory."""
        listed = "# Packages where an UNKNOWN fails.\npackages/activity\n"
        targets = {
            "//packages/elsewhere:test": ("packages/activity/elsewhere-runs.test.ts", None),
            "//packages/entry_only:test": ("packages/activity/entry-only.test.ts", "packages"),
            "//packages/directory_only:test": ("packages/other/directory-only.test.ts", "packages/activity"),
        }
        [(status, lines, findings, summary)] = self.action_main_runs([{"lists": (listed, listed), "targets": {
            target: changed_callback(entry, number) for number, (target, (entry, _)) in enumerate(targets.items())}}],
            directories={target: directory for target, (_, directory) in targets.items() if directory})
        self.assertEqual(len(findings), len(targets), lines)
        for target, (entry, _) in targets.items():
            with self.subTest(target=target):
                prefix = f"UNKNOWN: {target}: indistinguishable Bun callbacks in {entry}"
                self.assertEqual(len([finding for finding in findings if finding.startswith(prefix)]), 1, findings)
        self.assertTrue(status)
        self.assertEqual(([line for line in lines if line.startswith("::notice::")], summary), ([], ""))

    def test_a_target_whose_base_default_cannot_be_read_is_not_compared(self):
        """Without the target's default at the base the check has no sound threshold, so it reports that UNKNOWN and
        compares nothing else in the target, not even a rise. Outside the list the UNKNOWN prints as a notice."""
        listed = "# Packages where an UNKNOWN fails.\npackages/activity\n"
        package, target = "packages/other", "//packages/other:test"
        entry, helper = f"{package}/phase.test.ts", f"{package}/helper.ts"
        head = ('import { setDefaultTimeout } from "bun:test";\nimport { slow } from "./helper";\n'
                'slow("planted", 30000);\n')
        base = (head.replace(", 30000", "")
                + 'if (process.env.NEVER_SET_IN_CI === "1") setDefaultTimeout(5000);\n')

        def rows(budget):
            return [planted_row(entry, budget, site=[helper, 3, 3], caller=[entry, 3, 1])]

        [(status, lines, findings, _)] = self.action_main_runs(
            [{"lists": (listed, listed), "targets": {
                target: (entry, {"base": (base, rows(10000)), "head": (head, rows(30000))})}}],
            files={helper: ('import { test } from "bun:test";\n'
                            "export function slow(name: string, budget = 10000) {\n"
                            "  test(name, async () => {}, budget);\n}\n")},
            inputs={target: [f"//{package}:helper.ts"]})
        unknown = f"UNKNOWN: base {target}: {entry}:4: unsupported dynamic Bun default"
        self.assertEqual(findings, [], lines)
        self.assertFalse(status)
        self.assertEqual([line for line in lines if line.startswith("::notice::")],
                         [f"::notice::Bun action budget (not enforced in {package}): {unknown}"])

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

        specs = [{"lists": lists, "targets": {
            f"//{package}:test": changed_callback(f"{package}/phase.test.ts", number)
            for package in ("packages/activity", "packages/other")}} for number, (lists, _) in enumerate(runs.values())]
        for (shape, (_, enforced)), (status, lines, findings, summary) in zip(
                runs.items(), self.action_main_runs(specs), strict=True):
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

    def test_a_rise_still_fails_beside_an_unknown_default_of_its_target(self):
        """A case registered through a helper rises in a package outside the list. A setDefaultTimeout call the
        check cannot follow makes the target's default an UNKNOWN, which prints as a notice there. The rise
        still fails. Without the rise, the UNKNOWN alone is a notice."""
        listed = "# Packages where an UNKNOWN fails.\npackages/activity\n"
        packages = ("packages/activity", "packages/other")
        base = 'import { setDefaultTimeout } from "bun:test";\nimport { slow } from "./helper";\nslow("planted");\n'
        raised = base.replace('slow("planted")', 'slow("planted", 30000)')
        conditional = 'if (process.env.NEVER_SET_IN_CI === "1") setDefaultTimeout(5000);\n'
        uncalled = "function later() {\n  setDefaultTimeout(5000);\n}\nvoid later;\n"
        # The changed package, its head source and budget, and the line of the default the check cannot follow.
        shapes = {
            "a rise alone": ("packages/other", raised, 30000, None),
            "a rise beside a conditional default": ("packages/other", raised + conditional, 30000, 4),
            "a rise beside a default in an uncalled function": ("packages/other", raised + uncalled, 30000, 5),
            "a conditional default alone": ("packages/other", base + conditional, 10000, 4),
            "a rise beside a conditional default in a listed package": (
                "packages/activity", raised + conditional, 30000, 4),
        }

        def registered(package, head):
            entry, helper = f"{package}/phase.test.ts", f"{package}/helper.ts"

            def rows(budget):
                return [planted_row(entry, budget, site=[helper, 3, 3], caller=[entry, 3, 1])]

            text, budget = head
            return entry, {"base": (base, rows(10000)), "head": (text, rows(budget))}

        runs = [{"lists": (listed, listed), "targets": {
            f"//{package}:test": registered(package, (text, budget) if package == changed else (base, 10000))
            for package in packages}} for changed, text, budget, _ in shapes.values()]
        files = {f"{package}/helper.ts": ('import { test } from "bun:test";\n'
                                          "export function slow(name: string, budget = 10000) {\n"
                                          "  test(name, async () => {}, budget);\n}\n") for package in packages}
        inputs = {f"//{package}:test": [f"//{package}:helper.ts"] for package in packages}
        for (shape, (package, _, budget, default_line)), (status, lines, findings, _) in zip(
                shapes.items(), self.action_main_runs(runs, files=files, inputs=inputs), strict=True):
            with self.subTest(shape=shape):
                target = f"//{package}:test"
                expected = [f"{target}: Bun case budget 1 is 30000 ms, above the base allowance of 10000 ms "
                            "(1 head and 1 base above 5000 ms)"] if budget > 10000 else []
                notices = [line for line in lines if line.startswith("::notice::")]
                if default_line is not None:
                    unknown = (f"UNKNOWN: head {target}: {package}/phase.test.ts:{default_line}: "
                               "unsupported dynamic Bun default")
                    if package == "packages/activity":
                        expected.insert(0, unknown)
                    else:
                        self.assertEqual(notices, [f"::notice::Bun action budget (not enforced in {package}): "
                                                   f"{unknown}"])
                self.assertEqual(findings, expected, lines)
                self.assertEqual(bool(status), bool(expected))

    def test_a_definite_finding_that_starts_with_unknown_still_fails(self):
        """The check tells an UNKNOWN by its kind, not by its text. A root entry file named UNKNOWN that Bun selects
        with no registrations gives a definite finding whose text starts with "UNKNOWN:". It fails outside the
        listed packages and prints no notice."""
        listed = "# Packages where an UNKNOWN fails.\npackages/activity\n"
        entry = "UNKNOWN"
        source = 'import { test } from "bun:test";\ntest("planted", async () => {}, 10000);\n'
        [(status, lines, findings, _)] = self.action_main_runs([{"lists": (listed, listed), "targets": {
            "//:test": (entry, {"base": (source, [planted_row(entry, 10000)]), "head": (source, [])})}}])
        self.assertEqual(findings, ["UNKNOWN: Bun selected an entry with no registrations in //:test"], lines)
        self.assertTrue(status)
        self.assertFalse([line for line in lines if line.startswith("::notice::")], lines)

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

        # compare_target marks each UNKNOWN it returns as about its target. Every other finding is definite, also
        # when its text starts with "UNKNOWN:".
        target, entry, other = "//:test", "UNKNOWN", "other.test.ts"

        def receipt(rows):
            return {"format": 2, "target": target, "bun": "1.4.4", "directory": "", "arguments": [],
                    "entries": [entry, other], "scopes": [], "rows": rows,
                    "defaults": [{"entry": path, "worker": False, "setters": []} for path in (entry, other)]}

        zero, = compare_target(receipt([]), receipt([planted_row(entry, 20000), planted_row(other, 20000)]), 5000)
        empty, missing = compare_target(
            receipt([planted_row(other, 20000)]), receipt([planted_row(other, 20000)]), 5000)
        for unknown in (zero, missing):
            self.assertIsInstance(unknown, Unknown)
            self.assertEqual(unknown.targets, {target})
        self.assertEqual(empty, f"UNKNOWN: Bun selected an entry with no registrations in {target}")
        self.assertNotIsInstance(empty, Unknown)

        problems = []
        broken = RuleGraph([json.dumps({"type": "RULE", "rule": {
            "name": "//pkg:broken", "ruleClass": "sh_test", "attribute": [
                {"name": "args", "stringListValue": ["--junit"]}]}})])
        self.assertEqual(list(graph_commands(broken, {}, problems, side="head ")), [])
        self.assertEqual(len(problems), 1, problems)
        self.assertIsInstance(problems[0], Unknown)
        self.assertEqual(problems[0].targets, {"//pkg:broken"})

    def test_a_bun_test_run_outside_bun_test_is_an_unknown_where_it_runs(self):
        """A test rule whose Bun runner runs `bun test` without JUnit, as a bun_script_test can, records no receipts.
        The check reports an UNKNOWN about it, which routes by the rule's Bun directory. It follows the package
        scripts the command names, through other scripts and their pre and post scripts, past Bun's options. A rule
        whose command runs no `bun test`, also one whose script only names it, is no finding."""
        manifest = {"packages/activity/package.json": json.dumps({"scripts": {
            "unit": "bun test ./phase.test.ts", "both": "biome check . && bun test", "lint": "biome check .",
            "ci": "bun run unit", "deep": "bun run --silent ci", "short": "bun unit", "env": "CI=1 env -i bun test",
            "piped": "bun --bun test 2>&1 | tee out.txt", "precheck": "bun test", "check": "biome check .",
            "postpack": "cd web; bun test", "pack": "true", "broken": "bun test 'unclosed",
            "mention": 'echo "use bun test later"', "loop": "bun run loop", "files": "bun run perf/preview.ts",
            "tool": "bun x tsgo && bun test-results.ts", "comment": "biome check . # bun test later"}})}

        def rule(name, command):
            return json.dumps({"type": "RULE", "rule": {"name": name, "ruleClass": "sh_test", "attribute": [
                {"name": "args", "stringListValue": [
                    "$(rlocationpath @bun//:bun)", "members", "packages/activity", "--", *command]}]}})

        runs = {"//packages/other:direct": ["bun", "test", "./phase.test.ts"],
                "//packages/other:unit": ["bun", "run", "unit"], "//packages/other:both": ["bun", "run", "both"],
                "//packages/other:bun_option": ["bun", "--bun", "test"],
                "//packages/other:run_option": ["bun", "run", "--silent", "unit"],
                "//packages/other:script_word": ["bun", "unit"], "//packages/other:chain": ["bun", "run", "ci"],
                "//packages/other:deep_chain": ["bun", "run", "deep"],
                "//packages/other:short": ["bun", "run", "short"],
                "//packages/other:assignments": ["bun", "run", "env"],
                "//packages/other:piped": ["bun", "run", "piped"],
                "//packages/other:pre": ["bun", "run", "check"], "//packages/other:post": ["bun", "run", "pack"],
                "//packages/other:unreadable": ["bun", "run", "broken"]}
        quiet = {"//packages/other:lint": ["bun", "run", "lint"], "//packages/other:types": ["bun", "x", "tsgo"],
                 "//packages/other:mention": ["bun", "run", "mention"], "//packages/other:loop": ["bun", "run", "loop"],
                 "//packages/other:file": ["bun", "run", "files"], "//packages/other:tool": ["bun", "run", "tool"],
                 "//packages/other:comment": ["bun", "run", "comment"],
                 "//packages/other:no_script": ["bun", "run", "test"],
                 "//packages/other:missing": ["bun", "run", "absent"]}
        graph = RuleGraph([rule(name, command) for name, command in (runs | quiet).items()])
        problems, places = [], defaultdict(set)
        self.assertEqual(list(graph_commands(graph, manifest, problems, side="head ", places=places)), [])
        self.assertEqual(sorted(target for problem in problems for target in problem.targets), sorted(runs), problems)
        for problem in problems:
            self.assertIsInstance(problem, Unknown)
            self.assertIn("runs bun test without JUnit", problem)
        self.assertEqual(places, {name: {"packages/activity"} for name in runs})
        for enforced, failing in (({"packages/activity"}, problems), ({"packages/dispatch"}, [])):
            with self.subTest(enforced=enforced):
                routed, notices = [], []
                route_findings(problems, enforced, routed, notices, places)
                self.assertEqual(routed, failing)
                self.assertEqual(len(routed) + len(notices), len(runs))

        # Only the head graph reports such a rule, once: the base's copy adds nothing, and a change that removes the
        # rule must not fail for it.
        junit = json.dumps({"type": "RULE", "rule": {"name": "//packages/other:junit", "ruleClass": "sh_test",
                                                     "attribute": [{"name": "args", "stringListValue": [
                                                         "$(rlocationpath @bun//:bun)", "members", "packages/other",
                                                         "--junit", "--", "bun", "test"]}]}})
        both = RuleGraph([junit, rule("//packages/other:direct", runs["//packages/other:direct"])])
        for side, expected in (("base", []), ("head", ["//packages/other:direct"])):
            with self.subTest(side=side):
                problems, places = [], defaultdict(set)
                commands, unknown = launch_inputs(both, manifest, problems, side, places)
                self.assertEqual((list(commands), unknown), (["//packages/other:junit"], set()))
                self.assertEqual([target for problem in problems for target in problem.targets], expected, problems)
                self.assertEqual(places, {"//packages/other:junit": {"packages/other"},
                                          **{name: {"packages/activity"} for name in expected}})


if __name__ == "__main__":
    main()
