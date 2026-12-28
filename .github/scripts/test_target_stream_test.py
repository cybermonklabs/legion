import hashlib
import json
import os
import subprocess
import sys
import unittest

from test_target_fixture import GO_LOG, GO_XML, HELPER, LABEL, XML, TestTargetFixture


class TestTargetProof(TestTargetFixture):
    def test_interrupted_client_never_certifies_completed_reports(self):
        for mode in ("target-exit", "go-cases"):
            events, files = self.request_fixture(mode)
            exit_path = self.output / "bazel-exit-code"
            for name, exit_value, terminal in (
                ("missing-exit-and-finish", None, False),
                ("missing-exit", None, True),
                ("signal-with-terminal-events", "-15", True),
            ):
                with self.subTest(evidence=mode, name=name):
                    if exit_value is None:
                        exit_path.unlink(missing_ok=True)
                    else:
                        exit_path.write_text(exit_value + "\n")
                    self.save_events(events if terminal else events[:-1])
                    self.collect(succeeds=False)
                    proof = self.assert_refusal(
                        files, termination="interrupted",
                        exit_code=int(exit_value) if exit_value is not None else None,
                    )
                    self.assertEqual(proof["report_evidence"], {})

    def test_incomplete_bep_never_certifies_completed_reports(self):
        for mode in ("target-exit", "go-cases"):
            events, files = self.request_fixture(mode)
            no_last = json.loads(json.dumps(events))
            no_last[-1].pop("lastMessage")
            no_exit = json.loads(json.dumps(events))
            no_exit[-1]["finished"].pop("exitCode")
            wrong_finish_id = json.loads(json.dumps(events))
            wrong_finish_id[-1]["id"] = {"progress": {"opaqueCount": 1}}
            unmatched_finish_id = json.loads(json.dumps(events[-1]))
            unmatched_finish_id.pop("finished")
            unmatched_finish_id.pop("lastMessage")
            duplicate_finish = json.loads(json.dumps(events[-1]))
            duplicate_finish.pop("lastMessage")
            failed_finish = json.loads(json.dumps(duplicate_finish))
            failed_finish["finished"]["exitCode"]["code"] = 3
            decoder_depth = b'{"message":' + b"[" * 100_000 + b"0" + b"]" * 100_000 + b"}\n"
            incomplete = "BEP has no successful, complete buildFinished stream"
            mismatched = "BEP buildFinished identity and finished payload must match"
            repeated = "duplicate BEP buildFinished event"
            too_deep = "BEP event exceeds the JSON decoder nesting limit"
            variants = (
                ("missing-last-message", no_last, b"", incomplete),
                ("missing-finish", events[:-1], b"", incomplete),
                ("finish-without-exit", no_exit, b"", incomplete),
                ("truncated-json-after-finish", events, b'{"unfinished":', "incomplete or malformed BEP: Expecting value"),
                ("finish-under-progress-id", wrong_finish_id, b"", mismatched),
                ("unmatched-finish-id", [*events[:-1], unmatched_finish_id, events[-1]], b"", mismatched),
                ("duplicate-finish", [*events[:-1], duplicate_finish, events[-1]], b"", repeated),
                ("failed-then-successful-finish", [*events[:-1], failed_finish, events[-1]], b"", repeated),
                ("decoder-depth-before-finish", events[:-1], decoder_depth, too_deep),
                ("decoder-depth-after-finish", events, decoder_depth, too_deep),
            )
            for name, prefix, suffix, reason in variants:
                with self.subTest(evidence=mode, name=name):
                    self.save_events(prefix)
                    if suffix:
                        with (self.output / "bep.json").open("ab") as stream:
                            stream.write(suffix)
                    self.collect(succeeds=False, command=self.command_line if suffix is decoder_depth else None)
                    proof = self.assert_refusal(files)
                    self.assertTrue(any(reason in error for error in proof["errors"]), proof["errors"])

    def test_orderly_failed_client_retains_attempt_status_without_case_certification(self):
        for mode in ("target-exit", "go-cases"):
            events, files = self.request_fixture(mode)
            for status in ("PASSED", "FAILED"):
                with self.subTest(evidence=mode, attempt_status=status):
                    next(event["testResult"] for event in events if "testResult" in event)["status"] = status
                    next(event["testSummary"] for event in events if "testSummary" in event)["overallStatus"] = status
                    events[-1]["finished"]["exitCode"]["code"] = 3
                    self.save_events(events)
                    (self.output / "bazel-exit-code").write_text("3\n")
                    self.collect(succeeds=False)
                    proof = self.assert_refusal(files, exit_code=3)
                    if status == "FAILED":
                        self.assertTrue(any("attempt status is FAILED" in error for error in proof["errors"]))
                    self.assertFalse(any("interrupted" in error for error in proof["errors"]))

    def test_a_reused_result_certifies_no_case_in_either_mode(self):
        for mode in ("target-exit", "go-cases"):
            events, files = self.request_fixture(mode)
            next(event["testSummary"] for event in events if "testSummary" in event)["totalNumCached"] = 0
            self.save_events(events)
            self.collect()
            for payload, path, value in (
                ("testResult", ("cachedLocally",), True),
                ("testResult", ("executionInfo", "cachedRemotely"), True),
                ("testSummary", ("totalNumCached",), 1),
            ):
                with self.subTest(mode=mode, path=path):
                    changed = json.loads(json.dumps(events))
                    field = next(event[payload] for event in changed if payload in event)
                    for key in path[:-1]:
                        field = field[key]
                    field[path[-1]] = value
                    self.save_events(changed)
                    self.assertIn("was reused, not executed", self.collect(succeeds=False).stderr)
                    self.assert_refusal(files)

    def test_declared_results_missing_from_the_stream_certify_no_cases(self):
        for mode in ("target-exit", "go-cases"):
            events, files = self.request_fixture(mode)
            for name, declaration in (
                ("attempt", {"totalRunCount": 2}),
                ("run", {"totalRunCount": 1, "runCount": 2}),
                ("shard", {"totalRunCount": 1, "runCount": 1, "shardCount": 2}),
            ):
                with self.subTest(evidence=mode, missing=name):
                    changed = json.loads(json.dumps(events))
                    next(event["testSummary"] for event in changed if "testSummary" in event).update(declaration)
                    self.save_events(changed)
                    self.collect(succeeds=False)
                    proof = self.assert_refusal(files)
                    self.assertEqual(len(proof["report_evidence"][LABEL]), 1)
                    expected = "missing test attempts" if name == "attempt" else "missing run or shard"
                    self.assertTrue(any(expected in error for error in proof["errors"]))

    def test_summary_configuration_conflicts_withdraw_all_cases(self):
        for mode in ("target-exit", "go-cases"):
            with self.subTest(evidence=mode):
                events, files = self.request_fixture(mode)
                summary_id = next(event["id"]["testSummary"] for event in events if "testSummary" in event)
                summary_id["configuration"] = {"id": "wrong-config"}
                self.save_events(events)
                self.collect(succeeds=False)
                proof = self.assert_refusal(files)
                self.assertEqual(len(proof["report_evidence"][LABEL]), 1)
                self.assertTrue(any("summary configuration" in error for error in proof["errors"]))

    def test_announced_result_absent_from_stream_withdraws_all_cases(self):
        for mode in ("target-exit", "go-cases"):
            with self.subTest(evidence=mode):
                events, files = self.request_fixture(mode)
                completed = next(event for event in events if "targetCompleted" in event["id"])
                missing = dict(completed["children"][0]["testResult"], attempt=2)
                completed["children"].append({"testResult": missing})
                self.save_events(events)
                self.collect(succeeds=False)
                proof = self.assert_refusal(files)
                self.assertTrue(any("missing announced" in error for error in proof["errors"]))

    def test_truncated_stream_retains_available_failure_evidence(self):
        _, report = self.fixture()
        with (self.output / "bep.json").open("a") as stream:
            stream.write('{"truncated":')
        self.collect(succeeds=False)
        self.assert_refusal({LABEL: [report / "test.xml", report / "test.log"]})
        reports = list((self.output / "test-reports").rglob("test.xml"))
        self.assertEqual(len(reports), 1)

    def test_incomplete_stream_retains_unverified_reports_without_attempt_proof(self):
        label = "//hidden/.tests:proof_test"
        events, report = self.fixture(label=label)
        expected = {
            "test.log": b"partial log\n" * 20000,
            "shard_2_of_2/test_attempts/attempt_2.log": b"second failed attempt\n",
            "shard_2_of_2/test_attempts/attempt_2.xml": b"<testsuite tests=\"1\"><testcase name=\"failure\"><failure/></testcase></testsuite>",
            "run_1_of_2/test.log": b"repeated run log\n",
            "run_1_of_2/test.xml": XML.encode(),
            "shard_1_of_2_run_2_of_2/test.log": b"sharded repeated run log\n",
            "shard_1_of_2_run_2_of_2/test.xml": XML.encode(),
            "test.xml": XML.encode(),
            "shard_2_of_2/test_attempts/attempt_1.log": b"earlier failed attempt\n",
            "shard_2_of_2/test_attempts/attempt_1.xml": b"<testsuite",
            "shard_2_of_2/test.log": b"later partial attempt\n",
            "shard_2_of_2/test.xml": b"<testsuite tests=\"0\"/>",
        }
        for relative, content in expected.items():
            path = report / relative
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(content)
        unrelated = report.parent / "other_test"
        unrelated.mkdir()
        (unrelated / "test.log").write_text("unrelated target\n")
        nested = report / "unrelated_test"
        nested.mkdir()
        (nested / "test.log").write_text("unrelated nested target\n")
        outside = self.root / "outside"
        outside.mkdir()
        (outside / "test.log").write_text("outside target\n")
        (outside / "test.xml").write_text(XML)
        escaped = report / "run_2_of_2"
        escaped.mkdir()
        (escaped / "test.xml").symlink_to(outside / "test.xml")
        (report / "run_3_of_3").symlink_to(outside, target_is_directory=True)
        self.save_events(events[:1])
        with (self.output / "bep.json").open("a") as stream:
            stream.write('{"unfinished":')
        self.collect(succeeds=False)
        proof = json.loads((self.output / "proof.json").read_text())
        self.assertEqual(proof["cases"], {})
        self.assertTrue(proof["errors"])
        self.assertTrue(any("missing test attempts" in error for error in proof["errors"]))
        diagnostics = proof.get("unverified_reports", [])
        self.assertEqual({item["source"] for item in diagnostics}, {
            f"hidden/.tests/proof_test/{relative}" for relative in expected
        })
        for item in diagnostics:
            self.assertEqual(item["label"], label)
            self.assertEqual(item["evidence"], "UNVERIFIED")
            relative = item["source"].removeprefix("hidden/.tests/proof_test/")
            self.assertEqual((self.output / item["report"]).read_bytes(), expected[relative])
        self.assertFalse((self.output / "test-reports" / "hidden" / ".tests" / "proof_test" / "run-1-shard-1-attempt-1").exists())


    def test_bound_nested_diagnostics_keep_bytes_hash_size_and_result_identity(self):
        events, report, _ = self.go_fixture()
        expected = {
            "test.outputs/stages/T36/stderr.log": b"stage failed\x00\xff\n",
            "test.outputs/api/default-logger.jsonl": b'{"message":"restore failed"}\n',
        }
        for relative, content in expected.items():
            source = report / relative
            source.parent.mkdir(parents=True, exist_ok=True)
            source.write_bytes(content)
            events[1]["testResult"]["testActionOutput"].append({
                "name": relative, "uri": source.as_uri(), "length": len(content),
                "digest": hashlib.sha256(content).hexdigest(),
            })
        self.save_events(events)
        self.collect()
        proof = json.loads((self.output / "proof.json").read_text())
        self.assertEqual(proof["errors"], [])
        self.assertEqual(proof["cases"], {LABEL: 2})
        self.assertEqual(proof["report_evidence"][LABEL][0]["provenance"], "go_test2json_and_xml")
        self.assertEqual(proof["diagnostic_errors"], [])
        self.assertCountEqual([item["source"] for item in proof["diagnostics"]],
                              ["example/proof_test/" + relative for relative in expected])
        for item in proof["diagnostics"]:
            relative = item["source"].removeprefix("example/proof_test/")
            content = expected[relative]
            self.assertEqual(item["label"], LABEL)
            self.assertEqual(item["identity"], events[1]["id"]["testResult"])
            self.assertEqual(item["evidence"], "UNVERIFIED")
            self.assertEqual(item["size_bytes"], len(content))
            self.assertEqual(item["sha256"], hashlib.sha256(content).hexdigest())
            self.assertEqual((self.output / item["report"]).read_bytes(), content)
        self.assertEqual(proof["unverified_reports"], [])

    def test_bound_output_archive_and_manifest_are_copied_without_extraction(self):
        native_identity = {
            "label": "//packages/envoy/internal/dispatch/store/storetest:storetest_test",
            "run": 1, "shard": 1, "attempt": 1,
            "configuration": {"id": "39d7b5f6c77898927df1f1859d886de196962a3e77935ff358e35ec581382aeb"},
        }
        contents = {
            "test.outputs/outputs.zip": b"PK\x03\x04not an archive to extract\x00\xff",
            "test.outputs_manifest/MANIFEST": b"nested/stderr.log\t25\ttext/plain\n",
            "test.outputs_manifest/ANNOTATIONS": b"annotation text\n",
            "test.outputs_manifest/ANNOTATIONS.pb": b"\x0a\x03key\x00",
        }
        for names, emitted in (
            (("test.outputs", "test.outputs_manifest"), False),
            (("test.outputs/outputs.zip", "test.outputs_manifest/MANIFEST"), False),
            ((
                "test.outputs__outputs.zip", "test.outputs_manifest__MANIFEST",
                "test.outputs_manifest__ANNOTATIONS", "test.outputs_manifest__ANNOTATIONS.pb",
            ), True),
        ):
            with self.subTest(names=names):
                expected = dict(list(contents.items())[:len(names)])
                label = native_identity["label"] if emitted else LABEL
                events, report = self.fixture(label=label)
                if emitted:
                    events[1]["id"]["testResult"] = native_identity
                    events[1]["testResult"]["executionInfo"]["strategy"] = "processwrapper-sandbox"
                for (relative, content), name in zip(expected.items(), names):
                    source = report / relative
                    source.parent.mkdir(parents=True, exist_ok=True)
                    source.write_bytes(content)
                    events[1]["testResult"]["testActionOutput"].append({
                        "name": name, "uri": source.as_uri(), "length": len(content),
                        "digest": hashlib.sha256(content).hexdigest(),
                    })
                events[1]["testResult"]["testActionOutput"].extend([
                    {"name": "test.outputs__unexpected", "uri": (report / "test.outputs/outputs.zip").as_uri()},
                    {"name": "test.outputs_manifest__unexpected", "uri": (report / "test.outputs_manifest/MANIFEST").as_uri()},
                ])
                self.save_events(events)
                self.collect(command=self.command_line if emitted else None)
                proof = json.loads((self.output / "proof.json").read_text())
                self.assertEqual(proof["errors"], [])
                self.assertEqual(proof["cases"], {label: 2})
                self.assertEqual(proof["report_evidence"][label], [{
                    "run": 1, "shard": 1, "attempt": 1, "provenance": "test_xml",
                    "cases": 2, "nested_case_completeness": "reported",
                }])
                self.assertEqual(proof["diagnostic_errors"], [])
                self.assertEqual(proof["unverified_reports"], [])
                self.assertEqual(len(proof["diagnostics"]), len(names))
                prefix = report.relative_to(self.root / "testlogs").as_posix() + "/"
                self.assertCountEqual([item["source"] for item in proof["diagnostics"]],
                                      [prefix + relative for relative in expected])
                for item in proof["diagnostics"]:
                    content = expected[item["source"].removeprefix(prefix)]
                    self.assertEqual((self.output / item["report"]).read_bytes(), content)
                    self.assertEqual(item["label"], label)
                    self.assertEqual(item["identity"], events[1]["id"]["testResult"])
                    self.assertEqual(item["evidence"], "UNVERIFIED")
                    self.assertEqual(item["size_bytes"], len(content))
                    self.assertEqual(item["sha256"], hashlib.sha256(content).hexdigest())
                    if not emitted:
                        self.assertNotIn("configuration", item["identity"])
                self.assertFalse(any(path.name == "stderr.log" for path in (self.output / "diagnostics").rglob("*")))

    def test_fallback_diagnostics_survive_failure_timeout_and_interruption_without_invented_identity(self):
        events, report = self.fixture()
        expected = {
            "test.outputs/api/default.log": b"partial API logger\x00\n",
            "test.outputs/outputs.zip": b"\x00partial archive\xff",
            "test.outputs_manifest/MANIFEST": b"partial manifest\n",
            "shard_2_of_2_run_3_of_3/test.outputs/stages/T36.log": b"T36 setup reached\n",
            "test_attempts/attempt_2.outputs/retry.log": b"earlier attempt diagnostic\n",
        }
        for relative, content in expected.items():
            source = report / relative
            source.parent.mkdir(parents=True, exist_ok=True)
            source.write_bytes(content)
        for status, raw_exit, complete in (("FAILED", "3\n", True), ("TIMEOUT", "3\n", True),
                                           ("INCOMPLETE", None, False)):
            with self.subTest(status=status):
                changed = json.loads(json.dumps(events))
                changed[1]["testResult"].update(status=status, testActionOutput=[])
                changed[2]["testSummary"]["overallStatus"] = status
                changed[-1]["finished"]["exitCode"]["code"] = 3
                exit_path = self.output / "bazel-exit-code"
                if raw_exit is None:
                    exit_path.unlink(missing_ok=True)
                else:
                    exit_path.write_text(raw_exit)
                self.save_events(changed if complete else changed[:1])
                self.collect(succeeds=False)
                proof = json.loads((self.output / "proof.json").read_text())
                self.assertEqual(proof["cases"], {})
                self.assertTrue(proof["errors"])
                self.assertEqual(proof["termination"], "exited" if complete else "interrupted")
                retained = {
                    item["source"].removeprefix("example/proof_test/"): item
                    for item in proof["unverified_reports"]
                }
                for relative, content in expected.items():
                    item = retained[relative]
                    self.assertEqual(item["evidence"], "UNVERIFIED")
                    self.assertEqual((self.output / item["report"]).read_bytes(), content)
                    self.assertEqual(item["size_bytes"], len(content))
                    self.assertEqual(item["sha256"], hashlib.sha256(content).hexdigest())
                    identity = {"label": LABEL}
                    if relative.startswith("shard_2_of_2_run_3_of_3/"):
                        identity.update(run=3, shard=2)
                    if relative.startswith("test_attempts/"):
                        identity["attempt"] = 2
                    self.assertEqual(item["identity"], identity)
                self.assertEqual(proof["diagnostic_errors"], [])

    def test_extra_diagnostics_never_repair_failed_go_case_binding(self):
        events, report, _ = self.go_fixture()
        source = report / "test.outputs" / "test.xml"
        source.parent.mkdir()
        source.write_text(GO_XML)
        (report / "test.log").write_text(GO_LOG.replace("--- PASS: TestBeta", "--- FAIL: TestBeta"))
        events[1]["testResult"]["testActionOutput"].append({
            "name": "test.outputs/test.xml", "uri": source.as_uri(),
        })
        self.save_events(events)
        result = self.collect(succeeds=False)
        self.assertIn("non-passing Go case", result.stderr)
        proof = json.loads((self.output / "proof.json").read_text())
        self.assertEqual(proof["cases"], {})
        self.assertIsNone(proof["report_evidence"][LABEL][0]["cases"])
        self.assertEqual(proof["report_evidence"][LABEL][0]["nested_case_completeness"], "unknown")
        self.assertEqual(len(proof["diagnostics"]), 1)
        self.assertEqual((self.output / proof["diagnostics"][0]["report"]).read_text(), GO_XML)

    def test_bound_diagnostic_refusals_never_open_excluded_sources_or_change_verdicts(self):
        events, report = self.fixture()
        outside = self.root / "outside"
        outside.mkdir()
        secret = outside / "secret.log"
        secret.write_bytes(b"must not read or copy\n")
        unrequested = self.root / "testlogs" / "example" / "other_test" / "test.outputs"
        unrequested.mkdir(parents=True)
        (unrequested / "secret.log").write_bytes(b"unrequested diagnostic\n")
        outputs = report / "test.outputs"
        outputs.mkdir()
        (outputs / "file-link.log").symlink_to(secret)
        (outputs / "directory-link").symlink_to(outside, target_is_directory=True)
        (outputs / "not-regular").mkdir()
        unsafe, nonlocal_source = "unsafe diagnostic source", "missing or nonlocal diagnostic"
        variants = (
            ("file-link", "test.outputs/file-link.log", (outputs / "file-link.log").as_uri(), unsafe),
            ("directory-link", "test.outputs/directory-link/secret.log", (outputs / "directory-link" / "secret.log").as_uri(), unsafe),
            ("unrequested", "test.outputs/secret.log", (unrequested / "secret.log").as_uri(), "is not in the subpath of"),
            ("traversal", "test.outputs/secret.log", report.as_uri() + "/test.outputs/../../other_test/test.outputs/secret.log", nonlocal_source),
            ("encoded-traversal", "test.outputs/secret.log", report.as_uri() + "/test.outputs/%2e%2e/%2e%2e/other_test/test.outputs/secret.log", nonlocal_source),
            ("external", "test.outputs/secret.log", "https://example.invalid/test.outputs/secret.log", nonlocal_source),
            ("missing", "test.outputs/missing.log", (outputs / "missing.log").as_uri(), "No such file or directory"),
            ("not-regular", "test.outputs/not-regular", (outputs / "not-regular").as_uri(), "diagnostic source is not a regular file"),
            ("name-traversal", "test.outputs/../secret.log", (outputs / "missing.log").as_uri(), "unsafe diagnostic name"),
        )
        for name, output_name, uri, reason in variants:
            with self.subTest(name=name):
                changed = json.loads(json.dumps(events))
                changed[1]["testResult"]["testActionOutput"].extend([
                    {"name": output_name, "uri": uri},
                    {"name": "unrelated.log", "uri": secret.as_uri()},
                ])
                self.save_events(changed)
                self.collect(forbidden_reads=(outside, unrequested), timeout=5)
                proof = json.loads((self.output / "proof.json").read_text())
                self.assertEqual(proof["errors"], [])
                self.assertEqual(proof["cases"], {LABEL: 2})
                self.assertEqual(proof["diagnostics"], [])
                self.assertEqual(len(proof["diagnostic_errors"]), 1, proof["diagnostic_errors"])
                self.assertIn(reason, proof["diagnostic_errors"][0])

    def test_bound_diagnostic_collisions_refuse_before_reading_or_overwriting(self):
        events, report = self.fixture()
        source = report / "test.outputs" / "collision.log"
        source.parent.mkdir()
        source.write_bytes(b"diagnostic bytes\n")
        item = {"name": "test.outputs/collision.log", "uri": source.as_uri()}
        changed = json.loads(json.dumps(events))
        changed[1]["testResult"]["testActionOutput"].extend([item, dict(item)])
        self.save_events(changed)
        self.collect(forbidden_reads=(source,), timeout=5)
        proof = json.loads((self.output / "proof.json").read_text())
        self.assertEqual(proof["errors"], [])
        self.assertEqual(proof["diagnostics"], [])
        self.assertTrue(any("collision" in error for error in proof["diagnostic_errors"]))
        changed[1]["testResult"]["testActionOutput"].pop()
        self.save_events(changed)
        self.collect()
        proof = json.loads((self.output / "proof.json").read_text())
        retained = self.output / proof["diagnostics"][0]["report"]
        retained.write_bytes(b"existing retained evidence\n")
        self.collect(forbidden_reads=(source,), timeout=5, preserve_retained=True)
        proof = json.loads((self.output / "proof.json").read_text())
        self.assertEqual(proof["errors"], [])
        self.assertEqual(proof["cases"], {LABEL: 2})
        self.assertEqual(proof["diagnostics"], [])
        self.assertTrue(any("collision" in error for error in proof["diagnostic_errors"]))
        self.assertEqual(retained.read_bytes(), b"existing retained evidence\n")
        source.unlink()
        os.mkfifo(source)
        self.collect(timeout=5)
        proof = json.loads((self.output / "proof.json").read_text())
        self.assertEqual(proof["errors"], [])
        self.assertEqual(proof["diagnostics"], [])
        self.assertTrue(any("regular file" in error for error in proof["diagnostic_errors"]))

    def test_interrupted_bep_keeps_only_observed_diagnostic_identity_without_certifying_cases(self):
        events, report = self.fixture()
        source = report / "test.outputs" / "partial.log"
        source.parent.mkdir()
        source.write_bytes(b"last observed stage\n")
        events[1]["testResult"]["testActionOutput"].append({
            "name": "test.outputs/partial.log", "uri": source.as_uri(),
        })
        events[1]["id"]["testResult"]["configuration"] = {"id": "observed-config"}
        self.save_events(events[:2])
        (self.output / "bazel-exit-code").unlink()
        self.collect(succeeds=False)
        proof = json.loads((self.output / "proof.json").read_text())
        self.assertEqual(proof["cases"], {})
        self.assertEqual(proof["report_evidence"], {})
        self.assertEqual(proof["termination"], "interrupted")
        self.assertTrue(proof["errors"])
        self.assertEqual(proof["diagnostic_errors"], [])
        self.assertEqual(len(proof["diagnostics"]), 1)
        item = proof["diagnostics"][0]
        self.assertEqual(item["identity"], events[1]["id"]["testResult"])
        self.assertEqual(item["evidence"], "UNVERIFIED")
        self.assertEqual((self.output / item["report"]).read_bytes(), b"last observed stage\n")
        fallback = next(item for item in proof["unverified_reports"] if item["source"].endswith("partial.log"))
        self.assertEqual(fallback["identity"], {"label": LABEL})

    def test_conflicting_diagnostic_digest_and_size_are_not_claimed_retained(self):
        events, report = self.fixture()
        source = report / "test.outputs" / "changed.log"
        source.parent.mkdir()
        source.write_bytes(b"changed diagnostic\n")
        for key, value in (("digest", "0" * 64), ("length", 1)):
            with self.subTest(conflict=key):
                changed = json.loads(json.dumps(events))
                changed[1]["testResult"]["testActionOutput"].append({
                    "name": "test.outputs/changed.log", "uri": source.as_uri(), key: value,
                })
                self.save_events(changed)
                self.collect()
                proof = json.loads((self.output / "proof.json").read_text())
                self.assertEqual(proof["errors"], [])
                self.assertEqual(proof["cases"], {LABEL: 2})
                self.assertEqual(proof["diagnostics"], [])
                self.assertTrue(any(key in error for error in proof["diagnostic_errors"]))
                self.assertFalse(any(path.is_file() for path in (self.output / "diagnostics").rglob("*")))

    def test_unreadable_bound_diagnostic_is_reported_without_claiming_retention(self):
        events, report = self.fixture()
        source = report / "test.outputs" / "unreadable.log"
        source.parent.mkdir()
        source.write_bytes(b"unreadable bytes\n")
        events[1]["testResult"]["testActionOutput"].append({
            "name": "test.outputs/unreadable.log", "uri": source.as_uri(),
        })
        self.save_events(events)
        guard = (
            "import os, runpy, sys\n"
            "source = sys.argv.pop(1)\n"
            "def audit(event, args):\n"
            "    if event == 'open' and args[0] == source and args[2] & os.O_ACCMODE == os.O_RDONLY:\n"
            "        raise PermissionError('fixture diagnostic cannot be read')\n"
            "sys.addaudithook(audit)\n"
            "sys.argv.pop(0)\n"
            "runpy.run_path(sys.argv[0], run_name='__main__')\n"
        )
        result = subprocess.run(
            [sys.executable, "-S", "-B", "-c", guard, source.name, str(HELPER), "collect",
             "--tested-checkout", str(self.tested), "--output", str(self.output)],
            text=True, capture_output=True,
        )
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        proof = json.loads((self.output / "proof.json").read_text())
        self.assertEqual(proof["errors"], [])
        self.assertEqual(proof["cases"], {LABEL: 2})
        self.assertEqual(proof["diagnostics"], [])
        self.assertTrue(any("fixture diagnostic cannot be read" in error for error in proof["diagnostic_errors"]))
        self.assertFalse(any(path.is_file() for path in (self.output / "diagnostics").rglob("*")))

    def test_fallback_diagnostic_destination_collisions_preserve_existing_bytes(self):
        events, report = self.fixture()
        source = report / "test.outputs" / "collision.log"
        source.parent.mkdir()
        source.write_bytes(b"fallback source\n")
        self.save_events(events[:1])
        self.collect(succeeds=False)
        proof = json.loads((self.output / "proof.json").read_text())
        item = next(item for item in proof["unverified_reports"] if item["source"].endswith("collision.log"))
        retained = self.output / item["report"]
        retained.write_bytes(b"existing fallback evidence\n")
        self.collect(succeeds=False, forbidden_reads=(source,), timeout=5, preserve_retained=True)
        proof = json.loads((self.output / "proof.json").read_text())
        self.assertEqual(proof["cases"], {})
        self.assertTrue(proof["errors"])
        self.assertFalse(any(item["source"].endswith("collision.log") for item in proof["unverified_reports"]))
        self.assertTrue(any("collision" in error for error in proof["diagnostic_errors"]))
        self.assertEqual(retained.read_bytes(), b"existing fallback evidence\n")

    def test_fallback_diagnostics_exclude_symlinks_and_unrequested_roots_without_opening_them(self):
        events, report = self.fixture()
        safe = report / "test.outputs" / "nested" / "safe.log"
        safe.parent.mkdir(parents=True)
        safe.write_bytes(b"safe fallback\n")
        outside = self.root / "outside"
        outside.mkdir()
        (outside / "secret.log").write_bytes(b"outside diagnostics\n")
        (safe.parent / "file-link.log").symlink_to(outside / "secret.log")
        (safe.parent / "directory-link").symlink_to(outside, target_is_directory=True)
        unrequested = report.parent / "other_test"
        (unrequested / "test.outputs").mkdir(parents=True)
        (unrequested / "test.outputs" / "secret.log").write_bytes(b"unrequested\n")
        self.save_events(events[:1])
        self.collect(succeeds=False, forbidden_reads=(outside, unrequested), timeout=5)
        proof = json.loads((self.output / "proof.json").read_text())
        self.assertEqual(proof["cases"], {})
        self.assertTrue(proof["errors"])
        self.assertEqual({item["source"] for item in proof["unverified_reports"]}, {
            "example/proof_test/test.xml", "example/proof_test/test.log",
            "example/proof_test/test.outputs/nested/safe.log",
        })
        self.assertCountEqual(
            [error.partition(": /")[0] for error in proof["diagnostic_errors"]],
            [
                f"{LABEL}: cannot retain diagnostic directory symlink",
                f"{LABEL}: cannot retain {safe.parent / 'file-link.log'}: unsafe diagnostic source",
            ],
        )
        item = next(item for item in proof["unverified_reports"] if item["source"].endswith("safe.log"))
        self.assertEqual((self.output / item["report"]).read_bytes(), b"safe fallback\n")
        self.assertEqual(item["identity"], {"label": LABEL})


if __name__ == "__main__":
    unittest.main()
