#!/usr/bin/env python3
"""Isolated diagnostic controls, not a real Bazel/Bun cancellation proof."""
import argparse
import copy
from datetime import datetime, timezone
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import socket
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

sys.dont_write_bytecode = True
HERE = Path(__file__).resolve().parent


def load(name, filename):
    spec = importlib.util.spec_from_file_location(name, HERE / filename)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


diag = load("pi_diagnostics_controls", "pi-ownership-diagnostics.py")
pilot = load("pi_diagnostic_pilot_controls", "pi-ownership-pilot.py")


def declaration(label=diag.LABEL, configurations=("aarch64-opt", "other-fastbuild")):
    document = {"targets": [{"id": 1, "label": label}], "configuration": [],
                "artifacts": [], "pathFragments": [], "actions": []}
    fragments = {}
    for configuration_id, configuration in enumerate(configurations, 1):
        document["configuration"].append({"id": configuration_id})
        output_ids = []
        for name in ("test.log", "test.xml", "test.cache_status", "test.outputs"):
            parts = ["bazel-out", configuration, "testlogs", *diag.public_label(label), name]
            parent = None
            for index, part in enumerate(parts):
                key = tuple(parts[:index + 1])
                if key not in fragments:
                    fragment = {"id": len(fragments) + 1, "label": part}
                    if parent is not None:
                        fragment["parentId"] = parent
                    fragments[key] = fragment["id"]
                    document["pathFragments"].append(fragment)
                parent = fragments[key]
            artifact = {"id": len(document["artifacts"]) + 1, "pathFragmentId": parent}
            if name == "test.outputs":
                artifact["isTreeArtifact"] = True
            document["artifacts"].append(artifact)
            output_ids.append(artifact["id"])
        document["actions"].append({"mnemonic": "TestRunner", "targetId": 1,
                                    "configurationId": configuration_id, "outputIds": output_ids})
    return document


