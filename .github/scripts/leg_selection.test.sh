#!/usr/bin/env bash
# Tests for .github/scripts/leg_selection.py, the one reader of a run's leg inventory that
# coverage-list.py --from-bep reads (test-times holds the same contract in Go,
# tools/bazelci/cmd/test-times): the legs of the jobs `started` names and no other,
# on a named dispatch (one job started, the other two each with an empty leg, or none where it
# names no test job) and on the release route (test-x86_64 alone); what each leg owes (its ordinary
# invocation where its part holds targets, its empty-part record where it holds none); a manifest
# written before `started`, read through the jobs that kept an artifact and said so; and each
# refusal, by its reason: a missing manifest (with the download that writes it), one that is not
# JSON or not one object, one of another run, one that does not say it is complete, one with no
# legs, a started job with no leg, and a leg with no labels. The manifests are written here as
# targets.py writes them. A pull request's run keeps a selection that names all three jobs, and
# whether they ran is its newest gate record's (ci-gate-<attempt>/gate.json): `check`, or `test`
# from an earlier gate, owes the selection's legs, any other decision started no test job and reads
# clean and empty; a record of another run or attempt, of a decision no gate wrote, not JSON, or
# missing, is refused.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" <<'PY'
import json
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, sys.argv[1])
import leg_selection  # noqa: E402

EMPTY = {"labels": []}
ALL = {"test-arm64": {"1": {"labels": ["//a:t"]}, "2": EMPTY},
       "test-x86_64": {"1": {"labels": ["//x:t"]}},
       "test-browser": {"1": EMPTY}}
MADE = []


class Manifest:
    """A directory holding ci-targets/selection.json, as `gh run download <run> -p ci-targets`
    puts it, with the fields given; a field given as ... is left out. run_id and run_attempt are
    strings, as targets.py writes them from the environment."""

    def __init__(self, **fields):
        self.tmp = tempfile.TemporaryDirectory()
        MADE.append(self.tmp)
        self.dir = Path(self.tmp.name)
        selection = {"run_id": "7", "run_attempt": "1", "complete": True, **fields}
        selection = {key: value for key, value in selection.items() if value is not ...}
        (self.dir / "ci-targets").mkdir()
        (self.dir / "ci-targets" / "selection.json").write_text(json.dumps(selection))

    def legs(self, run_id=7, artifacts=()):
        return leg_selection.legs(self.dir, run_id, set(artifacts))


def names(legs):
    return [leg.artifact for leg in legs]


