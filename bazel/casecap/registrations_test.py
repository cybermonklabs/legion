"""Controls for snapshot registration comparison."""

import hashlib
import json
from collections import Counter
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest import TestCase
from uuid import uuid4

from casecap.capture_bun_registrations_test import write_build_events
from casecap.registrations import Unknown, base_case_budgets, compare_target, read_bundle, source_positions


TARGET = "//pkg:test"
ENTRY = "pkg/entry.test.ts"
PROCESS_ROW = "packages/activity/server/process-row.ts"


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

    def test_base_case_budgets_reads_the_lowest_budget_per_case_of_the_bound_base_side(self):
        recorder = hashlib.sha256(b"trusted recorder").hexdigest()
        with TemporaryDirectory() as scratch:
            root = Path(scratch)
            scope = [suite("store", 1, 10)]
            hook = {**row(60000, line=34), "kind": "hook", "name": "beforeAll"}
            capture = captured([row(30000, scope, name="reads"), row(8000, scope, line=31, name="reads"),
                                row(45000, line=32, name="other"), row(0, line=33, name="unbounded"), hook])
            manifest = {"format": 2, **{side: snapshot(root, side, capture, [ENTRY], recorder)
                                      for side in ("base", "head")}}
            binding = root / "manifest.json"
            binding.write_text(json.dumps(manifest))
            self.assertEqual(base_case_budgets(root, "base", recorder_digest=recorder), {
                (TARGET, ENTRY, "store", "reads"): 8000, (TARGET, ENTRY, "other"): 45000,
                (TARGET, ENTRY, "unbounded"): 2**32,
            })
            for name, tree, digest in (("another tree", "head", recorder),
                                       ("another recorder", "base", hashlib.sha256(b"other").hexdigest())):
                with self.subTest(refusal=name), self.assertRaises(ValueError):
                    base_case_budgets(root, tree, recorder_digest=digest)
            manifest["base"]["side"] = "head"
            binding.write_text(json.dumps(manifest))
            with self.subTest(refusal="a side that is not the base"), self.assertRaises(ValueError):
                base_case_budgets(root, "base", recorder_digest=recorder)
            manifest["base"]["side"] = "base"
            binding.write_text(json.dumps(manifest))
            recording = root / manifest["base"]["targets"][TARGET]["file"]
            recording.write_text(json.dumps(captured([row(60000, scope, name="reads")])))
            with self.subTest(refusal="a receipt whose digest differs"), self.assertRaises(ValueError):
                base_case_budgets(root, "base", recorder_digest=recorder)


