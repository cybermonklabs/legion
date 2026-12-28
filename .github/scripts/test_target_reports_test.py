import json
import unittest

from test_target_fixture import GO_LOG, GO_XML, LABEL, XML, TestTargetFixture


class TestTargetProof(TestTargetFixture):
    def test_an_unreadable_report_encoding_keeps_its_refusal_and_diagnostics(self):
        labels = (LABEL, "//example:second_test")
        for mode in ("target-exit", "go-cases"):
            _, files = self.request_fixture(mode, labels=labels)
            xml = GO_XML if mode == "go-cases" else XML
            for unsupported in labels:
                with self.subTest(evidence=mode, unsupported=unsupported):
                    for label in labels:
                        report = next(path for path in files[label] if path.suffix == ".xml")
                        declaration = '<?xml version="1.0" encoding="unsupported-example"?>' if label == unsupported else ""
                        report.write_text(declaration + xml)
                    self.collect(succeeds=False)
                    proof = self.assert_refusal(files)
                    valid = next(label for label in labels if label != unsupported)
                    self.assertEqual(len(proof["report_evidence"][valid]), 1)
                    self.assertTrue(any("unsupported-example" in error for error in proof["errors"]))
                    request = json.loads((self.output / "request.json").read_text())
                    request["labels"].reverse()
                    (self.output / "request.json").write_text(json.dumps(request))
                    self.collect(succeeds=False)
                    proof = self.assert_refusal(files)
                    self.assertTrue(any("unsupported-example" in error for error in proof["errors"]))
                    valid = next(label for label in labels if label != unsupported)
                    self.assertEqual(len(proof["report_evidence"][valid]), 1)

    def test_complete_multi_label_run_and_shard_requests_publish_all_cases(self):
        labels = (LABEL, "//example:second_test")
        coordinates = ((1, 1, 1), (1, 2, 1), (2, 1, 1), (2, 2, 2), (2, 2, 1))
        for mode in ("target-exit", "go-cases"):
            with self.subTest(evidence=mode):
                self.request_fixture(mode, labels=labels, coordinates=coordinates)
                self.collect()
                proof = json.loads((self.output / "proof.json").read_text())
                self.assertEqual(proof["errors"], [])
                self.assertEqual(proof["unverified_reports"], [])
                self.assertEqual(proof["cases"], {label: 10 for label in labels})
                for label in labels:
                    records = proof["report_evidence"][label]
                    self.assertEqual(len(records), 5)
                    self.assertEqual({(row["run"], row["shard"], row["attempt"]) for row in records}, set(coordinates))
                    for record in records:
                        self.assertEqual(record["cases"], 2)
                        self.assertEqual(record["nested_case_completeness"], "verified" if mode == "go-cases" else "reported")
                        self.assertEqual(record["provenance"], "go_test2json_and_xml" if mode == "go-cases" else "test_xml")
                        destination = self.output / "test-reports" / "example" / label.split(":")[1] / (
                            f"run-{record['run']}-shard-{record['shard']}-attempt-{record['attempt']}"
                        )
                        self.assertEqual((destination / "test.xml").read_bytes(), (GO_XML if mode == "go-cases" else XML).encode())
                        self.assertEqual((destination / "test.log").read_bytes(),
                                         GO_LOG.encode() if mode == "go-cases" else b"both cases executed\n")
                        if mode == "go-cases":
                            self.assertEqual(record["native"], "//example:native")
                            self.assertEqual(record["configuration"], "fixture-config")
                            converted = [json.loads(line) for line in (self.output / record["events"]).read_text().splitlines()]
                            self.assertEqual({row["Test"] for row in converted if row["Action"] == "pass" and row.get("Test")},
                                             {"TestAlpha", "TestBeta"})

    def test_invalid_and_duplicate_attempt_coordinates_withdraw_all_cases(self):
        for mode in ("target-exit", "go-cases"):
            events, files = self.request_fixture(mode, coordinates=((1, 1, 1), (1, 1, 2)))
            for name, value in (
                ("run", 0), ("shard", -1), ("attempt", "2"), ("attempt", True), ("duplicate", 1),
                ("run", 2147483648), ("shard", 1.5), ("attempt", 10 ** 400),
            ):
                with self.subTest(evidence=mode, coordinate=name, value=value):
                    changed = json.loads(json.dumps(events))
                    second = [event for event in changed if "testResult" in event][1]
                    second["id"]["testResult"]["attempt" if name == "duplicate" else name] = value
                    self.save_events(changed)
                    self.collect(succeeds=False)
                    proof = self.assert_refusal(files)
                    self.assertTrue(any("invalid or duplicate run/shard/attempt" in error for error in proof["errors"]))

    def test_missing_first_and_gapped_attempt_histories_withdraw_all_cases(self):
        for mode in ("target-exit", "go-cases"):
            events, files = self.request_fixture(mode, coordinates=((1, 1, 1), (1, 1, 2), (1, 2, 1)))
            for name, shard, attempt, replacement in (
                ("missing-first-in-one-shard", 2, 1, 2),
                ("gap-in-one-shard", 1, 2, 2147483647),
            ):
                with self.subTest(evidence=mode, history=name):
                    changed = json.loads(json.dumps(events))
                    for event in changed:
                        identities = [event["id"]["testResult"]] if "testResult" in event else []
                        identities.extend(child["testResult"] for child in event.get("children", []) if "testResult" in child)
                        for identity in identities:
                            if (identity["shard"], identity["attempt"]) == (shard, attempt):
                                identity["attempt"] = replacement
                    self.save_events(changed)
                    self.collect(succeeds=False)
                    proof = self.assert_refusal(files)
                    self.assertEqual(len(proof["report_evidence"][LABEL]), 3)
                    self.assertTrue(any("noncontiguous test attempts" in error for error in proof["errors"]))

    def test_out_of_range_run_and_shard_coordinates_withdraw_all_cases(self):
        for mode in ("target-exit", "go-cases"):
            events, files = self.request_fixture(mode, coordinates=((1, 1, 1), (1, 1, 2)))
            for coordinate in ("run", "shard"):
                with self.subTest(evidence=mode, coordinate=coordinate):
                    changed = json.loads(json.dumps(events))
                    for event in changed:
                        if "testResult" in event:
                            event["id"]["testResult"][coordinate] = 2
                        for child in event.get("children", []):
                            if "testResult" in child:
                                child["testResult"][coordinate] = 2
                    self.save_events(changed)
                    self.collect(succeeds=False)
                    proof = self.assert_refusal(files)
                    self.assertEqual(len(proof["report_evidence"][LABEL]), 2)
                    self.assertTrue(any("missing run or shard" in error for error in proof["errors"]))

    def test_one_missing_or_nonpassing_label_withdraws_the_whole_request_in_either_order(self):
        labels = (LABEL, "//example:second_test")
        for mode in ("target-exit", "go-cases"):
            events, files = self.request_fixture(mode, labels=labels)
            for bad_label in labels:
                for defect in ("missing", "nonpassing", "missing-log", "skipped-xml"):
                    with self.subTest(evidence=mode, bad_label=bad_label, defect=defect):
                        for label in labels:
                            for path in files[label]:
                                path.write_bytes(
                                    (GO_XML if mode == "go-cases" else XML).encode() if path.suffix == ".xml"
                                    else GO_LOG.encode() if mode == "go-cases" else b"both cases executed\n"
                                )
                        changed = json.loads(json.dumps(events))
                        if defect == "missing":
                            changed = [
                                event for event in changed
                                if not (event["id"].get("testResult", {}).get("label") == bad_label
                                        or event["id"].get("testSummary", {}).get("label") == bad_label)
                            ]
                        elif defect == "nonpassing":
                            for event in changed:
                                if event["id"].get("testResult", {}).get("label") == bad_label:
                                    event["testResult"]["status"] = "FAILED"
                                if event["id"].get("testSummary", {}).get("label") == bad_label:
                                    event["testSummary"]["overallStatus"] = "FAILED"
                        elif defect == "missing-log":
                            next(path for path in files[bad_label] if path.suffix == ".log").unlink()
                        else:
                            path = next(path for path in files[bad_label] if path.suffix == ".xml")
                            path.write_text('<testsuite tests="1"><testcase name="skip"><skipped/></testcase></testsuite>')
                        available = {label: [path for path in paths if path.is_file()] for label, paths in files.items()}
                        self.save_events(changed)
                        self.collect(succeeds=False)
                        proof = self.assert_refusal(available)
                        valid_label = next(label for label in labels if label != bad_label)
                        self.assertEqual(len(proof["report_evidence"][valid_label]), 1)
                        if defect == "nonpassing":
                            self.assertTrue(any("attempt status is FAILED" in error for error in proof["errors"]))
                        request = json.loads((self.output / "request.json").read_text())
                        request["labels"].reverse()
                        (self.output / "request.json").write_text(json.dumps(request))
                        self.collect(succeeds=False)
                        self.assert_refusal(available)

    def test_utf8_and_utf16_reports_preserve_mode_appropriate_case_evidence(self):
        for mode in ("target-exit", "go-cases"):
            _, files = self.request_fixture(mode)
            xml = GO_XML if mode == "go-cases" else XML
            for encoding in ("UTF-8", "UTF-16"):
                with self.subTest(evidence=mode, encoding=encoding):
                    report = next(path for path in files[LABEL] if path.suffix == ".xml")
                    content = ('<?xml version="1.0" encoding="' + encoding + '"?>' + xml).encode(encoding)
                    report.write_bytes(content)
                    self.collect()
                    proof = json.loads((self.output / "proof.json").read_text())
                    self.assertEqual(proof["errors"], [])
                    self.assertEqual(proof["cases"], {LABEL: 2})
                    self.assertEqual(proof["report_evidence"][LABEL][0]["nested_case_completeness"],
                                     "verified" if mode == "go-cases" else "reported")
                    retained = self.output / "test-reports/example/proof_test/run-1-shard-1-attempt-1/test.xml"
                    self.assertEqual(retained.read_bytes(), content)

    def test_missing_skipped_disabled_failed_and_miscounted_cases_are_refused(self):
        _, report = self.fixture()
        for xml in (
            '<testsuite tests="0"/>',
            '<testsuite tests="1"><testcase name="skip"><skipped/></testcase></testsuite>',
            '<testsuite tests="1" skipped="1"><testcase name="skip"/></testsuite>',
            '<testsuite tests="1"><testcase name="off" status="notrun"/></testsuite>',
            '<testsuite tests="1" disabled="1"><testcase name="off"/></testsuite>',
            '<testsuite tests="1"><testcase name="bad"><failure/></testcase></testsuite>',
            '<testsuite tests="2"><testcase name="missing"/></testsuite>',
            '<testsuite tests="1">',
            '<testsuite tests="1"><testcase/></testsuite>',
        ):
            with self.subTest(xml=xml):
                (report / "test.xml").write_text(xml)
                self.collect(succeeds=False)
                self.assert_refusal({LABEL: [report / "test.xml", report / "test.log"]})

    def test_missing_reports_and_escaping_report_paths_are_refused(self):
        events, report = self.fixture()
        (report / "test.log").unlink()
        self.collect(succeeds=False)
        self.assert_refusal({LABEL: [report / "test.xml"]})
        outside = self.root / "outside.xml"
        outside.write_text(XML)
        events[1]["testResult"]["testActionOutput"][0]["uri"] = outside.as_uri()
        self.save_events(events)
        self.collect(succeeds=False)
        self.assert_refusal({LABEL: [report / "test.xml"]})

    def test_failed_attempt_retains_reports_missing_from_result_outputs(self):
        events, report = self.fixture()
        events[1]["testResult"].update(status="FAILED", testActionOutput=[])
        events[2]["testSummary"]["overallStatus"] = "FAILED"
        (report / "test.log").write_bytes(b"failure\x00details\n")
        self.save_events(events)
        self.collect(succeeds=False)
        self.assert_refusal({LABEL: [report / "test.xml", report / "test.log"]})

    def test_unverified_report_scan_does_not_follow_requested_label_symlinks(self):
        events, report = self.fixture()
        outside = self.root / "outside-target"
        report.rename(outside)
        report.symlink_to(outside, target_is_directory=True)
        self.save_events(events[:1])
        self.collect(succeeds=False)
        proof = json.loads((self.output / "proof.json").read_text())
        self.assertEqual(proof["cases"], {})
        self.assertEqual(proof.get("unverified_reports", []), [])
        retained = self.output / "unverified-reports"
        self.assertEqual(list(retained.rglob("*.xml")) if retained.exists() else [], [])


if __name__ == "__main__":
    unittest.main()