class Started(unittest.TestCase):
    def test_every_route_that_starts_all_three_owes_every_leg(self):
        legs, older = Manifest(started=sorted(ALL), legs=ALL).legs()
        self.assertIsNone(older)
        self.assertEqual(names(legs), ["bazel-bep-test-arm64-1", "bazel-bep-test-arm64-2",
                                       "bazel-bep-test-browser-1", "bazel-bep-test-x86_64-1"])

    def test_a_named_dispatch_owes_its_one_job_and_none_of_the_other_jobs_empty_legs(self):
        legs, _ = Manifest(started=["test-arm64"], legs=ALL).legs()
        self.assertEqual(names(legs), ["bazel-bep-test-arm64-1", "bazel-bep-test-arm64-2"])

    def test_the_release_route_owes_test_x86_64_alone(self):
        legs, _ = Manifest(started=["test-x86_64"], legs=ALL).legs()
        self.assertEqual(names(legs), ["bazel-bep-test-x86_64-1"])

    def test_a_named_dispatch_of_no_test_job_owes_nothing(self):
        self.assertEqual(Manifest(started=[], legs=ALL).legs(), ([], None))

    def test_a_leg_owes_its_invocation_or_its_empty_part_record(self):
        legs = {leg.artifact: leg for leg in Manifest(started=["test-arm64"], legs=ALL).legs()[0]}
        self.assertEqual(legs["bazel-bep-test-arm64-1"].owes()[0], "ordinary/bep.json")
        self.assertIn("ran 1 target(s) and holds no ordinary/bep.json", legs["bazel-bep-test-arm64-1"].owes()[1])
        self.assertEqual(legs["bazel-bep-test-arm64-2"].owes()[0], "empty-part")
        self.assertIn("ran no test and holds no empty-part record", legs["bazel-bep-test-arm64-2"].owes()[1])

    def test_a_manifest_before_started_reads_the_jobs_that_kept_an_artifact_and_says_so(self):
        legs, older = Manifest(legs=ALL).legs(artifacts={"bazel-bep-test-arm64-1"})
        self.assertEqual(names(legs), ["bazel-bep-test-arm64-1", "bazel-bep-test-arm64-2"])
        self.assertIn("run 7's selection predates the `started` key", older)
        self.assertIn("test-arm64 started", older)

    def test_every_label_of_a_leg_needs_a_test_result(self):
        leg = leg_selection.Leg("test-arm64", "1", ["//a:t", "//a:u"])
        self.assertEqual(leg.unreported({"//a:t", "//a:u"}), [])
        self.assertEqual(leg.unreported({"@@//a:t"}), ["//a:u"], "a result under the main repository's @@ is the label's")
        self.assertIn("bazel-bep-test-arm64-1's ordinary/bep.json holds no test result for 1 label(s) of its part: //a:u",
                      leg.unreported_why({"//a:t"}))
        self.assertIsNone(leg.unreported_why({"//a:t", "//a:u", "//a:extra"}))

    def test_a_legs_one_decision_reads_its_artifact_and_its_exact_ordinary_file(self):
        manifest = Manifest(started=["test-arm64"], legs=ALL)
        full, empty = (leg_selection.Leg("test-arm64", "1", ["//a:t"]), leg_selection.Leg("test-arm64", "2", []))
        self.assertIn("holds no artifact bazel-bep-test-arm64-1", full.short_of(manifest.dir))
        ordinary = manifest.dir / "bazel-bep-test-arm64-1" / "ordinary"
        # The Go ledger's copy is no stand-in for the leg's own file.
        (ordinary / "go-test-events" / "bazel" / "test-arm64-1").mkdir(parents=True)
        (ordinary / "go-test-events" / "bazel" / "test-arm64-1" / "bep.json").write_text(
            '{"id": {"testResult": {"label": "//a:t"}}}\n')
        self.assertIn("ran 1 target(s) and holds no ordinary/bep.json", full.short_of(manifest.dir))
        (ordinary / "bep.json").write_text('{"id": {"testResult": {"label": "//a:other"}}}\n')
        self.assertIn("holds no test result for 1 label(s) of its part: //a:t", full.short_of(manifest.dir))
        (ordinary / "bep.json").write_text('{"id": {"testResult": {"label": "@@//a:t"}}}\n')
        self.assertIsNone(full.short_of(manifest.dir))
        self.assertIsNone(full.short_of(manifest.dir, results={"//a:t"}), "results the caller read stand for the file")
        (manifest.dir / "bazel-bep-test-arm64-2").mkdir()
        self.assertIn("ran no test and holds no empty-part record", empty.short_of(manifest.dir))
        (manifest.dir / "bazel-bep-test-arm64-2" / "empty-part").write_text("0" * 64 + "\n")
        self.assertIsNone(empty.short_of(manifest.dir))

    def test_a_cut_ordinary_file_is_named_not_raised(self):
        manifest = Manifest(started=["test-arm64"], legs=ALL)
        full = leg_selection.Leg("test-arm64", "1", ["//a:t"])
        ordinary = manifest.dir / "bazel-bep-test-arm64-1" / "ordinary"
        ordinary.mkdir(parents=True)
        (ordinary / "bep.json").write_text('{"id": {"testResult": {"label": "//a:t"}}}\n{"id": {"testResult": {"lab')
        self.assertIn("bazel-bep-test-arm64-1's ordinary/bep.json cannot be read (", full.short_of(manifest.dir))

    def test_an_artifact_no_started_leg_owes_is_named(self):
        legs, _ = Manifest(started=["test-x86_64"], legs=ALL).legs()
        held = {"bazel-bep-test-x86_64-1", "bazel-bep-test-arm64-1", "bazel-bep-test-arm64-9"}
        self.assertEqual(leg_selection.unowed(legs, held), ["bazel-bep-test-arm64-1", "bazel-bep-test-arm64-9"])
        self.assertEqual(leg_selection.unowed(legs, {"bazel-bep-test-x86_64-1"}), [])
        self.assertIn("bazel-bep-test-arm64-9 is no leg the run's selection says its route started",
                      leg_selection.unowed_why("bazel-bep-test-arm64-9"))


