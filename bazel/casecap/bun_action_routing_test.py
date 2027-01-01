"""Controls for where an UNKNOWN from the Bun action check fails and where it prints a notice."""

import contextlib
import hashlib
import io
import json
import os
import posixpath
import subprocess
import sys
import zlib
from collections import defaultdict
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest import TestCase, main, mock
from uuid import uuid4

from bazel_patterns import RuleGraph
from casecap.ast_server_test_helper import serve_ast_answers
from casecap.bun_action_timeouts import (
    UNKNOWN_FAILS_PACKAGES, enforced_package, graph_commands, launch_inputs, route_findings, unknown_fails_packages,
)
from casecap.bun_action_timeouts import main as action_main
from casecap.bun_timeouts import GitRevisions
from casecap.capture_bun_registrations_test import write_build_events
from casecap.registrations import Unknown, UnresolvedCallbacks, compare_target


def setUpModule():
    serve_ast_answers("casecap.bun_action_timeouts", "bun-action-timeout-ast.cjs")


SIGNATURE = b"Fixture <fixture@example.invalid> 0 +0000"


def write_history(revisions):
    """Write `revisions` as one line of commits in a new repository in the working directory and return the
    commit and tree ids of each. A revision maps each path it changes to its text, or to None to remove it.

    It writes the objects as Git stores them, with no git process. A commit made with `git add` and `git commit`
    took three processes, each of which can take a second to start on a loaded machine, and this module writes
    about forty revisions. test_the_fixture_history_is_what_git_writes compares it with git."""
    git = Path(".git")
    (git / "refs").mkdir(parents=True)

    def store(kind, body):
        data = b"%s %d\0%s" % (kind, len(body), body)
        oid = hashlib.sha1(data).hexdigest()
        path = git / "objects" / oid[:2] / oid[2:]
        if not path.exists():
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(zlib.compress(data))
        return oid

    def tree(directory):
        # Git sorts the entries by name, and a directory's name as if it ended with "/".
        entries = sorted((name.encode() + b"/" * isinstance(value, dict), name, value)
                         for name, value in directory.items())
        return store(b"tree", b"".join(
            b"%s %s\0" % (b"40000" if isinstance(value, dict) else b"100644", name.encode())
            + bytes.fromhex(tree(value) if isinstance(value, dict) else store(b"blob", value))
            for _, name, value in entries))

    files, history, parent = {}, [], b""
    for changes in revisions:
        for path, text in changes.items():
            if text is None:
                files.pop(path, None)
            else:
                files[path] = text.encode()
        root = {}
        for path, data in files.items():
            *directories, name = path.split("/")
            node = root
            for directory in directories:
                node = node.setdefault(directory, {})
            node[name] = data
        tree_id = tree(root)
        commit = store(b"commit", b"tree %s\n%sauthor %s\ncommitter %s\n\nfixture\n"
                       % (tree_id.encode(), parent, SIGNATURE, SIGNATURE))
        parent = b"parent %s\n" % commit.encode()
        history.append((commit, tree_id))
    # A detached HEAD is the commit id in .git/HEAD (gitrepository-layout).
    (git / "HEAD").write_text(f"{history[-1][0]}\n")
    return history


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

# A helper that registers a case through a parameter, so its budget is no literal at the call.
HELPER = ('import { test } from "bun:test";\n'
          "export function slow(name: string, budget = 10000) {\n"
          "  test(name, async () => {}, budget);\n}\n")


