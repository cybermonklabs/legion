"""Controls for where an UNKNOWN from the Bun action check fails and where it prints a notice."""

import contextlib
import hashlib
import io
import json
import os
import subprocess
import sys
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest import TestCase, main, mock
from uuid import uuid4

from bazel_patterns import RuleGraph
from casecap.bun_action_timeouts import (
    UNKNOWN_FAILS_PACKAGES, enforced_package, graph_commands, route_findings, target_findings, unknown_fails_packages,
)
from casecap.bun_action_timeouts import main as action_main
from casecap.bun_timeouts import tracked_files
from casecap.capture_bun_registrations_test import write_build_events
from casecap.registrations import Unknown, UnresolvedCallbacks


class BunActionRoutingTest(TestCase):
    def compiler(self):
        return (
            Path(os.environ["TEST_SRCDIR"], os.environ["BUN_TIMEOUT_TYPESCRIPT_RUNFILE"])
            if "BUN_TIMEOUT_TYPESCRIPT_RUNFILE" in os.environ
            else Path(os.environ["BUN_TIMEOUT_TYPESCRIPT"])
        )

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


if __name__ == "__main__":
    main()