class Refusals(unittest.TestCase):
    def refuses(self, manifest, want, run_id=7):
        with self.assertRaises(leg_selection.Unreadable) as raised:
            manifest.legs(run_id)
        self.assertIn(want, str(raised.exception))

    def test_a_missing_manifest_names_the_download_that_writes_it(self):
        manifest = Manifest(started=["test-arm64"], legs=ALL)
        (manifest.dir / "ci-targets" / "selection.json").unlink()
        self.refuses(manifest, f"gh run download 7 -p 'bazel-bep-*' -p ci-targets -D {manifest.dir}")

    def test_each_manifest_that_does_not_say_which_legs_the_run_started(self):
        for name, fields, want in (
            ("another run", {"run_id": "8", "started": ["test-arm64"], "legs": ALL}, "names run 8, not run 7"),
            ("incomplete", {"complete": False, "started": ["test-arm64"], "legs": ALL},
             "does not say its selection is complete"),
            ("no legs", {"started": ["test-arm64"], "legs": ...}, "holds no legs.<job>.<leg>"),
            ("a job with no leg", {"started": ["test-arm64"], "legs": {"test-arm64": {}}},
             "holds no legs.<job>.<leg>"),
            ("a started job it holds no leg of",
             {"started": ["test-x86_64"], "legs": {"test-arm64": ALL["test-arm64"]}},
             "says its route started test-x86_64, for which it holds no leg"),
            ("started is no list", {"started": "test-arm64", "legs": ALL}, "started is no list of jobs"),
            ("a leg with no labels", {"started": ["test-arm64"], "legs": {"test-arm64": {"1": {}}}},
             "leg 1 of test-arm64 holds no labels"),
        ):
            with self.subTest(name):
                self.refuses(Manifest(**fields), want)

    def test_a_manifest_that_is_not_json_or_not_one_object(self):
        for text, want in (("{", "is not JSON"), ("[]", "is not one JSON object")):
            with self.subTest(text):
                manifest = Manifest(legs=ALL)
                (manifest.dir / "ci-targets" / "selection.json").write_text(text)
                self.refuses(manifest, want)


