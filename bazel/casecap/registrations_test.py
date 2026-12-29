"""Controls for snapshot registration comparison."""

import hashlib
import json
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest import TestCase

from casecap.registrations import compare_target, read_bundle


TARGET = "//pkg:test"
ENTRY = "pkg/entry.test.ts"


def location(line):
    return [ENTRY, line, 1]


def suite(title, occurrence, line):
    return {"title": title, "occurrence": occurrence, "site": location(line), "caller": None}


def row(limit, scope=(), *, line=30, name="case"):
    return {"entry": ENTRY, "kind": "row", "name": name, "suite": list(scope), "occurrence": 1,
            "site": location(line), "caller": None, "operand": limit, "default": 5000,
            "timeout": limit, "preload": False}


def receipt(rows):
    return {"format": 1, "target": TARGET, "bun": "1.4.4", "entries": [ENTRY], "rows": rows}


class RegistrationBundleTest(TestCase):
    def test_a_consistent_but_untrusted_recorder_digest_refuses(self):
        expected_recorder = hashlib.sha256(b"trusted recorder").hexdigest()
        substitute = hashlib.sha256(b"different recorder").hexdigest()
        with TemporaryDirectory() as scratch:
            root = Path(scratch)
            manifest = {"format": 1}
            for side, invocation in (("base", "7ae15c60-af45-453e-a27e-4d9015b34a90"),
                                     ("head", "ca07399e-14c7-4902-8507-46826562c5c5")):
                target_digest = hashlib.sha256(TARGET.encode()).hexdigest()
                name = f"{side}/{target_digest}.json"
                path = root / name
                path.parent.mkdir()
                content = json.dumps(receipt([row(5000)])).encode()
                path.write_bytes(content)
                manifest[side] = {"snapshot": side, "side": side, "invocation": invocation,
                                  "recorder_digest": substitute,
                                  "targets": {TARGET: {"file": name, "digest": hashlib.sha256(content).hexdigest()}}}
            binding = root / "manifest.json"
            binding.write_text(json.dumps(manifest))
            args = (root, "head", "base", "head", [TARGET], [TARGET])
            with self.assertRaisesRegex(ValueError, "UNKNOWN.*recorder"):
                read_bundle(*args, recorder_digest=expected_recorder)
            for side in ("base", "head"):
                manifest[side]["recorder_digest"] = expected_recorder
            binding.write_text(json.dumps(manifest))
            self.assertEqual(read_bundle(*args, recorder_digest=expected_recorder),
                             ({TARGET: receipt([row(5000)])}, {TARGET: receipt([row(5000)])}))
            incomplete = receipt([row(5000)])
            for field in ("entry", "suite", "occurrence"):
                with self.subTest(missing_identity=field):
                    malformed = dict(incomplete["rows"][0])
                    del malformed[field]
                    content = json.dumps(receipt([malformed])).encode()
                    head_record = manifest["head"]["targets"][TARGET]
                    (root / head_record["file"]).write_bytes(content)
                    head_record["digest"] = hashlib.sha256(content).hexdigest()
                    binding.write_text(json.dumps(manifest))
                    with self.assertRaisesRegex(ValueError, "UNKNOWN.*receipt"):
                        read_bundle(*args, recorder_digest=expected_recorder)


class RegistrationComparisonTest(TestCase):
    def compare(self, prior, current, *, default=5000, before_anchors=None, head_anchors=None):
        before, head = receipt(prior), receipt(current)
        return compare_target(before, head, default, default, before_anchors or {}, head_anchors or {})

    def test_same_title_rows_in_different_suites_do_not_share_budgets(self):
        north = [suite("north", 1, 10)]
        south = [suite("south", 1, 20)]
        prior = [row(20000, north), row(5000, south)]
        current = [row(20000, south), row(5000, north)]
        self.assertTrue(any("south" in problem and "5000 to 20000" in problem
                            for problem in self.compare(prior, current, default=30000)))

    def test_a_complete_empty_entry_refuses_even_when_it_was_already_empty(self):
        self.assertTrue(any(ENTRY in problem and "no registrations" in problem
                            for problem in self.compare([], [])))

    def test_equal_regroupings_spend_each_old_budget_once(self):
        scope = [suite("same suite", 1, 10)]
        prior = [row(20000, scope, line=30), row(20000, scope, line=31)]
        current = [row(20000, scope, line=45), row(20000, scope, line=46)]
        self.assertEqual(self.compare(prior, current), [])
        self.assertTrue(self.compare(prior, current + [row(20000, scope, line=47)]))

    def test_repeated_suite_uses_lowest_bound_when_the_anchors_disagree(self):
        first = [suite("same", 1, 10)]
        second = [suite("same", 2, 20)]
        prior = [row(20000, first, line=30), row(5000, second, line=40)]
        current = [row(20000, first, line=40)]
        anchors = {tuple(location(10)): "first caller", tuple(location(20)): "second caller",
                   tuple(location(30)): "high row", tuple(location(40)): "low row"}
        problems = self.compare(prior, current, default=30000,
                                before_anchors=anchors, head_anchors=anchors)
        self.assertTrue(any("ambiguous suite identity" in problem and "5000 to 20000" in problem
                            for problem in problems))

    def test_same_title_reorder_spends_the_same_budgets_without_source_frames(self):
        first = [{**suite("same", 1, 10), "site": None}]
        second = [{**suite("same", 2, 20), "site": None}]
        before = [{**row(20000, first), "site": None}, {**row(5000, second), "site": None}]
        after = [{**row(5000, first), "site": None}, {**row(20000, second), "site": None}]
        self.assertEqual(self.compare(before, after), [])
        problems = self.compare(before, [{**row(20000, first), "site": None}])
        self.assertTrue(any(f"{ENTRY}: Bun case same > case" in problem
                            and "5000 to 20000" in problem and "ambiguous suite identity" in problem
                            for problem in problems))

    def test_ordinary_hooks_keep_their_own_declaration_budgets(self):
        before = receipt([
            {**row(20000, line=30, name="beforeAll"), "kind": "hook"},
            {**row(5000, line=40, name="beforeAll"), "kind": "hook", "occurrence": 2},
        ])
        after = receipt([
            {**row(20000, line=35, name="beforeAll"), "kind": "hook"},
        ])
        earlier = {tuple(location(30)): "setup helper", tuple(location(40)): "warm helper"}
        retained = {tuple(location(35)): "setup helper"}
        moved = {tuple(location(35)): "warm helper"}
        self.assertEqual(compare_target(before, after, 5000, 5000, {}, {},
                                        before_hooks=earlier, head_hooks=retained), [])
        problems = compare_target(before, after, 5000, 5000, {}, {},
                                  before_hooks=earlier, head_hooks=moved)
        self.assertTrue(any("hook beforeAll" in problem and "5000 to 20000" in problem for problem in problems))