class ActionBudgetTest(TestCase):
    def compare(self, before, after, *, threshold=5000):
        prior = None if before is None else receipt(before)
        return compare_target(prior, receipt(after), threshold)

    def test_equal_multisets_allow_swaps_and_moves(self):
        before = [row(8000, name="first"), row(20000, name="second")]
        after = [row(20000, name="first"), row(8000, [suite("moved", 1, 15)], name="third")]
        self.assertEqual(self.compare(before, after), [])

    def test_removed_duplicate_cannot_supply_an_increase_at_an_existing_title(self):
        before = [row(5000, name="duplicate", line=2), row(20000, name="duplicate", line=3),
                  row(5000, name="kept", line=4)]
        after = [row(20000, name="kept", line=2), row(5000, name="first", line=3),
                 row(5000, name="second", line=4)]
        findings = compare_target(receipt(before), receipt(after), 5000, literal_sites=({}, {}))
        self.assertEqual(len(findings), 1, findings)
        self.assertIn("UNKNOWN: //pkg:test: cannot match the above-default Bun timeouts", findings[0])

        replacement = [row(5000, name=title) for title in ("kept", "first", "second")]
        self.assertEqual(compare_target(receipt(before), receipt(replacement), 5000, literal_sites=({}, {})), [])

    def test_changed_inputs_leave_unresolved_budgets_across_distinct_titles(self):
        for limits in ((20000,), (5000, 20000), (20000, 20000), (3000, 5000)):
            with self.subTest(limits=limits):
                record = receipt([row(limit, name=title, line=line)
                                  for title, line, limit in zip(("A", "B"), (2, 3), limits)])
                self.assertEqual(compare_target(record, record, 5000), [])
                findings = compare_target(record, record, 5000, literal_sites=({}, {}))
                self.assertEqual(len(findings), 1, findings)
                self.assertTrue(findings[0].startswith(f"UNKNOWN: {TARGET}:"), findings)
                self.assertIn(ENTRY, findings[0])

        at_default = receipt([row(5000, name="A"), row(5000, name="B", line=31)])
        self.assertEqual(compare_target(at_default, at_default, 5000, literal_sites=({}, {})), [])

        other = "pkg/other.test.ts"
        separate_entries = captured(
            [row(3000, name="A"), dict(row(5000, name="B"), entry=other, site=[other, 30, 1])],
            (ENTRY, other),
        )
        self.assertEqual(compare_target(separate_entries, separate_entries, 5000, literal_sites=({}, {})), [])

    def test_sorted_multiplicities_bound_each_budget(self):
        cases = (
            ("dominated", [20000, 12000], [12000, 19000], []),
            ("too large", [20000, 12000], [13000, 20000], ["13000"]),
            ("too many", [20000], [10000, 20000], ["10000"]),
            ("fewer", [20000, 12000], [18000], []),
            ("additional 20000", [5000, 20000, 20000], [20000, 20000, 20000], ["20000"]),
        )
        for name, before, after, bounds in cases:
            with self.subTest(name=name):
                findings = self.compare(
                    [row(value, name=f"old {i}") for i, value in enumerate(before)],
                    [row(value, name=f"new {i}") for i, value in enumerate(after)],
                )
                self.assertEqual(len(findings), len(bounds), findings)
                for finding, bound in zip(findings, bounds, strict=True):
                    self.assertIn(bound, finding)
                    self.assertIn(TARGET, finding)

    def test_threshold_is_strict_and_a_new_action_has_no_prior_budgets(self):
        self.assertEqual(self.compare([row(8000)], [row(7999), row(8000)], threshold=8000), [])
        self.assertEqual(len(self.compare([row(8000)], [row(8001)], threshold=8000)), 1)
        self.assertEqual(self.compare(None, [row(5000)]), [])
        self.assertEqual(len(self.compare(None, [row(10000)])), 1)

    def test_case_budget_cannot_cover_hook_increase(self):
        hook = {**row(8000), "kind": "hook", "name": "beforeAll"}
        raised = {**hook, "operand": 20000, "timeout": 20000}
        findings = self.compare([row(20000), hook], [row(5000), raised])
        self.assertEqual(len(findings), 1, findings)
        self.assertIn("hook", findings[0])
        self.assertIn("20000", findings[0])

    def test_each_hooks_count_descendant_cases_but_exclude_sibling_suites(self):
        parent = suite("same", 1, 10)
        sibling = suite("same", 2, 20)
        child = suite("child", 1, 15)
        unaffected = row(5000, [sibling], name="sibling")
        inside = row(5000, [parent], name="inside")
        root = row(5000, name="moving")
        moved = {**root, "suite": [parent, child]}
        for phase in ("beforeEach", "afterEach", "beforeAll", "afterAll"):
            with self.subTest(phase=phase):
                hook = {**row(20000, [parent]), "kind": "hook", "name": phase}
                prior = [hook, inside, unaffected, root]
                self.assertEqual(self.compare(prior, [hook, inside, unaffected, {**root, "suite": [sibling]}]), [])
                findings = self.compare(prior, [hook, inside, unaffected, moved])
                if phase.endswith("Each"):
                    self.assertEqual(len(findings), 1, findings)
                    self.assertIn("2 head and 1 base above 5000 ms", findings[0])
                else:
                    self.assertEqual(findings, [])

    def test_default_table_growth_passes_and_explicit_growth_fails(self):
        for limit in (5000, 20000):
            with self.subTest(limit=limit):
                first = row(limit, name="table 1")
                second = row(limit, name="table 2")
                self.assertEqual(len(self.compare([first], [first, second])), int(limit == 20000))

    def test_two_new_actions_cannot_each_reuse_the_replaced_actions_hook(self):
        hook = {**row(20000), "kind": "hook", "name": "beforeAll"}
        original = receipt([hook, row(5000)])
        self.assertEqual(compare_target(original, original, 5000), [])
        for label in ("//pkg:first", "//pkg:second"):
            with self.subTest(label=label):
                findings = compare_target(None, {**original, "target": label}, 5000)
                self.assertEqual(len(findings), 1, findings)
                self.assertIn(label, findings[0])
                self.assertIn("hook", findings[0])

    def test_case_exception_applies_once_to_the_exact_case_key_and_bound(self):
        key = (TARGET, ENTRY, "permitted")
        permitted = row(20000, name="permitted")
        self.assertEqual(compare_target(None, receipt([permitted]), 5000, case_caps={key: [20000]}), [])
        for raised, caps in (
            ([permitted, permitted], {key: [20000]}),
            ([permitted], {key: [19000]}),
            ([{**permitted, "name": "unlisted"}], {key: [20000]}),
            ([{**permitted, "suite": [suite("relocated", 1, 15)]}], {key: [20000]}),
        ):
            with self.subTest(raised=raised, caps=caps):
                findings = compare_target(None, receipt(raised), 5000, case_caps=caps)
                self.assertEqual(len(findings), 1, findings)

    def test_a_capped_base_case_cannot_pay_for_another_case(self):
        capped = row(15000, name="slow fixture")
        extra = row(15000, name="independent case")
        before = receipt([capped])
        caps = {(TARGET, ENTRY, "slow fixture"): [15000]}
        self.assertEqual(compare_target(before, before, 5000, prior_case_caps=caps, case_caps=caps), [])
        for prior_caps, prior_case in ((caps, capped), (None, row(17000, name="slow fixture"))):
            with self.subTest(previously_capped=prior_caps is not None):
                prior = receipt([prior_case])
                self.assertEqual(compare_target(prior, before, 5000,
                                                prior_case_caps=prior_caps, case_caps=caps), [])
                self.assertEqual(compare_target(prior, receipt([capped, extra]), 5000,
                                                prior_case_caps=prior_caps, case_caps=caps), [
                    f"{TARGET}: Bun case budget 1 is 15000 ms, above the base allowance of 5000 ms "
                    "(1 head and 0 base above 5000 ms)",
                ])

    def test_a_reserved_budget_is_absent_from_the_base_allowance(self):
        capped = row(15000, name="capped case")
        prior = receipt([capped])
        head = receipt([capped, row(18000, name="independent case")])
        caps = {(TARGET, ENTRY, "capped case"): [15000]}
        self.assertEqual(compare_target(prior, head, 5000, prior_case_caps=caps, case_caps=caps), [
            f"{TARGET}: Bun case budget 1 is 18000 ms, above the base allowance of 5000 ms "
            "(1 head and 0 base above 5000 ms)",
        ])

    def test_a_cap_reserves_the_matching_site_among_duplicate_titles(self):
        name = "shared title"
        higher = row(25000, name=name, line=30)
        capped = row(15000, name=name, line=31)
        base = receipt([higher, capped])
        caps = {(TARGET, ENTRY, name): [15000]}
        self.assertEqual(compare_target(base, base, 5000, prior_case_caps=caps, case_caps=caps,
                                        unchanged_sources={ENTRY}), [])
        self.assertEqual(compare_target(base, receipt([capped, higher]), 5000,
                                        prior_case_caps=caps, case_caps=caps, unchanged_sources={ENTRY}), [])
        old = receipt([higher, row(17000, name=name, line=31)])
        self.assertEqual(compare_target(old, base, 5000, case_caps=caps, unchanged_sources={ENTRY}), [])
        extra = receipt([higher, capped, row(15000, name="another case", line=32)])
        self.assertEqual(compare_target(old, extra, 5000, case_caps=caps, unchanged_sources={ENTRY}), [
            f"{TARGET}: Bun case budget 2 is 15000 ms, above the base allowance of 5000 ms "
            "(2 head and 1 base above 5000 ms)",
        ])

    def test_an_exception_matches_its_site_when_duplicate_titles_reorder(self):
        name = "shared title"
        caps = {(TARGET, ENTRY, name): [15000]}
        higher = row(25000, name=name, line=30)
        capped = row(15000, name=name, line=31)
        for limit in (17000, 5000):
            with self.subTest(prior_timeout=limit):
                prior = receipt([higher, row(limit, name=name, line=31)])
                head = receipt([capped, higher])
                self.assertEqual(compare_target(prior, head, 5000, prior_case_caps=caps, case_caps=caps,
                                                unchanged_sources={ENTRY}), [])

        prior = receipt([row(17000, name=name, line=30), row(25000, name=name, line=31)])
        head = receipt([capped, row(18000, name=name, line=30)])
        self.assertEqual(compare_target(prior, head, 5000, prior_case_caps=caps, case_caps=caps,
                                        unchanged_sources={ENTRY}), [
            f"{TARGET}: Bun case budget 1 is 18000 ms, above the base allowance of 17000 ms "
            "(1 head and 1 base above 5000 ms)",
        ])

    def test_a_case_exception_keeps_its_site_when_equal_named_suites_reorder(self):
        first = suite("shared suite", 1, 10)
        second = suite("shared suite", 2, 20)
        prior = receipt([row(25000, [first]), row(17000, [second])])
        head = receipt([
            row(15000, [{**second, "occurrence": 1}]),
            row(25000, [{**first, "occurrence": 2}]),
        ])
        caps = {(TARGET, ENTRY, "shared suite", "case"): [15000]}
        self.assertEqual(compare_target(prior, head, 5000, case_caps=caps, unchanged_sources={ENTRY}), [])

    def test_an_ambiguous_case_cap_cannot_supply_an_extra_budget(self):
        name = "one shared registration site"
        caps = {(TARGET, ENTRY, name): [15000]}
        prior = receipt([row(17000, name=name), row(25000, name=name)])
        for limit in (18000, 25000):
            with self.subTest(remaining_timeout=limit):
                head = receipt([row(15000, name=name), row(limit, name=name)])
                findings = compare_target(prior, head, 5000, case_caps=caps, unchanged_sources={ENTRY})
                self.assertEqual(findings, [
                    f"UNKNOWN: {TARGET}: Bun case exception for {name!r} in {ENTRY} could match multiple "
                    "registrations. Give the duplicate tests distinct titles or keep the cap at its original registration.",
                ])
                # An UNKNOWN about the target, which routes by the target's packages, not a definite finding.
                self.assertIs(type(findings[0]), Unknown)
                self.assertEqual(findings[0].targets, {TARGET})

    def test_equal_eligible_case_deadlines_give_the_same_verdict_in_either_order(self):
        name = "shared title"
        caps = {(TARGET, ENTRY, name): [15000]}
        prior = receipt([row(25000, name=name, line=30), row(5000, name=name, line=31)])
        first, second = row(15000, name=name, line=30), row(15000, name=name, line=31)
        for rows in ([first, second], [second, first]):
            with self.subTest(first_site=rows[0]["site"]):
                self.assertEqual(compare_target(prior, receipt(rows), 5000, case_caps=caps,
                                                unchanged_sources={ENTRY}), [
                    f"UNKNOWN: {TARGET}: Bun case exception for {name!r} in {ENTRY} could match multiple "
                    "registrations. Give the duplicate tests distinct titles or keep the cap at its original registration.",
                ])

    def test_a_head_exception_cannot_use_the_budget_of_a_different_base_exception(self):
        name = "shared title"
        caps = {(TARGET, ENTRY, name): [15000]}
        before = receipt([row(15000, name=name, line=30), row(25000, name=name, line=31)])
        head = [
            row(5000, name=name, line=30),
            row(15000, name=name, line=31),
        ]
        self.assertEqual(compare_target(before, receipt(head), 5000, prior_case_caps=caps, case_caps=caps,
                                        unchanged_sources={ENTRY}), [])
        separate = row(25000, name="independent case", line=32)
        self.assertEqual(compare_target(before, receipt([*head, separate]), 5000,
                                        prior_case_caps=caps, case_caps=caps, unchanged_sources={ENTRY}), [
            f"{TARGET}: Bun case budget 1 is 25000 ms, above the base allowance of 5000 ms "
            "(1 head and 0 base above 5000 ms)",
        ])

    def test_equal_base_exemptions_cannot_implicitly_assign_ownership_to_the_head(self):
        name = "shared title"
        caps = {(TARGET, ENTRY, name): [15000]}
        first, second = row(15000, name=name, line=30), row(15000, name=name, line=31)
        prior = receipt([first, second])
        options = {"prior_case_caps": caps, "case_caps": caps, "unchanged_sources": {ENTRY}}
        self.assertEqual(compare_target(prior, receipt([second, first]), 5000, **options), [])
        separate = row(15000, name="independent", line=32)
        head = receipt([first, row(5000, name=name, line=31), separate])
        self.assertEqual(compare_target(prior, head, 5000, **options), [
            f"UNKNOWN: {TARGET}: Bun case exception for {name!r} in {ENTRY} could match multiple "
            "registrations. Give the duplicate tests distinct titles or keep the cap at its original registration.",
        ])

    def test_a_known_base_exemption_does_not_disambiguate_tied_head_sites(self):
        name = "shared title"
        caps = {(TARGET, ENTRY, name): [15000]}
        first, second = row(15000, name=name, line=30), row(15000, name=name, line=31)
        prior = receipt([first, row(25000, name=name, line=31)])
        options = {"prior_case_caps": caps, "case_caps": caps, "unchanged_sources": {ENTRY}}
        self.assertEqual(compare_target(prior, receipt([first, second]), 5000, **options), [
            f"UNKNOWN: {TARGET}: Bun case exception for {name!r} in {ENTRY} could match multiple "
            "registrations. Give the duplicate tests distinct titles or keep the cap at its original registration.",
        ])

    def test_a_proven_counterpart_excludes_an_unlocated_sibling(self):
        name = "shared title"
        caps = {(TARGET, ENTRY, name): [15000]}
        prior = receipt([row(25000, name=name, line=30), {**row(5000, name=name), "site": None}])
        head = receipt([row(15000, name=name, line=30), row(18000, name="independent", line=31)])
        self.assertEqual(compare_target(prior, head, 5000, case_caps=caps, unchanged_sources={ENTRY}), [
            f"{TARGET}: Bun case budget 1 is 18000 ms, above the base allowance of 5000 ms "
            "(1 head and 0 base above 5000 ms)",
        ])

    def test_an_unlocated_case_cannot_claim_a_proven_sibling(self):
        name = "shared title"
        caps = {(TARGET, ENTRY, name): [15000]}
        retained = row(25000, name=name, line=30)
        prior = receipt([retained, {**row(5000, name=name), "site": None}])
        head = receipt([retained, {**row(15000, name=name), "site": None}])
        self.assertEqual(compare_target(prior, head, 5000, case_caps=caps, unchanged_sources={ENTRY}), [])

    def test_unequal_eligible_deadlines_do_not_prove_which_case_is_exempt(self):
        name = "shared title"
        caps = {(TARGET, ENTRY, name): [15000]}
        prior = receipt([row(5000, name=name, line=30), row(25000, name=name, line=31)])
        head = receipt([row(15000, name=name, line=30), row(10000, name=name, line=31)])
        self.assertEqual(compare_target(prior, head, 5000, case_caps=caps, unchanged_sources={ENTRY}), [
            f"UNKNOWN: {TARGET}: Bun case exception for {name!r} in {ENTRY} could match multiple "
            "registrations. Give the duplicate tests distinct titles or keep the cap at its original registration.",
        ])

    def test_unequal_base_exemptions_remain_ambiguous_when_ownership_affects_the_verdict(self):
        name = "shared title"
        caps = {(TARGET, ENTRY, name): [15000]}
        first = row(15000, name=name, line=30)
        prior = receipt([first, row(10000, name=name, line=31)])
        head = receipt([first, row(5000, name=name, line=31), row(10000, name="independent", line=32)])
        self.assertEqual(compare_target(prior, head, 5000, prior_case_caps=caps, case_caps=caps,
                                        unchanged_sources={ENTRY}), [
            f"UNKNOWN: {TARGET}: Bun case exception for {name!r} in {ENTRY} could match multiple "
            "registrations. Give the duplicate tests distinct titles or keep the cap at its original registration.",
        ])

    def test_a_case_cap_must_have_one_assignment_that_passes_every_deadline(self):
        name = "shared title"
        caps = {(TARGET, ENTRY, name): [15000]}
        prior = receipt([row(12000, name=name, line=30), row(5000, name=name, line=31)])
        head = receipt([row(15000, name=name, line=30), row(10000, name=name, line=31)])
        self.assertEqual(compare_target(prior, head, 5000, case_caps=caps, unchanged_sources={ENTRY}), [
            f"{TARGET}: Bun case budget 1 is 15000 ms, above the base allowance of 12000 ms "
            "(1 head and 1 base above 5000 ms)",
        ])

    def test_a_reduction_passes_with_distinct_titles_even_after_source_changes(self):
        prior = receipt([row(25000, name="independent"), row(17000, name="fixture")])
        head = receipt([row(25000, name="independent"), row(15000, name="fixture")])
        caps = {(TARGET, ENTRY, "fixture"): [15000]}
        self.assertEqual(compare_target(prior, head, 5000, case_caps=caps), [])

    def test_reused_coordinates_in_changed_source_do_not_prove_cap_ownership(self):
        name = "shared title"
        caps = {(TARGET, ENTRY, name): [15000]}
        prior = receipt([row(25000, name=name, line=30), row(5000, name=name, line=31)])
        head = receipt([row(15000, name=name, line=31), row(18000, name="independent")])
        self.assertEqual(compare_target(prior, head, 5000, case_caps=caps), [
            f"UNKNOWN: {TARGET}: Bun case exception for {name!r} in {ENTRY} could match multiple "
            "registrations. Give the duplicate tests distinct titles or keep the cap at its original registration.",
        ])

    def test_a_hook_does_not_populate_an_empty_selected_entry(self):
        hooks_only = [{**row(5000), "kind": "hook", "name": "beforeAll"}]
        self.assertEqual(self.compare([row(5000)], hooks_only),
                         [f"{ENTRY}: Bun selected an entry with no registrations in {TARGET}"])

    def test_exact_hook_allowance_can_only_be_spent_once_per_instantiated_suite(self):
        site = [PROCESS_ROW, 22, 3]
        parent = [PROCESS_ROW, 20, 1]
        entry = row(5000)
        old = receipt([entry])

        def hook(ordinal):
            descriptor = {**suite("", ordinal, 20), "site": parent}
            return {**row(30000, [descriptor]), "kind": "hook", "name": "beforeEach", "site": site}

        first, second = hook(1), hook(2)
        cases = [row(5000, recorded["suite"], name=name) for recorded, name in (
            (first, "first"), (first, "additional"), (second, "second"),
        )]
        grants = {tuple(site): ((PROCESS_ROW, "processRowWithSetup", ("", "beforeEach")), 30000, 30000, tuple(parent))}

        def compare(rows):
            return compare_target(old, receipt([entry, *cases, *rows]), 5000, hook_grants=grants)

        self.assertEqual(compare([first, second]), [])
        for ungranted in (first, {**first, "suite": []}, {**first, "site": [PROCESS_ROW, 23, 3]},
                          {**first, "operand": 30001, "timeout": 30001}):
            with self.subTest(ungranted=ungranted):
                findings = compare([first, second, ungranted])
                self.assertEqual(len(findings), 1, findings)
                self.assertIn("hook", findings[0])

    def test_an_inherited_hook_at_the_granted_site_cannot_fund_another_hook(self):
        literal = {**row(20000, name="beforeAll"), "kind": "hook"}
        inherited = {**literal, "operand": None, "default": 20000}
        separate = {**literal, "name": "afterAll", "site": location(31)}
        site = tuple(literal["site"])
        family = ENTRY, None, ("beforeAll",)
        prior_grants = {site: (family, 20000, None, None)}
        head_grants = {site: (family, 20000, 20000, None)}
        before = receipt([inherited, row(5000)])
        clean = receipt([literal, row(5000)])
        planted = receipt([literal, separate, row(5000)])
        self.assertEqual(compare_target(before, clean, 5000, hook_grants=head_grants,
                                        prior_hook_grants=prior_grants), [])
        self.assertEqual(compare_target(before, planted, 5000, hook_grants=head_grants,
                                        prior_hook_grants=prior_grants), [
            f"{TARGET}: Bun hook budget 1 is 20000 ms, above the base allowance of 5000 ms "
            "(1 head and 0 base above 5000 ms)",
        ])

    def test_a_matched_base_entry_requires_non_preload_registrations(self):
        head = receipt([row(5000)])
        for old_rows in ([], [{**row(5000), "preload": True}]):
            with self.subTest(old_rows=old_rows):
                self.assertEqual(compare_target(receipt(old_rows), head, 5000), [
                    f"UNKNOWN: zero base candidate registrations for {TARGET}",
                ])

    def test_a_complete_empty_entry_refuses_even_when_it_was_already_empty(self):
        self.assertTrue(any(ENTRY in problem and "no registrations" in problem
                            for problem in self.compare([], [])))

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
            "unresolved effective timeout": {**original, "rows": [{**original["rows"][0], "timeout": None}]},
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
        self.assertEqual(compare_target(original, original, 5000), [])
        for label, malformed in invalid.items():
            with self.subTest(label=label), self.assertRaisesRegex(ValueError, "UNKNOWN.*receipt"):
                compare_target(original, malformed, 5000)