class Gate(unittest.TestCase):
    """A pull request's run whose gate (gate.json in its newest ci-gate-<attempt> artifact) decided
    that it tests nothing started no test job, whatever its selection's `started` says: its
    inventory is empty. One whose gate decided `check`, or whose earlier gate decided `test`, owes
    its selection's legs. A record of another run, of another attempt than its artifact, or of a
    decision no gate writes suppresses no leg: it is unread."""

    def gated(self, decision, run_id="7", text=None, attempt=1, manifest=None):
        manifest = manifest or Manifest(started=sorted(ALL), legs=ALL)
        (manifest.dir / f"ci-gate-{attempt}").mkdir()
        (manifest.dir / f"ci-gate-{attempt}" / "gate.json").write_text(
            text if text is not None else json.dumps({"run_id": run_id, "run_attempt": str(attempt), "decision": decision}))
        return manifest

    def test_a_held_run_whose_selection_names_three_jobs_and_that_kept_no_leg_owes_none(self):
        held = self.gated("held")
        selection = json.loads((held.dir / "ci-targets" / "selection.json").read_text())
        self.assertEqual(selection["started"], ["test-arm64", "test-browser", "test-x86_64"])
        self.assertEqual(sorted(path.name for path in held.dir.glob("bazel-bep-*")), [])
        legs, reason = held.legs()
        self.assertEqual(legs, [])
        self.assertEqual(reason, "run 7's pull-request gate decided held, so it started no test job")

    def test_a_run_that_tests_nothing_reads_clean_and_empty(self):
        # The gate's own decisions, then those an earlier gate wrote for a run that tested nothing.
        for decision in ("draft", "stale", "held", "unapproved", "testing-now", "tested-before"):
            with self.subTest(decision):
                legs, reason = self.gated(decision).legs()
                self.assertEqual(legs, [])
                self.assertIn(f"gate decided {decision}, so it started no test job", reason)

    def test_a_check_run_owes_its_selections_legs(self):
        legs, reason = self.gated("check").legs()
        self.assertIsNone(reason)
        self.assertEqual(names(legs), ["bazel-bep-test-arm64-1", "bazel-bep-test-arm64-2",
                                       "bazel-bep-test-browser-1", "bazel-bep-test-x86_64-1"])
        # The control: without the gate record the same run reads as every leg owed too.
        self.assertEqual(len(Manifest(started=sorted(ALL), legs=ALL).legs()[0]), 4)

    def test_an_earlier_gates_test_record_owes_its_selections_legs(self):
        legs, reason = self.gated("test").legs()
        self.assertIsNone(reason)
        self.assertEqual(len(legs), 4)

    def test_the_newest_attempts_record_governs(self):
        # A re-run: attempt 1 was held, attempt 2 checked; attempt 2's legs ran.
        rerun = self.gated("check", attempt=2, manifest=self.gated("held", attempt=1))
        self.assertEqual(len(rerun.legs()[0]), 4)
        # Attempt 10 is newer than attempt 9, though its name sorts first.
        stale = self.gated("stale", attempt=10, manifest=self.gated("check", attempt=9))
        self.assertEqual(stale.legs()[0], [])

    def test_a_record_that_is_no_gate_record_of_this_attempt_is_refused(self):
        # None of these may suppress a leg: each is unread, and the `check` control below owes its legs.
        empty = Manifest(started=sorted(ALL), legs=ALL)
        (empty.dir / "ci-gate-1").mkdir()
        for name, manifest, want in (
                ("another run", self.gated("held", run_id="8"), "is no gate record of run 7"),
                ("not one object", self.gated("held", text="[]"), "is no gate record of run 7"),
                ("another attempt", self.gated("held", text=json.dumps(
                    {"run_id": "7", "run_attempt": "1", "decision": "held"}), attempt=2),
                 "names attempt 1, not the 2 its artifact does"),
                ("a decision no gate writes", self.gated("chek"), "holds the decision 'chek', which no gate writes"),
                ("an empty decision", self.gated(""), "holds the decision '', which no gate writes"),
                ("no decision", self.gated("held", text=json.dumps({"run_id": "7", "run_attempt": "1"})),
                 "holds the decision None, which no gate writes"),
                ("no JSON", self.gated("held", text="{"), "cannot be read as JSON"),
                ("no file", empty, "holds no gate.json")):
            with self.subTest(name):
                with self.assertRaises(leg_selection.Unreadable) as raised:
                    manifest.legs()
                self.assertIn(want, str(raised.exception))
        # The control: the same shape with a decision the gate writes reads, and `check` owes its legs.
        self.assertEqual(len(self.gated("check", attempt=2).legs()[0]), 4)


def tearDownModule():
    for made in MADE:
        made.cleanup()


unittest.main(argv=[sys.argv[0]], verbosity=2)
PY
