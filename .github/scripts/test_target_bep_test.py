import json
import unittest

from test_target_fixture import LABEL, TestTargetFixture, generated_xml


class TestTargetProof(TestTargetFixture):
    def test_truncated_utf8_bep_retains_unverified_reports_and_writes_proof(self):
        for mode in ("target-exit", "go-cases"):
            events, files = self.request_fixture(mode)
            for complete_prefix in (False, True):
                with self.subTest(evidence=mode, complete_prefix=complete_prefix):
                    self.save_events(events if complete_prefix else events[:-1])
                    with (self.output / "bep.json").open("ab") as stream:
                        stream.write(b'{"message":"cut \xe2\x82')
                    self.collect(succeeds=False)
                    proof = self.assert_refusal(files)
                    self.assertTrue(any("incomplete or malformed BEP" in error for error in proof["errors"]))

    def test_wrong_shaped_bep_writes_refusal_and_retains_reports(self):
        variants = (
            ("event-array", []),
            ("id-array", {"id": []}),
            ("children-object", {"id": {}, "children": {}}),
            ("child-array", {"id": {}, "children": [[]]}),
            ("child-result-array", {"id": {}, "children": [{"testResult": []}]}),
            ("result-id-array", {"id": {"testResult": []}}),
            ("result-missing-label", {"id": {"testResult": {}}}),
            ("result-label-array", {"id": {"testResult": {"label": []}}}),
            ("result-array", {"id": {"testResult": {"label": LABEL}}, "testResult": []}),
            ("execution-array", {"id": {}, "testResult": {"executionInfo": []}}),
            ("outputs-object", {"id": {}, "testResult": {"testActionOutput": {}}}),
            ("output-array", {"id": {}, "testResult": {"testActionOutput": [[]]}}),
            ("uri-array", {"id": {}, "testResult": {"testActionOutput": [{"name": "test.xml", "uri": []}]}}),
            ("configuration-array", {"id": {"testResult": {"label": LABEL, "configuration": []}}}),
            ("configuration-id-array", {"id": {"testResult": {"label": LABEL, "configuration": {"id": []}}}}),
            ("summary-array", {"id": {"testSummary": {"label": LABEL}}, "testSummary": []}),
            ("configured-array", {"id": {"targetConfigured": {"label": LABEL}}, "configured": []}),
            ("completed-array", {"id": {"targetCompleted": {"label": LABEL}}, "completed": []}),
            ("started-array", {"id": {}, "started": []}),
            ("metadata-array", {"id": {}, "buildMetadata": {"metadata": []}}),
            ("finished-array", {"id": {}, "finished": []}),
            ("exit-code-array", {"id": {}, "finished": {"exitCode": []}}),
        )
        for mode in ("target-exit", "go-cases"):
            events, files = self.request_fixture(mode, labels=(LABEL, "//example:second_test"))
            for name, malformed in variants:
                with self.subTest(evidence=mode, malformed=name):
                    self.save_events([*events[:-1], malformed, events[-1]])
                    self.collect(succeeds=False)
                    proof = self.assert_refusal(files)
                    self.assertTrue(any("incomplete or malformed BEP" in error for error in proof["errors"]))
                    self.assertEqual(set(proof["report_evidence"]), {LABEL, "//example:second_test"})

    def test_malformed_bep_scalars_refuse_before_certification_and_retain_reports(self):
        variants = (
            ("finished", ("exitCode", "code"), False),
            ("finished", ("exitCode", "code"), 0.0),
            ("finished", ("exitCode", "code"), 2147483648),
            ("finished", ("exitCode", "code"), None),
            ("started", ("command",), []),
            ("configured", ("targetKind",), []),
            ("completed", ("success",), "true"),
            ("completed", ("success",), 1),
            ("buildMetadata", ("metadata", "COMMIT_SHA"), []),
            ("buildMetadata", ("metadata", "WORKFLOW_COMMIT_SHA"), False),
            ("testSummary", ("overallStatus",), True),
            ("testSummary", ("totalRunCount",), True),
            ("testSummary", ("totalRunCount",), 1.0),
            ("testSummary", ("runCount",), 1.5),
            ("testSummary", ("runCount",), float("inf")),
            ("testSummary", ("runCount",), -1),
            ("testSummary", ("runCount",), 2147483648),
            ("testSummary", ("shardCount",), True),
            ("testSummary", ("shardCount",), -1),
            ("testSummary", ("totalRunCount",), None),
            ("testSummary", ("runCount",), "1"),
            ("testSummary", ("shardCount",), 1.5),
            ("testSummary", ("totalNumCached",), -1),
            ("testSummary", ("totalNumCached",), True),
            ("testResult", ("status",), ["PASSED"]),
            ("testResult", ("executionInfo", "strategy"), ["remote"]),
            ("testResult", ("executionInfo", "strategy"), None),
            ("testResult", ("cachedLocally",), 0),
            ("testResult", ("executionInfo", "cachedRemotely"), ""),
            ("testResult", ("testActionOutput", 0, "name"), []),
            ("testResult", ("testActionOutput", 0, "uri"), []),
            ("testResult", ("testActionOutput", 0, "digest"), []),
            ("testResult", ("testActionOutput", 0, "length"), True),
            ("testResult", ("testActionOutput", 0, "length"), -1),
            ("testResult", ("testActionOutput", 0, "length"), "1.5"),
            ("testResult", ("testActionOutput", 0, "length"), "9223372036854775808"),
            ("testResult", ("testActionOutput", 0, "length"), "1e10000"),
            ("testResult", ("testAttemptDurationMillis",), True),
            ("testResult", ("testAttemptDurationMillis",), 1.5),
            ("testResult", ("testAttemptDurationMillis",), float("nan")),
            ("testResult", ("testAttemptDurationMillis",), 10 ** 400),
            ("testResult", ("testAttemptDurationMillis",), "x"),
            ("testResult", ("testAttemptDurationMillis",), "Infinity"),
            ("testResult", ("testAttemptDurationMillis",), "-1"),
            ("testResult", ("testAttemptDurationMillis",), None),
            ("testResult", ("testAttemptDurationMillis",), "1e10000"),
            ("testResult", ("testAttemptDuration",), "NaNs"),
            ("testResult", ("testAttemptDuration",), "1.5"),
            ("testResult", ("testAttemptDuration",), "1e10000s"),
            ("testResult", ("testAttemptDuration",), "1.0000000001s"),
            ("testResult", ("testAttemptDuration",), "315576000001s"),
            ("testResult", ("testAttemptDuration",), "-0.001s"),
            ("testResult", ("testAttemptDuration",), None),
            ("testResult", ("testAttemptDuration",), 1.5),
        )
        for mode in ("target-exit", "go-cases"):
            events, files = self.request_fixture(mode)
            for payload, path, value in variants:
                duration_field = path[0] in {"testAttemptDurationMillis", "testAttemptDuration"}
                if path[0] != "totalNumCached" and duration_field != (mode == "go-cases"):
                    continue
                with self.subTest(evidence=mode, payload=payload, path=path, value=value):
                    changed = json.loads(json.dumps(events))
                    field = next(event[payload] for event in changed if payload in event)
                    for key in path[:-1]:
                        field = field[key]
                    field[path[-1]] = value
                    self.save_events(changed)
                    self.collect(succeeds=False)
                    proof = self.assert_refusal(files)
                    self.assertTrue(any("incomplete or malformed BEP" in error for error in proof["errors"]))

    def test_bep_integer_encodings_finite_durations_and_omitted_defaults_pass(self):
        for mode in ("target-exit", "go-cases"):
            events, files = self.request_fixture(mode)
            for name, milliseconds, duration, shard_count, summary_configuration in (
                ("integer-milliseconds", 1500, None, 0, {"id": "fixture-config"}),
                ("string-milliseconds", "1500", None, None, None),
                ("exponent-integer-strings", "15e2", None, 0, {}),
                ("duration-seconds", None, "1.5s", None, {"id": ""}),
                ("duration-nanoseconds", None, "0.000000001s", 0, None),
                ("maximum-milliseconds", "9223372036854775807", None, None, None),
                ("maximum-duration", None, "315576000000.999999999s", 0, None),
                ("both-duration-forms", "1500", "1.5s", None, None),
            ):
                with self.subTest(evidence=mode, encoding=name):
                    changed = json.loads(json.dumps(events))
                    summary = next(event["testSummary"] for event in changed if "testSummary" in event)
                    if summary_configuration is not None:
                        summary_id = next(event["id"]["testSummary"] for event in changed if "testSummary" in event)
                        summary_id["configuration"] = summary_configuration
                    summary.pop("runCount")
                    if shard_count is None:
                        summary.pop("shardCount")
                    else:
                        summary["shardCount"] = shard_count
                    result = next(event["testResult"] for event in changed if "testResult" in event)
                    if name == "integer-milliseconds":
                        result["cachedLocally"] = False
                        result["executionInfo"] = {"strategy": "", "cachedRemotely": False}
                    else:
                        result.pop("cachedLocally", None)
                        result.pop("executionInfo")
                    result.pop("testAttemptDurationMillis", None)
                    if milliseconds is not None:
                        result["testAttemptDurationMillis"] = milliseconds
                    if duration is not None:
                        result["testAttemptDuration"] = duration
                    for output, path in zip(result["testActionOutput"], files[LABEL]):
                        size = path.stat().st_size
                        output["length"] = (
                            f"{size}e0" if name == "exponent-integer-strings"
                            else size if name == "integer-milliseconds" else str(size)
                        )
                    changed[-1]["finished"]["exitCode"].pop("code")
                    if name == "integer-milliseconds":
                        changed[-1].pop("lastMessage")
                        changed[-1]["children"] = [{"buildToolLogs": {}}]
                        changed.append({"id": {"buildToolLogs": {}}, "buildToolLogs": {}, "lastMessage": True})
                    self.save_events(changed)
                    self.collect()
                    proof = json.loads((self.output / "proof.json").read_text())
                    self.assertEqual(proof["errors"], [])
                    self.assertEqual(proof["unverified_reports"], [])
                    self.assertEqual(proof["cases"], {LABEL: 2})
                    self.assertEqual(proof["report_evidence"][LABEL][0]["nested_case_completeness"],
                                     "verified" if mode == "go-cases" else "reported")

    def test_missing_summary_and_missing_attempt_are_refused(self):
        events, report = self.fixture()
        for absent in ("testSummary", "testResult"):
            with self.subTest(absent=absent):
                self.save_events([event for event in events if absent not in event["id"]])
                self.collect(succeeds=False)
                self.assert_refusal({LABEL: [report / "test.xml", report / "test.log"]})

    def test_skipped_incompatible_failed_and_remote_results_are_refused(self):
        events, report = self.fixture()
        for status in ("NO_STATUS", "INCOMPLETE", "FAILED", "FAILED_TO_BUILD", "TOOL_HALTED_BEFORE_TESTING"):
            with self.subTest(status=status):
                events[1]["testResult"]["status"] = status
                self.save_events(events)
                self.collect(succeeds=False)
                self.assert_refusal({LABEL: [report / "test.xml", report / "test.log"]})
        events[1]["testResult"]["status"] = "PASSED"
        events[1]["testResult"]["executionInfo"]["strategy"] = "remote"
        self.save_events(events)
        self.collect(succeeds=False)
        self.assert_refusal({LABEL: [report / "test.xml", report / "test.log"]})

    def test_unrequested_tests_and_wrong_commit_metadata_are_refused(self):
        events, report = self.fixture()
        variants = []
        wrong_label = json.loads(json.dumps(events))
        wrong_label[1]["id"]["testResult"]["label"] = "//extra:unrequested_test"
        variants.append(wrong_label)
        wrong_commit = json.loads(json.dumps(events))
        wrong_commit[0]["buildMetadata"]["metadata"]["COMMIT_SHA"] = "0" * 40
        variants.append(wrong_commit)
        for variant in variants:
            with self.subTest(variant=variant):
                self.save_events(variant)
                self.collect(succeeds=False)
                self.assert_refusal({LABEL: [report / "test.xml", report / "test.log"]})

    def printed(self, result):
        rows = {"attempt": [], "missing": []}
        for line in result.stdout.splitlines():
            kind, *fields = line.split(" ")
            if kind in rows:
                rows[kind].append({"label": fields[0], **dict(field.split("=", 1) for field in fields[1:])})
        return rows["attempt"], rows["missing"]

    def test_each_attempt_is_printed_with_its_own_strategy_and_cases(self):
        labels = (LABEL, "//example:second_test")
        coordinates = ((1, 1, 1), (1, 2, 1), (2, 1, 1), (2, 2, 1), (2, 2, 2))
        strategies = ("linux-sandbox", "local", "processwrapper-sandbox", "worker", "linux-sandbox")
        strategies += strategies[::-1]
        for mode in ("target-exit", "go-cases"):
            with self.subTest(evidence=mode):
                events, files = self.request_fixture(mode, labels=labels, coordinates=coordinates)
                results = [event for event in events if "testResult" in event]
                for event, strategy in zip(results, strategies, strict=True):
                    event["testResult"]["executionInfo"]["strategy"] = strategy
                self.save_events(events)
                cases = [2] * len(results)
                if mode == "target-exit":
                    cases = list(range(1, len(results) + 1))
                    reports = [path for label in labels for path in files[label] if path.suffix == ".xml"]
                    for count, report in zip(cases, reports, strict=True):
                        report.write_text("<testsuite>" + '<testcase name="a"/>' * count + "</testsuite>")
                attempts, missing = self.printed(self.collect())
                self.assertEqual(missing, [])
                self.assertEqual(
                    [(row["label"], row["run"], row["shard"], row["attempt"], row["strategy"], row["cases"]) for row in attempts],
                    [
                        (label, f"{run}/2", f"{shard}/2", str(attempt), strategy, str(count))
                        for (label, (run, shard, attempt)), strategy, count in zip(
                            ((label, place) for label in labels for place in coordinates), strategies, cases, strict=True,
                        )
                    ],
                )
                for row in attempts:
                    self.assertEqual(
                        (row["status"], row["cached_locally"], row["cached_remotely"], row["request"]),
                        ("PASSED", "no", "no", "accepted"),
                    )

    def test_an_accepted_result_shows_as_unknown_what_it_does_not_name(self):
        events, _ = self.fixture()
        for name, execution, strategy, remotely in (
            ("no execution info", None, "UNKNOWN", "UNKNOWN"),
            ("empty strategy", {"strategy": "", "cachedRemotely": False}, "UNKNOWN", "no"),
            ("no strategy", {"cachedRemotely": False}, "UNKNOWN", "no"),
            ("other words", {"strategy": "some other words"}, "UNKNOWN", "no"),
            ("a long word", {"strategy": "x" * 100_000}, "UNKNOWN", "no"),
            ("a second line", {"strategy": "linux-sandbox\nattempt forged"}, "UNKNOWN", "no"),
            ("no cache flag", {"strategy": "linux-sandbox"}, "linux-sandbox", "no"),
        ):
            with self.subTest(name):
                changed = json.loads(json.dumps(events))
                del changed[1]["testResult"]["executionInfo"]
                if execution is not None:
                    changed[1]["testResult"]["executionInfo"] = execution
                self.save_events(changed)
                result = self.collect()
                [row], missing = self.printed(result)
                self.assertEqual((row["strategy"], row["cached_remotely"], row["request"], missing), (strategy, remotely, "accepted", []))
                self.assertLess(len(result.stdout), 1000)
        self.fixture(xml=generated_xml("shell proof executed\n"))
        [row], _ = self.printed(self.collect())
        self.assertEqual((row["strategy"], row["cases"], row["request"]), ("local", "UNKNOWN", "accepted"))

    def test_a_refused_request_prints_its_results_and_certifies_no_case(self):
        def changes(events, report):
            result, summary = events[1]["testResult"], events[2]["testSummary"]
            return {
                "failed": (lambda: result.update(status="FAILED"), [{"status": "FAILED"}], None),
                "a status outside the set": (lambda: result.update(status="SECRET words"), [{"status": "UNKNOWN"}], None),
                "an empty result": (
                    lambda: result.clear(),
                    [{"status": "UNKNOWN", "strategy": "UNKNOWN", "cached_locally": "UNKNOWN", "cached_remotely": "UNKNOWN"}], None,
                ),
                "reused": (
                    lambda: result.update(cachedLocally=True, executionInfo={"strategy": "remote cache hit", "cachedRemotely": True}),
                    [{"strategy": "UNKNOWN", "cached_locally": "yes", "cached_remotely": "yes"}], None,
                ),
                "a report that quotes itself": (
                    lambda: (report / "test.xml").write_text('<testsuite tests="SECRET words"><testcase name="a"/></testsuite>'), [{"status": "PASSED"}], None,
                ),
                "a skipped case": (
                    lambda: (report / "test.xml").write_text('<testsuite><testcase name="SECRET words"><skipped/></testcase></testsuite>'), [{"status": "PASSED"}], None,
                ),
                "two results of one attempt": (
                    lambda: events.insert(2, {"id": events[1]["id"], "testResult": {**result, "executionInfo": {"strategy": "linux-sandbox"}}}),
                    [{"strategy": "local", "attempt": "1"}, {"strategy": "linux-sandbox", "attempt": "1"}], None,
                ),
                "no attempt number": (lambda: events[1]["id"]["testResult"].pop("attempt"), [{"run": "1/1", "attempt": "UNKNOWN"}], None),
                "missing shards": (lambda: summary.update(shardCount=3), [{"shard": "1/3"}], "2/3"),
                "a shard above the declared count": (lambda: events[1]["id"]["testResult"].update(shard=2), [{"shard": "2/1"}], "1/1"),
                "a run above the declared count": (lambda: events[1]["id"]["testResult"].update(run=2), [{"run": "2/1"}], "1/1"),
                "no shard number": (lambda: events[1]["id"]["testResult"].pop("shard"), [{"run": "1/1", "shard": "UNKNOWN/1"}], "1/1"),
                "no result": (lambda: events.pop(1), [], "1/1"),
                "a result and no summary": (lambda: events.pop(2), [{"run": "1/UNKNOWN", "shard": "1/UNKNOWN", "strategy": "local"}], "UNKNOWN"),
                "a nonzero exit code": (
                    lambda: (events[3]["finished"]["exitCode"].update(code=8), (self.output / "bazel-exit-code").write_text("8\n")),
                    [{"status": "PASSED", "strategy": "local"}], None,
                ),
                "an interrupted client": (lambda: (self.output / "bazel-exit-code").write_text("-15\n"), [], "UNKNOWN"),
            }

        for name in changes(*self.fixture()):
            with self.subTest(name):
                events, report = self.fixture()
                change, expected, absent = changes(events, report)[name]
                change()
                self.save_events(events)
                result = self.collect(succeeds=False)
                attempts, missing = self.printed(result)
                self.assertEqual([{key: row[key] for key in want} for row, want in zip(attempts, expected, strict=True)], expected)
                self.assertEqual({row["cases"] for row in attempts} | {"UNKNOWN"}, {"UNKNOWN"})
                self.assertEqual({row["request"] for row in attempts + missing}, {"refused"})
                self.assertEqual([row["results"] for row in missing], [absent] if absent else [])
                self.assertNotIn("SECRET", result.stdout)

    def test_a_request_without_labels_prints_that_nothing_is_known(self):
        events, _ = self.fixture()
        request = json.loads((self.output / "request.json").read_text())
        (self.output / "request.json").write_text(json.dumps({**request, "labels": []}))
        self.save_events(events)
        attempts, missing = self.printed(self.collect(succeeds=False))
        self.assertEqual((attempts, missing), ([], [{"label": "NONE", "results": "UNKNOWN", "request": "refused"}]))


if __name__ == "__main__":
    unittest.main()
