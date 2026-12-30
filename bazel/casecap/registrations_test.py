"""Controls for snapshot registration comparison."""

import hashlib
import json
from collections import Counter
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest import TestCase
from uuid import uuid4

from casecap.capture_bun_registrations_test import write_build_events
from casecap.registrations import PROCESS_ROW, compare_target, read_bundle, source_positions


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


def receipt(rows, *, scopes=None):
    if scopes is None:
        descriptors = {}
        for record in rows:
            for i in range(1, len(record["suite"]) + 1):
                ancestry = record["suite"][:i]
                key = tuple((item["title"], item["occurrence"]) for item in ancestry)
                descriptors.setdefault(key, {"entry": ENTRY, "suite": ancestry})
        scopes = list(descriptors.values())
    occurrences = Counter()
    numbered = []
    for record in rows:
        path = tuple((item["title"], item["occurrence"]) for item in record["suite"])
        key = record["entry"], path, record["kind"], record["name"]
        occurrences[key] += 1
        numbered.append({**record, "occurrence": occurrences[key]})
    return {"format": 1, "target": TARGET, "bun": "1.4.4", "entries": [ENTRY], "scopes": scopes, "rows": numbered}


def captured(rows, entries=(ENTRY,)):
    return {**receipt(rows), "format": 2, "directory": "pkg", "arguments": [],
            "entries": list(entries), "defaults": [{"entry": entry, "worker": False, "setters": []}
                                                   for entry in entries]}


def write_evidence(root, relative, data):
    blob = json.dumps(data).encode()
    path = root / relative
    path.parent.mkdir(exist_ok=True)
    path.write_bytes(blob)
    return {"file": relative, "digest": hashlib.sha256(blob).hexdigest()}


def snapshot(root, side, capture, entries, recorder):
    token = hashlib.sha256(TARGET.encode()).hexdigest()
    registration, invocation = str(uuid4()), str(uuid4())
    discovery = write_evidence(root, f"{side}/{token}.discovery.json", {
        "format": 1, "target": TARGET, "bun": "1.4.4", "directory": "pkg", "arguments": [],
        "entries": list(entries),
    })
    discovery.update(side=side, snapshot=side, invocation=invocation)
    recording = write_evidence(root, f"{side}/{token}.json", capture)
    write_build_events(
        root / f"{side}.discovery.bep.json", invocation, root,
        {TARGET: {"name": "test.outputs/discovery.json", "digest": discovery["digest"]}},
        metadata={"LEGION_BUN_DISCOVERY": json.dumps([side, side, registration, None], separators=(",", ":"))},
    )
    return {"snapshot": side, "side": side, "invocation": registration, "discovery_invocation": invocation,
            "recorder_digest": recorder, "targets": {TARGET: {**recording, "discovery": discovery}}}