class FilesystemControls(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="pi-diagnostic-control-",
                                               dir=os.environ.get("TEST_TMPDIR") or os.environ["TMPDIR"])
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.execution = self.root / "execution"
        self.execution.mkdir()
        self.out = self.root / "artifact"
        self.state = self.root / "private"
        self.query = self.out / "pre-test/aquery.json"
        self.query.parent.mkdir(parents=True)
        self.document = declaration()
        self.query.write_text(json.dumps(self.document))
        self.actions = diag.declared_actions(self.document, diag.LABEL)
        self.diagnostic = self.out / "ownership/diagnostic-only"
        self.common = ["--out", str(self.out), "--state", str(self.state)]

    def cli(self, operation, *arguments):
        return subprocess.run([sys.executable, "-B", str(HERE / "pi-ownership-diagnostics.py"),
                               operation, *self.common, *map(str, arguments)],
                              capture_output=True, text=True, timeout=15)

    def bind(self):
        done = self.cli("bind", "--execution-root", self.execution)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(done.stdout, "")

    def populate(self):
        for index, action in enumerate(self.actions):
            outputs = action["outputs"]
            log = self.execution / outputs["test.log"]["path"]
            log.parent.mkdir(parents=True)
            log.write_bytes(f"partial-native-log-{index}\n".encode())
            tree = self.execution / outputs["test.outputs"]["path"]
            report = tree / "bun/packages/pi-envoy/test.xml.run"
            report.parent.mkdir(parents=True)
            report.write_text('{"label":"//packages/pi-envoy:bun_test"}\n')
            (tree / "services-lifecycle.jsonl").write_text('{"part":"launch"}\n')
            (tree / "services-start.jsonl").write_text('{"part":"launch"}\n')
            (tree / "nats-4222.log").write_text("NATS partial log\n")
            fixture = "legion-nats-test-11111111-2222-4333-8444-555555555555"
            (tree / (fixture + ".log")).write_text("native fixture partial log\n")
            (tree / (fixture + ".receipt.json")).write_text('{"readiness":"pending"}\n')

    def manifest(self, final=False):
        name = "partial-native-final.json" if final else "partial-native-exit.json"
        return json.loads((self.diagnostic / name).read_text())

    def retained(self, manifest):
        return [row for action in manifest["actions"] for row in action["files"] if row["status"] != "UNKNOWN"]

    def test_declared_non_k8_configurations_survive_without_any_testresult(self):
        self.populate()
        self.bind()
        for bep in (None, '{"id":{"testResult":', '{"id":{"aborted":{}},"aborted":{}}\n'):
            with self.subTest(bep=bep):
                if bep is not None:
                    (self.out / "bep.json").write_text(bep)
                done = self.cli("collect", "--status", 130)
                self.assertEqual(done.returncode, 130)
                self.assertEqual(done.stdout, "")
                self.assertEqual(done.stderr, "")
                manifest = self.manifest()
                self.assertEqual(manifest["verdict"], "UNKNOWN")
                self.assertEqual(manifest["original_status"], 130)
                self.assertFalse(manifest["bep_dependency"])
                self.assertEqual(manifest["collection"], "PARTIAL")
                self.assertEqual([action["configuration_id"] for action in manifest["actions"]], ["1", "2"])
                self.assertEqual(len(self.retained(manifest)), 14)
                for row in self.retained(manifest):
                    raw = (self.diagnostic / manifest["snapshot"] / row["file"]).read_bytes()
                    self.assertEqual(row["sha256"], hashlib.sha256(raw).hexdigest())
                    self.assertEqual(row["bytes"], len(raw))
                self.assertFalse((self.out / "testlogs").exists())
                self.assertFalse((self.out / "verdict.json").exists())
                serialized = json.dumps(manifest)
                self.assertNotIn(str(self.execution), serialized)
                self.assertNotIn(str(self.state), serialized)
        final = self.cli("collect")
        self.assertEqual(final.returncode, 0)
        self.assertEqual(self.manifest(final=True)["original_status"], 130)

    def test_exact_target_and_action_distinctions_are_preserved(self):
        other = copy.deepcopy(self.document["actions"][0])
        other.update(targetId=2, configurationId="not-used", outputIds=["not-used"])
        self.document["targets"].append({"id": 2, "label": "//other:unselected"})
        self.document["actions"].insert(0, other)
        self.document["actions"].append(dict(self.document["actions"][1]))
        selected = diag.declared_actions(self.document, diag.LABEL)
        self.assertEqual([row["action"] for row in selected], [2, 3, 4])
        self.assertEqual([row["configuration_id"] for row in selected], ["1", "2", "1"])

    def test_unsafe_files_and_nonallowlisted_content_are_not_read(self):
        self.populate()
        action = self.actions[0]
        tree = self.execution / action["outputs"]["test.outputs"]["path"]
        secret = self.root / "private-config"
        secret.write_text("must-not-be-retained-sensitive-content")
        hard_link_secret = self.root / "hard-linked-config"
        hard_link_secret.write_bytes(secret.read_bytes())
        (tree / "nats-4222.log").unlink()
        (tree / "nats-4222.log").symlink_to(secret)
        (tree / "nats-4223.log").mkdir()
        os.mkfifo(tree / "nats-4224.log")
        os.link(hard_link_secret, tree / "nats-4225.log")
        self.assertEqual(secret.stat().st_nlink, 1)
        self.assertEqual(hard_link_secret.stat().st_nlink, 2)
        unix = socket.socket(socket.AF_UNIX)
        self.addCleanup(unix.close)
        # Unix socket paths have their own kernel bound; use a short relative name.
        previous = Path.cwd()
        try:
            os.chdir(tree)
            unix.bind("nats-4226.log")
        finally:
            os.chdir(previous)
        for name in ("keys.json", "nats.conf", "transcript.jsonl", "home", "runfiles", "store"):
            (tree / name).write_text(secret.read_text())
        xml = self.execution / action["outputs"]["test.xml"]["path"]
        os.mkfifo(xml)
        self.bind()
        self.assertEqual(self.cli("collect", "--status", 143).returncode, 143)
        manifest = self.manifest()
        self.assertEqual(manifest["collection"], "PARTIAL")
        self.assertGreaterEqual(manifest["actions"][0]["excluded_entries"], 6)
        snapshot = self.diagnostic / manifest["snapshot"]
        for row in self.retained(manifest):
            self.assertNotIn(secret.read_bytes(), (snapshot / row["file"]).read_bytes())
        unsafe = [row for row in manifest["actions"][0]["files"]
                  if row["file"].endswith(tuple(f"nats-{port}.log" for port in range(4222, 4227)))]
        self.assertEqual(len(unsafe), 5)
        self.assertTrue(all(row["status"] == "UNKNOWN" for row in unsafe))
        self.assertNotIn("must-not-be-retained", json.dumps(manifest))

    def test_symlinked_output_directory_cannot_escape(self):
        action = self.actions[0]
        tree = self.execution / action["outputs"]["test.outputs"]["path"]
        tree.parent.mkdir(parents=True)
        tree.symlink_to(self.root, target_is_directory=True)
        self.bind()
        self.assertEqual(self.cli("collect", "--status", 7).returncode, 7)
        self.assertEqual(self.manifest()["actions"][0]["tree_scan"], "UNKNOWN")
        self.assertEqual(self.manifest()["retained_bytes"], 0)

    def test_symlinked_root_and_intermediate_components_are_refused(self):
        real = self.root / "real-root"
        nested = real / "nested"
        nested.mkdir(parents=True)
        (nested / "native.log").write_text("must-not-be-read-through-link\n")
        linked = self.root / "linked-root"
        linked.symlink_to(real, target_is_directory=True)
        for execution_root in (linked, linked / "nested"):
            with self.subTest(execution_root=execution_root.name):
                done = self.cli("bind", "--execution-root", execution_root)
                self.assertEqual(done.returncode, 2)
                self.assertFalse((self.state / "native.json").exists())
                self.assertFalse((self.diagnostic / "binding.json").exists())
        root = diag.directory(self.root)
        try:
            for relative, is_directory in (("linked-root", True), ("linked-root/nested", True),
                                           ("linked-root/nested/native.log", False)):
                with self.subTest(relative=relative), self.assertRaises((OSError, diag.Refused)):
                    with diag.beneath(root, relative, directory=is_directory):
                        self.fail("a symlink component was followed")
        finally:
            os.close(root)

    def test_component_replacement_between_lstat_and_open_is_refused(self):
        for is_directory in (False, True):
            with self.subTest(directory=is_directory):
                base = self.root / ("directory-replacement" if is_directory else "file-replacement")
                base.mkdir()
                original, replacement = base / "original", base / "replacement"
                if is_directory:
                    original.mkdir()
                    replacement.mkdir()
                    (replacement / "native.log").write_text("replacement bytes\n")
                else:
                    original.write_text("original bytes\n")
                    replacement.write_text("replacement bytes\n")
                root = diag.directory(base)
                real_open = os.open

                def replace_before_open(name, flags, *args, **kwargs):
                    if name == "original":
                        original.rename(base / "before")
                        replacement.rename(original)
                    return real_open(name, flags, *args, **kwargs)

                try:
                    with mock.patch.object(diag.os, "open", side_effect=replace_before_open):
                        with self.assertRaises(diag.Refused):
                            with diag.beneath(root, "original/native.log" if is_directory else "original"):
                                self.fail("a replacement component was accepted")
                finally:
                    os.close(root)

    def test_optional_pattern_absence_retention_and_unsafe_type(self):
        self.populate()
        patterns = []
        for action in self.actions:
            (self.execution / action["outputs"]["test.xml"]["path"]).write_text("<testsuites/>\n")
            tree = self.execution / action["outputs"]["test.outputs"]["path"]
            for name in diag.native_names(diag.LABEL):
                path = tree / name
                if name.endswith(diag.REPORT + diag.PATTERN):
                    patterns.append(path)
                elif not path.exists():
                    path.write_text("native collection control bytes\n")
        self.bind()
        self.assertEqual(self.cli("collect", "--status", 0).returncode, 0)
        manifest = self.manifest()
        self.assertEqual(manifest["collection"], "OBSERVED")
        self.assertEqual(manifest["verdict"], "UNKNOWN")
        optional = [row for action in manifest["actions"] for row in action["files"] if row.get("optional")]
        self.assertEqual(len(optional), len(self.actions))
        self.assertTrue(all(row["status"] == "UNKNOWN" and row["reason"] == "unavailable" for row in optional))
        for path in patterns:
            path.write_text("literal selection")
        self.assertEqual(self.cli("collect", "--status", 0).returncode, 0)
        manifest = self.manifest()
        self.assertEqual(manifest["collection"], "OBSERVED")
        self.assertEqual(manifest["verdict"], "UNKNOWN")
        for action in manifest["actions"]:
            pattern = next(row for row in action["files"] if row.get("optional"))
            self.assertEqual(pattern["status"], "RETAINED")
            self.assertEqual((self.diagnostic / manifest["snapshot"] / pattern["file"]).read_bytes(), b"literal selection")
        patterns[0].unlink()
        os.mkfifo(patterns[0])
        self.assertEqual(self.cli("collect", "--status", 0).returncode, 0)
        manifest = self.manifest()
        self.assertEqual(manifest["collection"], "PARTIAL")
        pattern = next(row for row in manifest["actions"][0]["files"] if row.get("optional"))
        self.assertEqual(pattern["status"], "UNKNOWN")
        self.assertNotEqual(pattern["reason"], "unavailable")

    def test_changed_aquery_and_missing_binding_stay_unknown_preserving_status(self):
        for status in (0, 1, 7, 130, 137, 143):
            done = self.cli("collect", "--status", status)
            self.assertEqual(done.returncode, status or 2)
            self.assertEqual(self.manifest()["collection"], "UNKNOWN")
        self.bind()
        self.query.write_text("{}")
        self.assertEqual(self.cli("collect", "--status", 130).returncode, 130)
        self.assertEqual(self.manifest()["reasons"], ["aquery-changed"])

    def test_missing_truncated_or_invalid_aquery_never_binds(self):
        for payload in ("", "{", "[]", '{"actions":[]}'):
            self.query.write_text(payload)
            done = self.cli("bind", "--execution-root", self.execution)
            self.assertEqual(done.returncode, 2)
            self.assertNotIn(str(self.execution), done.stderr)
            self.assertEqual(done.stdout, "")
            self.assertFalse((self.state / "native.json").exists())

    def test_real_cli_explicit_throwaway_label_is_recorded(self):
        label = "//disposable:cancelled_bun"
        document = declaration(label, ("host-opt",))
        secret = "private-aquery-argument-value"
        document["actions"][0]["arguments"] = [secret]
        private_query = self.root / "private-aquery.json"
        private_query.write_text(json.dumps(document))
        self.query.unlink()
        done = self.cli("bind", "--execution-root", self.execution, "--label", label, "--aquery", private_query)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(self.cli("collect", "--status", 130).returncode, 130)
        manifest = self.manifest()
        self.assertNotIn(secret, json.dumps(manifest))
        self.assertNotIn(secret, (self.diagnostic / "binding.json").read_text())
        self.assertEqual(manifest["label"], label)
        self.assertTrue(manifest["explicit_label"])
        self.assertTrue(manifest["diagnostic_only"])
        self.assertEqual(manifest["verdict"], "UNKNOWN")

    def test_byte_limits_are_explicit_and_digest_only_retained_bytes(self):
        self.populate()
        self.bind()
        arguments = argparse.Namespace(out=str(self.out), state=str(self.state), status=130)
        with mock.patch.object(diag, "MAX_FILE", 5), mock.patch.object(diag, "MAX_TOTAL", 13):
            self.assertEqual(diag.collect(arguments), 130)
        manifest = self.manifest()
        self.assertEqual(manifest["retained_bytes"], 13)
        self.assertTrue(any(row["status"] == "TRUNCATED" for row in self.retained(manifest)))
        self.assertTrue(any(row.get("reason") == "byte-limit"
                            for action in manifest["actions"] for row in action["files"]))

    def test_entry_limits_and_unsafe_state_destination_are_explicit(self):
        self.populate()
        self.bind()
        arguments = argparse.Namespace(out=str(self.out), state=str(self.state), status=143)
        with mock.patch.object(diag, "MAX_ENTRIES", 1):
            self.assertEqual(diag.collect(arguments), 143)
        self.assertEqual(self.manifest()["actions"][0]["tree_reason"], "entry-limit")
        before = {path.relative_to(self.out): path.read_bytes() if path.is_file() else None
                  for path in self.out.rglob("*")}
        unsafe_state = self.out / "private"
        self.assertEqual(self.cli("collect", "--state", unsafe_state, "--status", 130).returncode, 130)
        self.assertFalse(unsafe_state.exists())
        after = {path.relative_to(self.out): path.read_bytes() if path.is_file() else None
                 for path in self.out.rglob("*")}
        self.assertEqual(after, before)

    def test_parser_does_not_echo_invalid_sensitive_arguments(self):
        sensitive = "https://example.invalid/private?label=parser-url-sentinel"
        done = self.cli("runner", "--phase", sensitive)
        self.assertEqual(done.returncode, 2)
        self.assertNotIn(sensitive, done.stdout + done.stderr)
        self.assertNotIn(hashlib.sha256(sensitive.encode()).hexdigest(), done.stdout + done.stderr)