class BunActionRoutingTest(TestCase):
    def compiler(self):
        return (
            Path(os.environ["TEST_SRCDIR"], os.environ["BUN_TIMEOUT_TYPESCRIPT_RUNFILE"])
            if "BUN_TIMEOUT_TYPESCRIPT_RUNFILE" in os.environ
            else Path(os.environ["BUN_TIMEOUT_TYPESCRIPT"])
        )

    def action_main_runs(self, runs, *, files=None, inputs=None, directories=None, extra_rules=()):
        """Run the action check's command once per run, in one repository, and return its status, output lines,
        findings and step summary.

        A run gives the list at the base and at the head (None is no list) and, for each target, its entry
        and the entry's source and receipt rows at both revisions:
        {"lists": (base, head), "targets": {label: (entry, {"base": (text, rows), "head": (text, rows)})}}.
        A run's optional "files" maps "base" and "head" to other paths and their text at that revision.
        Every run names the same targets. `files` are committed before the first run. `inputs` maps a target
        to its other rule inputs. `directories` maps a target to its Bun directory, by default its entry's.
        `extra_rules` are other rules of both graphs, as the graph file holds them. The base and head commits of
        every run are written before the first run, and HEAD moves to the head commit of each run before the
        check reads it."""
        compiler = self.compiler().resolve()
        targets = {label: entry for label, (entry, _) in runs[0]["targets"].items()}

        def launch_of(target, entry):
            """The target's Bun directory and the argument that names its entry from there."""
            directory = (directories or {}).get(target, entry.rpartition("/")[0])
            return directory, f"./{posixpath.relpath(entry, directory or '.')}"

        recorder = {"bazel/bun/registration-mode.sh": "#!/usr/bin/env bash\n",
                    "bazel/bun/registrations.ts": "export {};\n"}
        recorder_digest = hashlib.sha256(b"\0".join(text.encode() for text in recorder.values())).hexdigest()

        def bind(bundle, side, tree, run):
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
            }}) + "\n" for target, entry in targets.items()) + "".join(
                json.dumps({"type": "RULE", "rule": rule}) + "\n" for rule in extra_rules))
            with contextlib.chdir(root):
                local_compiler = Path("node_modules/typescript/lib/typescript.js")
                local_compiler.parent.mkdir(parents=True)
                local_compiler.symlink_to(compiler)
                revisions = [{**recorder, "bazel/casecap/bun_timeouts.py": "", "bazel/test-case-exceptions.tsv": "",
                              **(files or {})}]
                for run in runs:
                    self.assertEqual(run["targets"].keys(), targets.keys())
                    revisions.extend({UNKNOWN_FAILS_PACKAGES: listed, **run.get("files", {}).get(side, {}),
                                      **{entry: sides[side][0] for entry, sides in run["targets"].values()}}
                                     for side, listed in zip(("base", "head"), run["lists"], strict=True))
                commits = write_history(revisions)[1:]
                for number, run in enumerate(runs):
                    (base, base_tree), (head, head_tree) = commits[2 * number:2 * number + 2]
                    # A detached HEAD is the commit id in .git/HEAD (gitrepository-layout).
                    Path(".git/HEAD").write_text(f"{head}\n")
                    bundle = Path(directory, f"receipts-{number}")
                    bundle.mkdir()
                    manifest = {"format": 2, "base": bind(bundle, "base", base_tree, run),
                                "head": bind(bundle, "head", head_tree, run)}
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

    def test_a_git_process_that_ends_during_the_comparison_fails_the_run(self):
        """The comparison of a target outside the list reads an imported helper after the check lists the changed
        paths. When git ends before that read, the check fails the run in every package, as it did when a git
        command failed, and prints no notice. An UNKNOWN about the target would only print a notice here. The first
        run, with git left running, is the control: it fails nothing. After each run the check has waited for its
        git process and closed both of its pipes."""
        listed = "# Packages where an UNKNOWN fails.\npackages/activity\n"
        package, target = "packages/other", "//packages/other:test"
        entry, helper = f"{package}/phase.test.ts", f"{package}/helper.ts"
        source = 'import { test } from "bun:test";\nimport { slow } from "./helper";\nslow("planted");\n'
        rows = [planted_row(entry, 10000, site=[helper, 3, 3], caller=[entry, 3, 1])]
        run = {"lists": (listed, listed), "targets": {target: (entry, {
            "base": (source, rows), "head": (source + "// changed\n", rows)})}}
        changed, calls = GitRevisions.changed, []

        def changed_then_end(git, base, head):
            result = changed(git, base, head)
            calls.append((git, git.process))
            if len(calls) == 2:
                git.process.kill()
                git.process.wait()
            return result

        with mock.patch.object(GitRevisions, "changed", changed_then_end):
            control, ended = self.action_main_runs(
                [run, run], inputs={target: [f"//{package}:helper.ts"]},
                files={helper: HELPER})
        self.assertEqual(len(calls), 2)
        (status, lines, findings, _), notice = control, (
            f"::notice::Bun action budget (not enforced in {package}): UNKNOWN: {target}: indistinguishable Bun "
            f"callbacks in {entry} have unequal or above-default timeouts and their inputs changed.")
        self.assertEqual((status, findings), (False, []), lines)
        self.assertEqual([line[:len(notice)] for line in lines if line.startswith("::notice::")], [notice])
        status, lines, findings, _ = ended
        self.assertEqual((status, findings), (True, [f"UNKNOWN: git cat-file ended before it read HEAD:{helper}"]),
                         lines)
        self.assertEqual([line for line in lines if line.startswith("::notice::")], [])
        for git, process in calls:
            self.assertIsNone(git.process)
            self.assertIsNotNone(process.returncode)
            self.assertTrue(process.stdin.closed)
            self.assertTrue(process.stdout.closed)

    def test_each_revision_is_read_at_that_revision(self):
        """The check reads each revision's package scripts, recorder and imported sources at that revision.

        - A change that adds `bun test` to the package script a rule runs without JUnit is reported, and the same
          rule with the script unchanged is not: the head's scripts are read at the head.
        - A change that edits the recorder compares receipts that the base's recorder captured, and fails nothing
          while the base holds the receipt driver. Without the driver at the base the check reads the recorder at
          the head, and the receipts no longer match it.
        - The comparison of a listed target reads the helper that the base's callbacks run, which the change
          deletes. The two head registrations keep the default, and the base ones had 5000 and 20000 ms: only the
          base's helper, read at the base where it exists, ties the 20000 ms budget to the changed input, and the
          check reports that it cannot tell the registrations apart. Read at the head, the helper would end the
          comparison with an UNKNOWN that names the missing path."""
        listed = "# Packages where an UNKNOWN fails.\npackages/activity\n"
        quiet, entry = "//packages/quiet:test", "packages/quiet/phase.test.ts"
        source = 'import { test } from "bun:test";\ntest("planted", async () => {}, 1000);\n'
        sides = {side: (source, [planted_row(entry, 1000)]) for side in ("base", "head")}
        script = "packages/activity/package.json"
        runner = {"name": "//tools/runs:unit", "ruleClass": "sh_test", "attribute": [{
            "name": "args", "stringListValue": ["$(rlocationpath @bun//:bun)", "members", "packages/activity", "--",
                                                "bun", "run", "unit"]}]}
        driver, registrations = "bazel/casecap/capture_bun_registrations.py", "bazel/bun/registrations.ts"
        scripts = {"biome": json.dumps({"scripts": {"unit": "biome check ."}}),
                   "bun test": json.dumps({"scripts": {"unit": "biome check . && bun test"}})}
        runs = {
            "a script that gains bun test": {"base": {script: scripts["biome"]}, "head": {script: scripts["bun test"]}},
            "a script that stays the same": {"base": {script: scripts["biome"]}, "head": {script: scripts["biome"]}},
            "a recorder edit beside the driver": {"base": {registrations: "export {};\n"},
                                                  "head": {registrations: "export { changed };\n"}},
            "a recorder edit with no driver at the base": {
                "base": {driver: None, registrations: "export {};\n"},
                "head": {driver: None, registrations: "export { changed };\n"}},
        }
        results = self.action_main_runs(
            [{"lists": (listed, listed), "targets": {quiet: (entry, sides)}, "files": files} for files in runs.values()],
            files={script: scripts["biome"], driver: "# driver\n"}, extra_rules=[runner])
        expected = {
            "a script that gains bun test": ["UNKNOWN: head //tools/runs:unit: runs bun test without JUnit, so this "
                                             "check records and compares none of its timeouts"],
            "a script that stays the same": [],
            "a recorder edit beside the driver": [],
            "a recorder edit with no driver at the base": [
                "UNKNOWN: base Bun registration receipt does not identify the trusted recorder"],
        }
        for (shape, _), (status, lines, findings, _) in zip(runs.items(), results, strict=True):
            with self.subTest(shape=shape):
                self.assertEqual(findings, expected[shape], lines)
                self.assertEqual(bool(status), bool(expected[shape]))

        package, target = "packages/activity", "//packages/activity:test"
        entry, helper = f"{package}/phase.test.ts", f"{package}/helper.ts"
        source = ('import { test } from "bun:test";\nimport { slow } from "./helper";\n'
                  'slow("planted");\nslow("planted");\n')

        def rows(*budgets):
            return [{**planted_row(entry, budget, site=[helper, 3, 3], caller=[entry, 3 + index, 1]),
                     "occurrence": 1 + index} for index, budget in enumerate(budgets)]

        [(status, lines, findings, _)] = self.action_main_runs(
            [{"lists": (listed, listed), "targets": {target: (entry, {
                "base": (source, rows(5000, 20000)), "head": (source, rows(5000, 5000))})},
              "files": {"base": {helper: HELPER}, "head": {helper: None}}}],
            inputs={target: [f"//{package}:helper.ts"]})
        self.assertEqual(findings, [f"UNKNOWN: {target}: indistinguishable Bun case registrations for 'planted' in "
                                    f"{entry} have unequal or above-default timeouts and their inputs changed. Use "
                                    "direct literal callbacks whose inputs can be verified."], lines)

    def test_a_changed_rule_input_that_no_scanned_source_holds_reaches_the_comparison(self):
        """The check compares the two revisions' files to find the inputs a change touched. Here the entry's text and
        its above-default registration stay the same, and only a data file that its callback reads changes, so the
        callback may run differently: that is an UNKNOWN. With the data file unchanged there is no finding."""
        listed = "# Packages where an UNKNOWN fails.\npackages/activity\n"
        target, entry = "//packages/activity:test", "packages/activity/phase.test.ts"
        data = "packages/activity/data.json"
        source = ('import { test } from "bun:test";\nimport data from "./data.json";\ntest("planted", run, 20000);\n'
                  "function run() { void data; }\n")
        sides = {side: (source, [planted_row(entry, 20000, site=[entry, 3, 1])]) for side in ("base", "head")}
        runs = {"changed": ('{"n": 1}\n', '{"n": 2}\n'), "unchanged": ('{"n": 3}\n', '{"n": 3}\n')}
        results = self.action_main_runs([
            {"lists": (listed, listed), "targets": {target: (entry, sides)},
             "files": {"base": {data: before}, "head": {data: after}}} for before, after in runs.values()],
            inputs={target: ["//packages/activity:data.json"]})
        for shape, (status, lines, findings, _) in zip(runs, results, strict=True):
            with self.subTest(shape=shape):
                self.assertIn("Bun registrations: compared 1 base and 1 head receipts", lines)
                if shape == "changed":
                    self.assertEqual(len(findings), 1, lines)
                    self.assertTrue(findings[0].startswith(
                        f"UNKNOWN: {target}: indistinguishable Bun callbacks in {entry} have unequal or "
                        "above-default timeouts and their inputs changed."), findings)
                else:
                    self.assertEqual(findings, [], lines)
                self.assertEqual(bool(status), shape == "changed")

    def test_unresolved_callbacks_fail_only_in_the_listed_packages(self):
        listed = "# Packages where an UNKNOWN fails.\npackages/activity\n"
        unlisted = "# No package.\n"
        finding = ("UNKNOWN: //{package}:test: indistinguishable Bun callbacks in {package}/phase.test.ts have "
                   "unequal or above-default timeouts and their inputs changed.")
        # Activity stays on the base list in the first two runs, so removing it or the list in the change does not
        # stop it failing.
        runs = {
            "Activity listed at the base and removed in the change": ((listed, unlisted), {"packages/activity"}),
            "Activity listed at the base and the list deleted in the change": ((listed, None), {"packages/activity"}),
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
        with (TemporaryDirectory(dir=os.environ.get("TEST_TMPDIR")) as directory, contextlib.chdir(directory),
              GitRevisions() as git):
            texts = list({text for _, lists, *_ in (*cases, *invalid) for text in lists})
            history = write_history([{UNKNOWN_FAILS_PACKAGES: text} for text in texts])
            trees = {text: tree for text, (_, tree) in zip(texts, history, strict=True)}
            tracked = {tree: git.tracked(tree) for tree in trees.values()}

            def packages(base_list, head_list):
                revisions = trees[base_list], trees[head_list]
                return unknown_fails_packages(revisions, tuple(tracked[tree] for tree in revisions), git.files)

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
        scripts the command names, through other scripts and their pre and post scripts, past Bun's options, past
        the words of a command that runs the rest, and into quoted words and backquotes. It reads more than runs
        rather than less, so a quoted mention counts. A rule whose command runs no `bun test`, also one whose script
        names it in a comment, is no finding."""
        wrapped = {"cross_env": "cross-env NODE_ENV=test bun test", "timeout": "timeout 600 bun test",
                   "nice": "nice -n 5 bun test", "env_unset": "env -u CI bun test", "env_split": "env -S 'bun test'",
                   "shell": "sh -c 'bun test'", "dotenv": "dotenv -- bun test", "xvfb": "xvfb-run bun test",
                   "hash": "echo a#b; bun test", "backquotes": "echo `bun test`", "subshell": "(cd web && bun test)",
                   "if": "if true; then bun test; fi", "exec": "bun exec 'bun test'", "cwd": "bun --cwd web test",
                   "continued": "bun \\\n  test", "mention": 'echo "use bun test later"',
                   "wrapped_script": "cross-env CI=1 bun run unit", "quoted_script": 'sh -c "bun run unit"'}
        manifest = {"packages/activity/package.json": json.dumps({"scripts": {
            "unit": "bun test ./phase.test.ts", "both": "biome check . && bun test", "lint": "biome check .",
            "ci": "bun run unit", "deep": "bun run --silent ci", "short": "bun unit", "env": "CI=1 env -i bun test",
            "piped": "bun --bun test 2>&1 | tee out.txt", "precheck": "bun test", "check": "biome check .",
            "postpack": "cd web; bun test", "pack": "true", "broken": "bun test 'unclosed",
            "loop": "bun run loop", "files": "bun run perf/preview.ts", "tool": "bun x tsgo && bun test-results.ts",
            "comment": "biome check . # bun test later", "quoted_comment": "sh -c 'biome check . # bun test'",
            "assigned": "x=bun test", "quoted_loop": 'sh -c "bun run quoted_loop"', **wrapped}})}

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
                "//packages/other:unreadable": ["bun", "run", "broken"],
                **{f"//packages/other:{name}": ["bun", "run", name] for name in wrapped}}
        quiet = {"//packages/other:lint": ["bun", "run", "lint"], "//packages/other:types": ["bun", "x", "tsgo"],
                 "//packages/other:loop": ["bun", "run", "loop"], "//packages/other:file": ["bun", "run", "files"],
                 "//packages/other:tool": ["bun", "run", "tool"],
                 "//packages/other:comment": ["bun", "run", "comment"],
                 "//packages/other:quoted_comment": ["bun", "run", "quoted_comment"],
                 "//packages/other:assigned": ["bun", "run", "assigned"],
                 "//packages/other:quoted_loop": ["bun", "run", "quoted_loop"],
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

    def test_the_fixture_history_is_what_git_writes(self):
        """write_history writes the objects that git writes for the same history: `git fast-import` gives the same
        commit ids, the commits hold the tree ids it returns, and `git fsck --strict` finds nothing wrong. The names
        sort differently by name alone and by Git's order, and a removal empties a directory.

        git imports the history into the repository that write_history wrote, in a pack beside the loose objects,
        so the control takes two git processes. fsck reads every loose object, also one that the pack holds too."""
        revisions = [{"a.txt": "one\n", "dir/sub/b.ts": "two\n", "dir-x": "three\n", "dir.txt": "", "UNKNOWN": "4\n"},
                     {"dir/sub/b.ts": None, "dir/c.ts": "five\n"},
                     {"dir/c.ts": None, "a.txt": None, "added/nested/g.ts": "six\n"}]
        stream = bytearray()
        for mark, changes in enumerate(revisions, 1):
            stream += b"commit refs/heads/fixture\nmark :%d\ncommitter %s\ndata 8\nfixture\n" % (mark, SIGNATURE)
            for path, text in changes.items():
                data = (text or "").encode()
                stream += (b"D %s\n" % path.encode() if text is None
                           else b"M 100644 inline %s\ndata %d\n%s\n" % (path.encode(), len(data), data))
        with TemporaryDirectory(dir=os.environ.get("TEST_TMPDIR")) as directory, contextlib.chdir(directory):
            history = write_history(revisions)
            trees = [zlib.decompress(Path(".git/objects", commit[:2], commit[2:]).read_bytes())
                     .split(b"\0", 1)[1].split(b"\n", 1)[0].removeprefix(b"tree ").decode()
                     for commit, _ in history]
            subprocess.run(["git", "fast-import", "--quiet", "--export-marks=marks"],
                           input=bytes(stream), check=True)
            subprocess.run(["git", "fsck", "--strict", "--no-progress"], check=True, capture_output=True)
            marks = dict(line.split() for line in Path("marks").read_text().splitlines())
        self.assertEqual([commit for commit, _ in history], [marks[f":{mark}"] for mark in range(1, 4)])
        self.assertEqual([tree for _, tree in history], trees)


if __name__ == "__main__":
    main()