class RegistrationBundleTest(TestCase):
    def test_a_consistent_but_untrusted_recorder_digest_refuses(self):
        expected_recorder = hashlib.sha256(b"trusted recorder").hexdigest()
        substitute = hashlib.sha256(b"different recorder").hexdigest()
        with TemporaryDirectory() as scratch:
            root = Path(scratch)
            complete = captured([row(5000)])
            manifest = {"format": 2, **{side: snapshot(root, side, complete, [ENTRY], substitute)
                                      for side in ("base", "head")}}
            binding = root / "manifest.json"
            binding.write_text(json.dumps(manifest))
            args = (root, "head", "base", "head", [TARGET], [TARGET])
            with self.assertRaisesRegex(ValueError, "UNKNOWN.*recorder"):
                read_bundle(*args, recorder_digest=expected_recorder)
            for side in ("base", "head"):
                manifest[side]["recorder_digest"] = expected_recorder
            binding.write_text(json.dumps(manifest))
            self.assertEqual(read_bundle(*args, recorder_digest=expected_recorder),
                             ({TARGET: complete}, {TARGET: complete}))
            malformed = {"missing scopes": {key: value for key, value in complete.items() if key != "scopes"}}
            for field in ("entry", "suite", "occurrence"):
                record = {key: value for key, value in complete["rows"][0].items() if key != field}
                malformed[f"missing row {field}"] = {**complete, "rows": [record]}
            for problem, receipt_data in malformed.items():
                with self.subTest(problem=problem):
                    content = json.dumps(receipt_data).encode()
                    head_record = manifest["head"]["targets"][TARGET]
                    (root / head_record["file"]).write_bytes(content)
                    head_record["digest"] = hashlib.sha256(content).hexdigest()
                    binding.write_text(json.dumps(manifest))
                    with self.assertRaisesRegex(ValueError, "UNKNOWN.*receipt"):
                        read_bundle(*args, recorder_digest=expected_recorder)

    def test_discovery_must_match_each_receipt_in_both_directions(self):
        removed = "pkg/removed.test.ts"
        selected = [ENTRY, removed]
        both = captured([row(5000), {**row(5000), "entry": removed}], selected)
        single = captured([row(5000)])
        recorder = hashlib.sha256(b"trusted recorder").hexdigest()
        with TemporaryDirectory() as scratch:
            root = Path(scratch)
            args = (root, "head", "base", "head", [TARGET], [TARGET])
            for mutation, captures, lists in (
                ("clean", (both, both), (selected, selected)),
                ("base omitted selected", (single, both), (selected, selected)),
                ("head omitted selected", (both, single), (selected, selected)),
                ("base recorded undeclared", (both, single), ([ENTRY], [ENTRY])),
                ("head recorded undeclared", (single, both), ([ENTRY], [ENTRY])),
            ):
                with self.subTest(mutation=mutation):
                    manifest = {"format": 2, **{
                        side: snapshot(root, side, capture, entries, recorder)
                        for side, capture, entries in zip(("base", "head"), captures, lists, strict=True)
                    }}
                    (root / "manifest.json").write_text(json.dumps(manifest))
                    if mutation == "clean":
                        self.assertEqual(read_bundle(*args, recorder_digest=recorder), ({TARGET: both}, {TARGET: both}))
                    else:
                        detail = mutation.split(" ", 1)
                        with self.assertRaisesRegex(ValueError, f"UNKNOWN: {detail[0]}.*{detail[1]}.*removed"):
                            read_bundle(*args, recorder_digest=recorder)

    def test_matching_entry_lists_do_not_excuse_discovery_identity(self):
        recorder = hashlib.sha256(b"trusted recorder").hexdigest()
        with TemporaryDirectory() as scratch:
            root = Path(scratch)
            capture = captured([row(5000)])
            manifest = {"format": 2, **{side: snapshot(root, side, capture, [ENTRY], recorder)
                                      for side in ("base", "head")}}
            discovery = manifest["head"]["targets"][TARGET]["discovery"]
            args = (root, "head", "base", "head", [TARGET], [TARGET])
            for field in ("side", "snapshot", "invocation"):
                with self.subTest(field=field):
                    correct = discovery[field]
                    discovery[field] = manifest["base"]["targets"][TARGET]["discovery"][field]
                    (root / "manifest.json").write_text(json.dumps(manifest))
                    with self.assertRaisesRegex(ValueError, "UNKNOWN: invalid head Bun discovery"):
                        read_bundle(*args, recorder_digest=recorder)
                    discovery[field] = correct

    def test_consistent_stale_discovery_uuid_refuses_despite_unchanged_entries(self):
        recorder = hashlib.sha256(b"trusted recorder").hexdigest()
        with TemporaryDirectory() as scratch:
            root = Path(scratch)
            capture = captured([row(5000)])
            manifest = {"format": 2, **{side: snapshot(root, side, capture, [ENTRY], recorder)
                                      for side in ("base", "head")}}
            binding = root / "manifest.json"
            binding.write_text(json.dumps(manifest))
            args = (root, "head", "base", "head", [TARGET], [TARGET])
            self.assertEqual(read_bundle(*args, recorder_digest=recorder), ({TARGET: capture}, {TARGET: capture}))
            for side in ("base", "head"):
                with self.subTest(side=side):
                    record = manifest[side]
                    discovery = record["targets"][TARGET]["discovery"]
                    completed = record["discovery_invocation"]
                    record["discovery_invocation"] = discovery["invocation"] = str(uuid4())
                    binding.write_text(json.dumps(manifest))
                    with self.assertRaisesRegex(
                        ValueError, f"UNKNOWN: {side} Bun discovery: .*completed capture invocation",
                    ):
                        read_bundle(*args, recorder_digest=recorder)
                    record["discovery_invocation"] = discovery["invocation"] = completed

    def test_empty_side_needs_no_events_and_base_replay_reuses_the_verified_base(self):
        recorder = hashlib.sha256(b"trusted recorder").hexdigest()
        with TemporaryDirectory() as scratch:
            root = Path(scratch)
            capture = captured([row(5000)])
            base = snapshot(root, "base", capture, [ENTRY], recorder)
            head = {"snapshot": "head", "side": "head", "invocation": None, "discovery_invocation": None,
                    "recorder_digest": recorder, "targets": {}}
            (root / "manifest.json").write_text(json.dumps({"format": 2, "base": base, "head": head}))
            expected = {TARGET: capture}
            self.assertEqual(
                read_bundle(root, "head", "base", "head", [TARGET], [], recorder_digest=recorder, allow_empty=True),
                (expected, {}),
            )
            args = (root, "base", "base", "base", [TARGET], [TARGET])
            self.assertEqual(read_bundle(*args, recorder_digest=recorder), (expected, expected))
            (root / "base.discovery.bep.json").unlink()
            with self.assertRaisesRegex(ValueError, "base Bun discovery: .*base.discovery.bep.json"):
                read_bundle(*args, recorder_digest=recorder)