class DeclarationControls(unittest.TestCase):
    def test_malformed_ids_paths_tables_and_outputs_are_refused(self):
        for fault in ("duplicate-id", "bad-id", "boolean-id", "missing-target", "cycle", "parent",
                      "absolute", "slash", "dotdot", "missing-fragment", "missing-output",
                      "duplicate-output", "tree-type", "label-root", "configuration"):
            with self.subTest(fault=fault):
                document = declaration(configurations=("host-opt",))
                if fault == "duplicate-id":
                    document["artifacts"].append(copy.deepcopy(document["artifacts"][0]))
                elif fault == "bad-id":
                    document["actions"][0]["outputIds"][0] = "../private"
                elif fault == "boolean-id":
                    document["targets"][0]["id"] = True
                elif fault == "missing-target":
                    document["actions"][0]["targetId"] = 999
                elif fault == "cycle":
                    document["pathFragments"][0]["parentId"] = document["pathFragments"][0]["id"]
                elif fault == "parent":
                    document["pathFragments"][0]["parentId"] = 999
                elif fault in ("absolute", "slash", "dotdot"):
                    document["pathFragments"][0]["label"] = {"absolute": "/private", "slash": "a/b", "dotdot": ".."}[fault]
                elif fault == "missing-fragment":
                    document["artifacts"][0]["pathFragmentId"] = 999
                elif fault == "missing-output":
                    document["actions"][0]["outputIds"].pop()
                elif fault == "duplicate-output":
                    document["actions"][0]["outputIds"].append(document["actions"][0]["outputIds"][0])
                elif fault == "tree-type":
                    document["artifacts"][-1]["isTreeArtifact"] = False
                elif fault == "label-root":
                    next(row for row in document["pathFragments"] if row["label"] == "pi-envoy")["label"] = "other"
                else:
                    document["actions"][0]["configurationId"] = 999
                with self.assertRaises(diag.Refused):
                    diag.declared_actions(document, diag.LABEL)

    def test_missing_action_is_not_invented_and_action_limit_refuses(self):
        document = declaration()
        document["actions"] = []
        with self.assertRaisesRegex(diag.Refused, "no-selected-testrunner"):
            diag.declared_actions(document, diag.LABEL)
        with mock.patch.object(diag, "MAX_ACTIONS", 1):
            with self.assertRaisesRegex(diag.Refused, "action-limit"):
                diag.declared_actions(declaration(), diag.LABEL)

    def test_exact_diagnostic_ref_and_existing_dispatch_guards(self):
        module = pilot.capture()
        with tempfile.TemporaryDirectory(prefix="pi-diagnostic-ref-",
                                         dir=os.environ.get("TEST_TMPDIR") or os.environ["TMPDIR"]) as temporary:
            event = Path(temporary) / "event.json"
            environment = {"GITHUB_EVENT_NAME": "workflow_dispatch", "GITHUB_REF": pilot.DIAGNOSTIC_REF,
                           "GITHUB_EVENT_PATH": str(event)}
            with mock.patch.dict(os.environ, environment):
                event.write_text('{"inputs":{}}')
                pilot.require_pilot(module)
                for ref in ("refs/heads/main", pilot.DIAGNOSTIC_REF + "-other",
                            "refs/heads/scratch/infra-8856-baseline-pi-envoy-1bc4efa8"):
                    with mock.patch.dict(os.environ, {"GITHUB_REF": ref}):
                        with self.assertRaises(ValueError):
                            pilot.require_pilot(module)
                for inputs in ({"every-job": "true"}, {"as-pull-request-labels": "[]"},
                               {"formal-models-deep": "true"}, {"two-builds-previous": "abc"},
                               {"migration-base": "abc"}, {"round-trips": "other"}):
                    event.write_text(json.dumps({"inputs": inputs}))
                    with self.assertRaises(ValueError):
                        pilot.require_pilot(module)
        self.assertEqual(pilot.REQUESTED, {"pi-envoy": {"pi-envoy": [1]}})


