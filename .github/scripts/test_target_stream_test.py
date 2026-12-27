import json
import unittest

from test_target_fixture import LABEL, XML, TestTargetFixture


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
            variants = (
                ("missing-last-message", no_last, b""),
                ("missing-finish", events[:-1], b""),
                ("finish-without-exit", no_exit, b""),
                ("truncated-json-after-finish", events, b'{"unfinished":'),
                ("finish-under-progress-id", wrong_finish_id, b""),
                ("unmatched-finish-id", [*events[:-1], unmatched_finish_id, events[-1]], b""),
                ("duplicate-finish", [*events[:-1], duplicate_finish, events[-1]], b""),
                ("failed-then-successful-finish", [*events[:-1], failed_finish, events[-1]], b""),
                ("decoder-depth-before-finish", events[:-1], decoder_depth),
                ("decoder-depth-after-finish", events, decoder_depth),
            )
            for name, prefix, suffix in variants:
                with self.subTest(evidence=mode, name=name):
                    self.save_events(prefix)
                    if suffix:
                        with (self.output / "bep.json").open("ab") as stream:
                            stream.write(suffix)
                    self.collect(succeeds=False)
                    self.assert_refusal(files)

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


if __name__ == "__main__":
    unittest.main()