class RegistrationComparisonTest(TestCase):
    def compare(self, prior, current, *, default=5000, before_anchors=None, head_anchors=None,
                before_scopes=None, head_scopes=None):
        before = receipt(prior, scopes=before_scopes)
        head = receipt(current, scopes=head_scopes)
        return compare_target(before, head, default, default, before_anchors or {}, head_anchors or {})

    def test_a_new_row_uses_the_existing_actions_base_default(self):
        before = receipt([row(5000)])
        new_row = {**row(30000, name="new case"), "operand": None, "default": 30000}
        after = receipt([row(5000), new_row])
        self.assertEqual(compare_target(before, after, 5000, 30000, {}, {}), [
            f"{ENTRY}:30: Bun case new case in {TARGET}: timeout rose from 5000 to 30000 ms",
        ])
        self.assertEqual(compare_target(before, after, 30000, 30000, {}, {}), [])

    def test_a_matched_base_entry_requires_non_preload_registrations(self):
        head = receipt([row(5000)])
        for old_rows in ([], [{**row(5000), "preload": True}]):
            with self.subTest(old_rows=old_rows):
                self.assertEqual(compare_target(receipt(old_rows), head, 5000, 5000, {}, {}), [
                    f"UNKNOWN: zero base candidate registrations for {TARGET}",
                ])

    def compare_process_move(self, retained_limit, inline_limit, moved_limit, *, root_limit=None,
                             another_retained_limit=None, default=5000):
        prior_site = [PROCESS_ROW, 14, 3]
        head_site = [PROCESS_ROW, 18, 3]
        wrapper_site = [PROCESS_ROW, 32, 3]
        inline_site = [PROCESS_ROW, 48, 5]
        prior = [{**row(retained_limit), "site": prior_site}]
        if another_retained_limit is not None:
            prior.append({**row(another_retained_limit), "site": prior_site})
        if inline_limit is not None:
            prior.append({**row(inline_limit), "site": inline_site})
        scope = [{**suite("", 1, 32), "site": wrapper_site}]
        current = [{**row(moved_limit, scope), "site": head_site}]
        if root_limit is not None:
            current.insert(0, {**row(root_limit), "site": head_site})
        before_anchors = {
            tuple(prior_site): json.dumps([PROCESS_ROW, [["processRow", 1]], ["test"], [["name"], ["useRowGuard"]]]),
            tuple(inline_site): json.dumps([PROCESS_ROW, [["inlined", 1]], ["test"], [["name"], ["startGuard"]]]),
        }
        head_anchors = {
            tuple(head_site): json.dumps([PROCESS_ROW, [["processRow", 1]], ["test"], [["name"], ["startGuard"]]]),
            tuple(wrapper_site): json.dumps([PROCESS_ROW, [["processRowWithSetup", 1]], ["describe"], [[], []]]),
        }
        return self.compare(prior, current, default=default, before_anchors=before_anchors, head_anchors=head_anchors)

    def test_process_wrapper_only_spends_the_retained_declarations_budget(self):
        for default in (5000, 30000):
            with self.subTest(default=default):
                problems = self.compare_process_move(5000, 20000, 20000, default=default)
                self.assertEqual(len(problems), 1, problems)
                self.assertIn(f"{PROCESS_ROW}:18: Bun case  > case", problems[0])
                self.assertIn("5000 to 20000", problems[0])

    def test_process_wrapper_preserves_the_retained_high_budget_after_a_move(self):
        self.assertEqual(self.compare_process_move(20000, 5000, 20000), [])

    def test_process_wrapper_and_root_row_share_prior_budgets_once(self):
        problems = self.compare_process_move(20000, None, 20000, root_limit=20000)
        self.assertEqual(len(problems), 1, problems)
        self.assertIn(f"{PROCESS_ROW}:18: Bun case case", problems[0])
        self.assertIn("5000 to 20000", problems[0])
        self.assertEqual(self.compare_process_move(20000, None, 20000, root_limit=20000,
                                                   another_retained_limit=20000), [])
        self.assertEqual(self.compare_process_move(5000, None, 5000, root_limit=20000,
                                                   another_retained_limit=20000), [])
        self.assertEqual(self.compare_process_move(20000, None, 5000, root_limit=20000), [])
        self.assertEqual(self.compare_process_move(1000, None, 1000, root_limit=5000), [])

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

    def test_a_visible_low_suite_cannot_exchange_limits_with_a_missing_frame(self):
        first = [suite("same", 1, 10)]
        second = [suite("same", 2, 20)]
        before = [{**row(20000, first), "site": None}, row(5000, second, line=40)]
        after = [{**row(5000, first), "site": None}, row(20000, second, line=40)]
        anchors = {tuple(location(10)): "first suite", tuple(location(20)): "second suite",
                   tuple(location(40)): "second row"}
        problems = self.compare(before, after, before_anchors=anchors, head_anchors=anchors)
        self.assertEqual(len(problems), 1, problems)
        self.assertIn(f"{ENTRY}:40: Bun case same > case", problems[0])
        self.assertIn("5000 to 20000", problems[0])

    def test_repeated_suites_keep_known_sites_when_callers_are_unresolved(self):
        first = [suite("same", 1, 10)]
        second = [suite("same", 2, 10)]
        before = [{**row(20000, first, line=30), "caller": location(99)},
                  {**row(5000, second, line=40), "caller": location(99)}]
        after = [{**row(5000, first, line=30), "caller": location(99)},
                 {**row(20000, second, line=40), "caller": location(99)}]
        anchors = {tuple(location(10)): "shared suite site", tuple(location(30)): "high row site",
                   tuple(location(40)): "low row site"}
        problems = self.compare(before, after, default=30000, before_anchors=anchors, head_anchors=anchors)
        self.assertEqual(len(problems), 1, problems)
        self.assertIn(f"{ENTRY}:40: Bun case same > case", problems[0])
        self.assertIn("5000 to 20000", problems[0])

    def test_repeated_suites_keep_known_callers_at_a_shared_site(self):
        first = [suite("same", 1, 10)]
        second = [suite("same", 2, 10)]
        before = [{**row(20000, first), "caller": location(11)}, {**row(5000, second), "caller": location(12)}]
        after = [{**row(5000, first), "caller": location(11)}, {**row(20000, second), "caller": location(12)}]
        anchors = {tuple(location(10)): "shared suite site", tuple(location(30)): "shared row site",
                   tuple(location(11)): "high caller", tuple(location(12)): "low caller"}
        problems = self.compare(before, after, default=30000, before_anchors=anchors, head_anchors=anchors)
        self.assertEqual(len(problems), 1, problems)
        self.assertIn("5000 to 20000", problems[0])

    def test_ambiguous_repeated_suite_rows_each_consume_a_budget(self):
        first = [suite("same", 1, 10)]
        second = [suite("same", 2, 10)]
        before = [row(20000, first), row(20000, second)]
        anchors = {tuple(location(10)): "shared suite", tuple(location(30)): "shared row"}
        self.assertEqual(self.compare(before, before, before_anchors=anchors, head_anchors=anchors), [])
        problems = self.compare(before, [before[0], *before], before_anchors=anchors, head_anchors=anchors)
        self.assertEqual(len(problems), 1, problems)
        self.assertIn("5000 to 20000 ms with ambiguous suite identity", problems[0])

    def test_a_formerly_empty_sibling_cannot_spend_a_deleted_siblings_budget(self):
        high = [suite("same", 1, 10)]
        empty = [suite("same", 2, 20)]
        retained = [suite("same", 1, 20)]
        scopes = [{"entry": ENTRY, "suite": item} for item in (high, empty)]
        anchors = {tuple(location(10)): "high suite", tuple(location(20)): "empty suite",
                   tuple(location(30)): "moved row"}
        before = [row(20000, high)]
        after = [row(20000, retained)]
        self.assertEqual(self.compare(before, before, before_scopes=scopes, head_scopes=scopes,
                                      before_anchors=anchors, head_anchors=anchors), [])
        problems = self.compare(before, after, before_scopes=scopes, before_anchors=anchors, head_anchors=anchors)
        self.assertEqual(len(problems), 1, problems)
        self.assertIn("5000 to 20000 ms with ambiguous suite identity", problems[0])

    def test_source_positions_include_empty_siblings(self):
        first = [suite("same", 1, 10)]
        empty = [suite("same", 2, 20)]
        scopes = [{"entry": ENTRY, "suite": item} for item in (first, empty)]
        before, after = receipt([row(20000, first)], scopes=scopes), receipt([row(20000, first)])
        base_positions, head_positions = source_positions({TARGET: before}, {TARGET: after})
        self.assertEqual(base_positions[ENTRY], {(10, 1), (20, 1), (30, 1)})
        self.assertEqual(head_positions[ENTRY], {(10, 1), (30, 1)})

    def test_comparison_refuses_malformed_scope_and_occurrence_evidence(self):
        parent = suite("same", 1, 10)
        sibling = suite("same", 2, 20)
        child = suite("nested", 1, 11)
        original = receipt([row(5000, [parent, child]), row(5000, [sibling])])
        scopes = original["scopes"]
        invalid = {
            "missing scopes": {key: value for key, value in original.items() if key != "scopes"},
            "child before parent": {**original, "scopes": [scopes[1], scopes[0], scopes[2]]},
            "missing child": {**original, "scopes": [scopes[0], scopes[2]]},
            "duplicate scope": {**original, "scopes": [*scopes, scopes[2]]},
            "skipped sibling ordinal": {**original, "scopes": [*scopes[:2], {
                "entry": ENTRY, "suite": [{**sibling, "occurrence": 3}],
            }]},
            "conflicting parent frame": {**original, "scopes": [scopes[0], {
                "entry": ENTRY, "suite": [{**parent, "site": location(21)}, child],
            }, scopes[2]]},
            "incorrect row occurrence": {**original, "rows": [{**original["rows"][0], "occurrence": 2}]},
            "noncanonical entries": {**original, "entries": [ENTRY, "pkg/a.test.ts"]},
            "rows outside entry order": {**original, "entries": ["pkg/a.test.ts", ENTRY],
                                         "rows": [*original["rows"], {**row(5000), "entry": "pkg/a.test.ts"}]},
            "scopes outside entry order": {**original, "entries": ["pkg/a.test.ts", ENTRY],
                                           "scopes": [*scopes, {**scopes[0], "entry": "pkg/a.test.ts"}]},
        }
        self.assertEqual(compare_target(original, original, 5000, 5000, {}, {}), [])
        for label, malformed in invalid.items():
            with self.subTest(label=label), self.assertRaisesRegex(ValueError, "UNKNOWN.*receipt"):
                compare_target(original, malformed, 5000, 5000, {}, {})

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

    def test_repeated_suite_without_frames_cannot_exchange_budgets(self):
        first = [{**suite("same", 1, 10), "site": None}]
        second = [{**suite("same", 2, 20), "site": None}]
        before = [{**row(20000, first), "site": None}, {**row(5000, second), "site": None}]
        after = [{**row(5000, first), "site": None}, {**row(20000, second), "site": None}]
        removed = [{**row(20000, first), "site": None}]
        for changed in (after, removed):
            with self.subTest(changed=changed):
                problems = self.compare(before, changed)
                self.assertEqual(problems, [
                    f"{ENTRY}: Bun case same > case in {TARGET}: timeout rose from 5000 to 20000 ms "
                    "with ambiguous suite identity",
                ])

    def test_same_title_reorder_with_shared_origins_preserves_the_budget_multiset(self):
        first, second = [suite("same", 1, 10)], [suite("same", 2, 10)]
        before = [row(20000, first), row(5000, second)]
        after = [row(5000, first), row(20000, second)]
        anchors = {tuple(location(10)): "shared suite site", tuple(location(30)): "shared row site"}
        self.assertEqual(self.compare(before, after, before_anchors=anchors, head_anchors=anchors), [])

    def test_same_source_occurrences_cannot_exchange_different_budgets(self):
        old = receipt([row(5000, name="same title"), row(20000, name="same title")])
        current = receipt([row(5000, name="same title"), row(20000, name="same title")])
        sites = {tuple(location(30)): "same registration in a loop"}
        expected = [
            f"UNKNOWN: head {TARGET}: {ENTRY}:30:1: cannot prove prior budget for Bun case "
            f"'same title' in {ENTRY} (suite (), occurrence 2)",
        ]
        for proof in ("source", "callback"):
            with self.subTest(proof=proof):
                evidence = {
                    "phase_anchors": (sites, sites) if proof == "callback" else ({}, {}),
                    "source_proofs": (sites, sites) if proof == "source" else None,
                }
                self.assertEqual(compare_target(old, current, 5000, 5000, {}, {}, **evidence), expected)
                self.assertEqual(compare_target(old, current, 5000, 5000, {}, {},
                                                same_inputs=True, **evidence), [])
                lowered = receipt([row(5000, name="same title"), row(5000, name="same title")])
                self.assertEqual(compare_target(old, lowered, 5000, 5000, {}, {}, **evidence), [])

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