class RunnerControls(unittest.TestCase):
    STAMP = "2026-12-12 10:00:00Z"
    EARLIEST = "2026-12-12T09:00:00Z"
    LATEST = "2026-12-12T11:00:00Z"

    def reduce(self, source, message, stamp=None, role="listener"):
        raw = f"[{stamp or self.STAMP} INFO {source}] {message}\n".encode()
        return diag.reduce_range(raw, 0, role, self.EARLIEST, self.LATEST)

    def test_typed_source_bound_events(self):
        cases = (
            ("JobDispatcher", "Successfully renew job private-job, job is valid till private-value", "lease-renewal-success"),
            ("JobDispatcher", "Successfully renew job request 1, job is valid till private-value", "lease-renewal-success"),
            ("JobDispatcher", "Catch exception during renew runner jobrequest 1.", "lease-renewal-error"),
            ("JobDispatcher", "Retrying lock renewal for jobrequest 1. The first job renew request has failed.", "lease-renewal-retry"),
            ("JobDispatcher", "Lock renewal has run out of retry, stop renew lock for job 1.", "lease-renewal-exhausted"),
            ("JobDispatcher", "TaskAgentJobNotFoundException received when renew job 1, job is no longer valid, stop renew job request.", "lease-job-not-found"),
            ("JobDispatcher", "TaskAgentJobTokenExpiredException received renew job request 1, job is no longer valid, stop renew job request.", "lease-token-expired"),
            ("JobDispatcher", "job renew has been cancelled, stop renew job 1.", "lease-renewal-local-cancellation"),
            ("BrokerMessageListener", "Catch exception during get next message.", "message-channel-error"),
            ("MessageListener", "Get messages has been cancelled using local token source. Continue to get messages with new status.", "message-channel-local-status-cancellation"),
            ("Worker", "Cancellation/Shutdown message received.", "worker-cancellation-or-shutdown"),
            ("StepsRunner", "Caught timeout exception from step: private-step", "step-timeout"),
            ("StepsRunner", "Caught cancellation exception from step: private-step", "step-cancellation"),
            ("HostContext", "Runner will be shutdown for UserCancelled", "runner-shutdown"),
            ("ProcessInvokerWrapper", "Sending SIGINT to process 123.", "process-signal-request"),
            ("ProcessInvokerWrapper", "Successfully send SIGTERM to process 123.", "process-signal-sent"),
            ("ProcessInvokerWrapper", "Waiting for process exit or 7.5 seconds after SIGINT signal fired.", "process-signal-grace"),
            ("ProcessInvokerWrapper", "Finished process 123 with exit code 130, and elapsed time 00:00:07.5000000.", "process-exit"),
        )
        for source, message, event in cases:
            with self.subTest(event=event):
                row = self.reduce(source, message)["events"][0]
                self.assertEqual(row["event"], event)
                self.assertEqual(row["timestamp"], "2026-12-12T10:00:00Z")
                self.assertNotIn("private-", json.dumps(row))
                self.assertNotIn("source", row)
                self.assertNotIn("message", row)
        grace = self.reduce("JobDispatcher", "Job cancellation request 11111111-2222-4333-8444-555555555555 received, cancellation timeout 5 minutes.")["events"][0]
        self.assertEqual(grace["cancellation_grace_seconds"], 300)
        self.assertNotIn("job_timeout", grace)
        signal = self.reduce("ProcessInvokerWrapper", "Sending SIGINT to process 123.", role="worker")["events"][0]
        self.assertEqual(signal["signal"], 2)
        self.assertNotIn("cause", signal)

    def test_sensitive_synthetic_values_and_their_hashes_never_enter_records(self):
        payloads = ("https://example.invalid/diag?label=private-url-value", "X-Example-Label: private-header-value",
                    "ARGUMENT=private-argument-value", "ENVIRONMENT=private-environment-value", "/private/runner/_diag/hidden.log")
        messages = [f"[2026-12-12 10:00:00Z INFO ProcessInvokerWrapper]   Arguments: '{value}'\n" for value in payloads]
        messages += [f"[2026-12-12 10:00:00Z ERR  JobDispatcher] Catch exception during renew runner job {payloads[0]}.\n",
                     f"[2026-12-12 10:00:00Z INFO StepsRunner] Caught timeout exception from step: {payloads[1]}\n",
                     f"[2026-12-12 10:00:00Z INFO HostContext] Runner will be shutdown for {payloads[2]}\n",
                     "exception stack not for output\n"]
        reduced = diag.reduce_range("".join(messages).encode(), 0, "worker", self.EARLIEST, self.LATEST)
        serialized = json.dumps(reduced)
        for value in payloads:
            self.assertNotIn(value, serialized)
            self.assertNotIn(hashlib.sha256(value.encode()).hexdigest(), serialized)
        self.assertNotIn("exception stack", serialized)
        shutdown = [row for row in reduced["events"] if row["event"] == "runner-shutdown"]
        self.assertEqual(shutdown[0]["shutdown"], "other")
        self.assertGreater(reduced["unrecognized_lines"], 0)

    def test_unknown_dates_sources_partial_lines_and_bounds_stay_unknown(self):
        for stamp in ("2026-02-30 10:00:00Z", "2026-12-12 10:00:00+00:00", "2026-12-13 10:00:00Z"):
            self.assertEqual(self.reduce("JobDispatcher", "Successfully renew job 1", stamp)["events"], [])
        self.assertEqual(self.reduce("UnknownSource", "Successfully renew job 1")["events"], [])
        self.assertIsNone(diag.classify("ProcessInvokerWrapper", "Waiting for process exit or 9999 seconds after SIGINT signal fired."))
        self.assertIsNone(diag.classify("JobDispatcher", "Job cancellation request 11111111-2222-4333-8444-555555555555 received, cancellation timeout 9999 minutes."))
        raw = b"[2026-12-12 10:00:00Z INFO Worker] Cancellation/Shutdown message received."
        reduced = diag.reduce_range(raw, 17, "worker", self.EARLIEST, self.LATEST)
        self.assertEqual(reduced["events"], [])
        self.assertEqual(reduced["parsed_end"], 17)
        self.assertEqual(reduced["incomplete_tail_bytes"], len(raw))
        with mock.patch.object(diag, "MAX_EVENTS", 1):
            with self.assertRaisesRegex(diag.Refused, "event-limit"):
                diag.reduce_range((raw + b"\n") * 2, 0, "worker", self.EARLIEST, self.LATEST)

    def test_bare_cr_advances_cursor_to_later_events_and_preserves_tail(self):
        raw = (b"ordinary runner text\rnot an LF boundary\n"
               b"[2026-12-12 10:00:00Z INFO StepsRunner] Caught timeout exception from step: private-step\r\n"
               b"[2026-12-12 10:00:00Z INFO Worker] Cancellation/Shutdown message received.\n")
        tail = b"incomplete\rtail"
        reduced = diag.reduce_range(raw + tail, 17, "worker", self.EARLIEST, self.LATEST)
        self.assertEqual(reduced["parsed_end"], 17 + len(raw))
        self.assertEqual(reduced["incomplete_tail_bytes"], len(tail))
        self.assertEqual(reduced["unrecognized_lines"], 1)
        self.assertEqual([row["event"] for row in reduced["events"]],
                         ["step-timeout", "worker-cancellation-or-shutdown"])
        resumed = diag.reduce_range(tail + b"\n", reduced["parsed_end"], "worker", self.EARLIEST, self.LATEST)
        self.assertEqual(resumed["parsed_end"], 17 + len(raw) + len(tail) + 1)
        self.assertEqual(resumed["incomplete_tail_bytes"], 0)
        self.assertEqual(resumed["unrecognized_lines"], 1)

    def test_line_limit_counts_lf_and_crlf_bytes_exactly(self):
        body = b"[2026-12-12 10:00:00Z INFO Worker] Cancellation/Shutdown message received."
        for ending in (b"\n", b"\r\n"):
            raw = body + ending
            with self.subTest(ending=ending):
                with mock.patch.object(diag, "MAX_LINE", len(raw)):
                    accepted = diag.reduce_range(raw, 17, "worker", self.EARLIEST, self.LATEST)
                self.assertEqual([row["event"] for row in accepted["events"]], ["worker-cancellation-or-shutdown"])
                self.assertEqual(accepted["parsed_end"], 17 + len(raw))
                with mock.patch.object(diag, "MAX_LINE", len(raw) - 1):
                    refused = diag.reduce_range(raw, 17, "worker", self.EARLIEST, self.LATEST)
                self.assertEqual(refused["events"], [])
                self.assertEqual(refused["oversized_lines"], 1)
                self.assertEqual(refused["parsed_end"], 17 + len(raw))
                self.assertEqual(refused["incomplete_tail_bytes"], 0)

    def test_incremental_late_timeout_rotation_and_rewrite_coverage(self):
        with tempfile.TemporaryDirectory(prefix="pi-runner-control-",
                                         dir=os.environ.get("TEST_TMPDIR") or os.environ["TMPDIR"]) as temporary:
            root = Path(temporary)
            logs = root / "private-runner/_diag"
            logs.mkdir(parents=True)
            started = datetime(2026, 12, 12, 9, 59, 59, tzinfo=timezone.utc).timestamp()
            listener = logs / "Runner_20261212-090000-utc.log"
            worker = logs / "Worker_20261212-100000-utc.log"
            listener.write_text(f"[{self.STAMP} INFO JobDispatcher] Successfully renew job private-job\n")
            worker.write_text(f"[{self.STAMP} INFO Worker] Cancellation/Shutdown message received.\n")
            arguments = argparse.Namespace(out=str(root / "artifact"), state=str(root / "private-state"),
                                           phase="before-restriction", **{name: "" for name in diag.BOUNDS})
            with mock.patch.object(diag, "worker_context", return_value=(logs, started, "123:456")), \
                    mock.patch.object(diag, "utc", return_value=self.LATEST), \
                    mock.patch.object(diag.time, "time", return_value=started + 7200):
                self.assertEqual(diag.runner(arguments), 0)
                arguments.phase = "after-restoration"
                arguments.restriction_start = "2026-12-12T10:00:01Z"
                arguments.restoration_end = "2026-12-12T10:30:00Z"
                with listener.open("a") as output:
                    output.write("[2026-12-12 10:05:00Z INFO JobDispatcher] Successfully renew job private-job\n")
                self.assertEqual(diag.runner(arguments), 0)
                arguments.phase = "post-test"
                with worker.open("a") as output:
                    output.write("[2026-12-12 10:30:01Z INFO StepsRunner] Caught timeout exception from step: private-step\n")
                self.assertEqual(diag.runner(arguments), 0)
                artifact = root / "artifact/ownership/diagnostic-only"
                late = json.loads((artifact / "runner-post-test.json").read_text())
                events = [row for file in late["files"] for row in file["events"]]
                self.assertEqual([row["event"] for row in events], ["step-timeout"])
                self.assertEqual(late["bounds"]["restriction_start"], arguments.restriction_start)
                self.assertEqual(late["connectivity"], "UNKNOWN")
                for path in artifact.iterdir():
                    text = path.read_text()
                    self.assertNotIn(str(logs), text)
                    self.assertNotIn("private-job", text)
                    self.assertNotIn("private-step", text)
                    self.assertNotIn(listener.name, text)
                self.assertTrue(all(row["omitted_prefix_bytes"] == 0 for row in late["files"]))
                # A bare CR on a completed line cannot stall the next snapshot's cursor.
                with worker.open("ab") as output:
                    output.write(b"ordinary text\rstill one line\n")
                    output.write(b"[2026-12-12 10:30:02Z INFO StepsRunner] Caught cancellation exception from step: private-step\r\n")
                self.assertEqual(diag.runner(arguments), 2)
                bare_cr = json.loads((artifact / "runner-post-test.json").read_text())
                worker_record = next(row for row in bare_cr["files"] if row["role"] == "worker")
                self.assertEqual(worker_record["parsed_end"], worker.stat().st_size)
                self.assertEqual(worker_record["incomplete_tail_bytes"], 0)
                self.assertEqual(worker_record["coverage"], "UNKNOWN")
                self.assertEqual([row["event"] for row in worker_record["events"]], ["step-cancellation"])
                cursor = json.loads((root / "private-state/runner.json").read_text())["files"][worker.name]
                self.assertEqual(cursor["offset"], worker.stat().st_size)
                self.assertEqual(diag.runner(arguments), 0)
                advanced = json.loads((artifact / "runner-post-test.json").read_text())
                self.assertTrue(all(row["bytes"] == 0 and not row["events"] for row in advanced["files"]))
                # Same inode and longer length must not hide a truncate/regrow.
                worker.write_text("unrecognized sensitive replacement\n" * 20)
                self.assertEqual(diag.runner(arguments), 2)
                rewritten = json.loads((artifact / "runner-post-test.json").read_text())
                self.assertTrue(any(row.get("gap") == "rotated-or-truncated" for row in rewritten["files"]))
                worker.unlink()
                self.assertEqual(diag.runner(arguments), 2)
                missing = json.loads((artifact / "runner-post-test.json").read_text())
                self.assertIn("runner-log-missing-or-rotated", missing["reasons"])

    def test_no_ancestor_stays_unknown(self):
        with tempfile.TemporaryDirectory(prefix="pi-runner-unknown-",
                                         dir=os.environ.get("TEST_TMPDIR") or os.environ["TMPDIR"]) as temporary:
            root = Path(temporary)
            arguments = argparse.Namespace(out=str(root / "artifact"), state=str(root / "private-state"),
                                           phase="post-test", **{name: "" for name in diag.BOUNDS})
            with mock.patch.object(diag, "worker_context", side_effect=diag.Refused("no-worker-ancestor")):
                self.assertEqual(diag.runner(arguments), 2)
            record = json.loads((root / "artifact/ownership/diagnostic-only/runner-post-test.json").read_text())
            self.assertEqual(record["connectivity"], "UNKNOWN")
            self.assertIn("no-worker-ancestor", record["reasons"])

    def test_runner_refusals_never_forward_raw_sensitive_bytes(self):
        with tempfile.TemporaryDirectory(prefix="pi-runner-limits-",
                                         dir=os.environ.get("TEST_TMPDIR") or os.environ["TMPDIR"]) as temporary:
            root = Path(temporary)
            logs = root / "private-diag"
            logs.mkdir()
            started = datetime(2026, 12, 12, 9, 59, 59, tzinfo=timezone.utc).timestamp()
            worker = logs / "Worker_20261212-100000-utc.log"
            listener = logs / "Runner_20261212-090000-utc.log"
            secret = "do-not-output-private-credential"
            worker.write_text(f"[{self.STAMP} INFO ProcessInvokerWrapper]   Arguments: '{secret}'\n")
            listener.write_text(f"[{self.STAMP} INFO JobDispatcher] Successfully renew job private-id\n")
            arguments = argparse.Namespace(out=str(root / "artifact"), state=str(root / "private-state"),
                                           phase="before-restriction", **{name: "" for name in diag.BOUNDS})
            with mock.patch.object(diag, "worker_context", return_value=(logs, started, "123:456")), \
                    mock.patch.object(diag, "utc", return_value=self.LATEST), \
                    mock.patch.object(diag.time, "time", return_value=started + 7200):
                self.assertEqual(diag.runner(arguments), 2)
                artifact = root / "artifact/ownership/diagnostic-only"
                text = (artifact / "runner-before-restriction.json").read_text()
                self.assertNotIn(secret, text)
                self.assertNotIn(hashlib.sha256(secret.encode()).hexdigest(), text)
                self.assertNotIn(str(logs), text)
                self.assertEqual(json.loads(text)["coverage"], "UNKNOWN")
                arguments.phase = "after-restoration"
                previous_offset = worker.stat().st_size
                with worker.open("a") as output:
                    output.write("oversized sensitive line\n" * 40)
                with mock.patch.object(diag, "MAX_RUNNER_BYTES", 100):
                    self.assertEqual(diag.runner(arguments), 2)
                limited = json.loads((artifact / "runner-after-restoration.json").read_text())
                self.assertTrue(any(row.get("omitted_prefix_bytes", 0) > 0 for row in limited["files"]))
                worker_record = next(row for row in limited["files"] if row["role"] == "worker")
                self.assertEqual(worker_record["omitted_prefix_bytes"], worker_record["byte_start"] - previous_offset)
                self.assertEqual(worker_record["byte_end"], worker.stat().st_size)
                with mock.patch.object(diag, "MAX_RUNNER_BYTES", 100):
                    self.assertEqual(diag.runner(arguments), 0)
                incremental = json.loads((artifact / "runner-after-restoration.json").read_text())
                self.assertTrue(all(row["omitted_prefix_bytes"] == 0 for row in incremental["files"]))
                worker.write_bytes(b"replacement sensitive line\n" * 50)
                with mock.patch.object(diag, "MAX_RUNNER_BYTES", 100):
                    self.assertEqual(diag.runner(arguments), 2)
                replaced = json.loads((artifact / "runner-after-restoration.json").read_text())
                worker_record = next(row for row in replaced["files"] if row["role"] == "worker")
                self.assertEqual(worker_record["gap"], "rotated-or-truncated")
                self.assertEqual(worker_record["omitted_prefix_bytes"], worker_record["byte_start"])
                worker.unlink()
                worker.symlink_to(listener)
                arguments.phase = "post-test"
                self.assertEqual(diag.runner(arguments), 2)
                unsafe = json.loads((artifact / "runner-post-test.json").read_text())
                self.assertTrue(any(row.get("reason") == "unreadable-or-unsafe-type" for row in unsafe["files"]))

    def test_worker_ancestor_discovery_reads_only_parent_stats_and_executable(self):
        def proc(pid, comm, parent):
            fields = ["S", str(parent)] + ["0"] * 18
            fields[19] = "100"
            return f"{pid} ({comm}) " + " ".join(fields)

        texts = {"/proc/300/stat": proc(300, "python", 200),
                 "/proc/200/stat": proc(200, "Runner.Worker", 100),
                 "/proc/stat": "cpu 0 0 0\nbtime 1000\n"}

        def read(path):
            return texts[str(path)]

        with mock.patch.object(diag.os, "getpid", return_value=300), \
                mock.patch.object(Path, "read_text", read), \
                mock.patch.object(diag.os, "readlink", return_value="/runner/bin/Runner.Worker") as link, \
                mock.patch.object(diag.os, "sysconf", return_value=100):
            directory, started, identity = diag.worker_context()
        self.assertEqual(directory, Path("/runner/_diag"))
        self.assertEqual(started, 1001)
        self.assertEqual(identity, "200:100")


if __name__ == "__main__":
    unittest.main()
