package cistore

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
)

// A shared name's failure must not pass after the build before writes the pull request's record,
// on live evidence throughout: the schedules of the ci-fold model's
// aSharedNameFailureCannotPassAfterABuildBeforeWriteTest (tests/models/ci-fold) and its
// settlementGroupsSafe, with no expiry and no observation the schedule does not name.
//
// The unresolved sibling, with and without an earlier publication:
//
//  1. App A's run 100 of the name completes failure, the first observation the evidence takes.
//  2. App B's run 200 of the same name completes success.
//  3. Where the row publishes first, this build's summary pass settles the pull request with the
//     name failed: App B's pass does not hide App A's failure (settledPlacement).
//  4. A stale observation of run 100 completing success makes it unresolved, and the name's entry
//     is in progress with no conclusion while either App's newest run of it is unresolved.
//  5. The build before (mainFold, a store with no evidence bucket) writes the record, stored with
//     schema 1 and no Ext: it takes run 200's completion again at an equal time, which replaces the
//     name's in-progress entry, a real write that moves the record's revision. The evidence holds
//     run 200 completed success, so it accounts for the record, and the record's only completed
//     entry is of a resolved run, so the per-run publish gate does not hold either.
//  6. This build's summary pass runs, through bridgeBeforeClaim and bridgeBeforePublish: it
//     restores the record from the live evidence, the name in progress with run 100 beside it, and
//     publishes nothing.
//
// A diagnostic row keeps the probe this schedule began as: the build before writes another check of
// the head, which brings a run the evidence lacks, so the bridge rather than the restoration writes
// the record again.
//
// The resolved failing sibling: App A's run 100 completes failure and settles failed; the evidence
// alone takes App B's run 200 completing success (a nameless observation, or a bare read answer),
// leaving the pull request's record behind; then the build before's fold takes run 200's completion
// into that record, replacing the name's entry and dropping Ext, a real write the evidence accounts
// for. This build restores other_runs from the evidence, with no generation of its own, and settles
// the name failed at the generation the build before's write moved the record to.
//
// No settlement published after the first may put the name in passed while live evidence holds App
// A's failed or unresolved run.
func TestASharedNameFailureCannotPassAfterABuildBeforeWrite(t *testing.T) {
	for _, publish := range []bool{true, false} {
		name := "the unresolved sibling, the build before takes run 200 again"
		if !publish {
			name += ", with no earlier publication"
		}
		t.Run(name, func(t *testing.T) {
			s := startSharedNameSchedule(t, publish)
			_, _, before := storedRaw(t, s.r.store, s.key)
			if _, err := s.r.mainFold(t).Record(t.Context(), s.passed); err != nil {
				t.Fatal(err)
			}
			st := s.legacyWrite(t, "step 5 record", before)
			if check := st.Checks[s.name()]; uint64(check.CheckRunID) != s.passed.CheckRunID || check.Status != "completed" || check.Conclusion != "success" {
				t.Fatalf("step 5: the build before's write left the entry of %s %+v; want run %d completed success", s.name(), check, s.passed.CheckRunID)
			}
			value := evidenceOf(t, s.r.store, s.failed)
			if value.Seq == 0 || !value.accountsFor(st) || value.gatesPublish(st) {
				t.Fatalf("step 5: the evidence at %d accounts for the record %t and its per-run gate holds %t; want active evidence that accounts for it and no gate",
					value.Seq, value.accountsFor(st), value.gatesPublish(st))
			}
			s.settleNoPass(t)
			restored := s.record(t, "step 6 restored record")
			if check := restored.Checks[s.name()]; check.Status != "in_progress" || check.Conclusion != "" || !slices.Equal(markerOf(restored), []uint64{s.failed.CheckRunID}) {
				t.Fatalf("step 6 left the entry of %s %+v with marker %v; want it in progress and run %d marked", s.name(), check, markerOf(restored), s.failed.CheckRunID)
			}
			s.settleNoChange(t)
		})
	}

	t.Run("diagnostic: the build before writes another check", func(t *testing.T) {
		s := startSharedNameSchedule(t, true)
		another := sharedRun(t, sharedAppA, 300, "success")
		another.CheckName = "late"
		_, _, before := storedRaw(t, s.r.store, s.key)
		if _, err := s.r.mainFold(t).Record(t.Context(), another); err != nil {
			t.Fatal(err)
		}
		st := s.legacyWrite(t, "step 5 record", before)
		if check := st.Checks[another.CheckName]; uint64(check.CheckRunID) != another.CheckRunID || check.Status != "completed" || check.Conclusion != "success" {
			t.Fatalf("step 5: the build before's write left the entry of %s %+v; want run %d completed success", another.CheckName, check, another.CheckRunID)
		}
		s.settleNoPass(t)
	})

	for _, advance := range []struct {
		name  string
		apply func(t *testing.T, s *sharedNameSchedule)
	}{
		{"a nameless observation", func(t *testing.T, s *sharedNameSchedule) {
			bare := s.passed
			bare.Number = ""
			observeEvidence(t, s.r.store, bare)
		}},
		{"a bare read answer", func(t *testing.T, s *sharedNameSchedule) {
			s.bareAnswer(t, s.failed, s.passed)
		}},
	} {
		t.Run("the resolved failing sibling, the evidence advanced by "+advance.name, func(t *testing.T) {
			s := newSharedNameSchedule(t)
			observeEvidence(t, s.r.store, s.failed)
			s.settled = onlySettlement(t, s.r.settleNow(t, s.pub, s.logger, s.key), "App A's failure")
			if run := runOf(t, s.settled, s.name()); run.ID != s.failed.CheckRunID || !slices.Contains(s.settled.Failed.Checks, s.name()) {
				t.Fatalf("the first settlement is %+v, want %s failed at run %d", s.settled, s.name(), s.failed.CheckRunID)
			}
			_, _, lagging := storedRaw(t, s.r.store, s.key)
			advance.apply(t, s)
			if _, _, revision := storedRaw(t, s.r.store, s.key); revision != lagging {
				t.Fatalf("advancing the evidence alone wrote the pull request's record, revision %d to %d", lagging, revision)
			}
			if i := evidenceOf(t, s.r.store, s.failed).runIndex(int64(s.passed.CheckRunID)); i < 0 {
				t.Fatal("the evidence did not take App B's run")
			}
			if _, err := s.r.mainFold(t).Record(t.Context(), s.passed); err != nil {
				t.Fatal(err)
			}
			st := s.legacyWrite(t, "the build before's record", lagging)
			if check := st.Checks[s.name()]; uint64(check.CheckRunID) != s.passed.CheckRunID || check.Conclusion != "success" || st.Generation != s.settled.Generation+1 {
				t.Fatalf("the build before's write left the entry of %s %+v at generation %d; want run %d's success at %d", s.name(), check, st.Generation, s.passed.CheckRunID, s.settled.Generation+1)
			}
			value := evidenceOf(t, s.r.store, s.failed)
			if value.Seq == 0 || !value.accountsFor(st) || value.gatesPublish(st) {
				t.Fatalf("the evidence at %d accounts for the record %t and its per-run gate holds %t; want active evidence that accounts for it and no gate",
					value.Seq, value.accountsFor(st), value.gatesPublish(st))
			}
			if restoring := s.r.settleNow(t, s.pub, s.logger, s.key); len(restoring) != 0 {
				t.Fatalf("the pass over the build before's record published %+v, want the record restored first", restoring)
			}
			restored := s.record(t, "the restored record")
			if restored.Ext == nil || len(restored.Ext.OtherRuns) != 1 || uint64(restored.Ext.OtherRuns[0].CheckRunID) != s.failed.CheckRunID ||
				restored.Ext.OtherRuns[0].Conclusion != "failure" || restored.Generation != st.Generation {
				t.Fatalf("the restoration left %+v at generation %d; want App A's failure in other_runs at the build before's generation %d", restored.Ext, restored.Generation, st.Generation)
			}
			settled := onlySettlement(t, s.r.settleNow(t, s.pub, s.logger, s.key), "the pass after the restoration")
			if !slices.Contains(settled.Failed.Checks, s.name()) || runOf(t, settled, s.name()).ID != s.passed.CheckRunID || settled.Generation != st.Generation {
				t.Fatalf("the settlement %+v is not %s failed at run %d at exactly generation %d", settled, s.name(), s.passed.CheckRunID, st.Generation)
			}
			for _, published := range settlementsOf(t, s.pub.all()) {
				if slices.Contains(published.Passed.Checks, s.name()) {
					t.Fatalf("a settlement put %s in passed while App A's run failed: %+v", s.name(), published)
				}
			}
			s.settleNoChange(t)
		})
	}
}

// sharedNameSchedule is one run of a schedule of TestASharedNameFailureCannotPassAfterABuildBeforeWrite
// on its own rig.
type sharedNameSchedule struct {
	r *bridgeRig
	// failed is App A's run 100 of the name, failed; passed is App B's run 200 of it, passed.
	failed, passed contracts.CIObservation
	key            string
	pub            *recPub
	logger         *logging.Logger
	// settled is the schedule's first settlement, the name failed, zero where it published none.
	settled Summary
}

// newSharedNameSchedule is a schedule on a rig of its own, with no observation yet.
func newSharedNameSchedule(t *testing.T) *sharedNameSchedule {
	t.Helper()
	failed := sharedRun(t, sharedAppA, 100, "failure")
	return &sharedNameSchedule{
		r:      newBridgeRig(t),
		failed: failed,
		passed: sharedRun(t, sharedAppB, 200, "success"),
		key:    Key(failed.Owner, failed.Repo, failed.Number, failed.SHA),
		pub:    &recPub{},
		logger: logging.New("test"),
	}
}

// startSharedNameSchedule runs the unresolved sibling's first four steps on a rig of its own: both
// Apps' completions, where publish says so this build's pass settling the name failed, and the
// stale success that leaves run 100 unresolved.
func startSharedNameSchedule(t *testing.T, publish bool) *sharedNameSchedule {
	t.Helper()
	s := newSharedNameSchedule(t)
	observeEvidence(t, s.r.store, s.failed)
	observeEvidence(t, s.r.store, s.passed)
	if publish {
		s.settled = onlySettlement(t, s.r.settleNow(t, s.pub, s.logger, s.key), "step 3, the pass after both completions")
		t.Logf("step 3 settlement at generation %d: %s", s.settled.Generation, marshalled(t, s.settled))
		if run := runOf(t, s.settled, s.name()); run.ID != s.passed.CheckRunID || !slices.Contains(s.settled.Failed.Checks, s.name()) {
			t.Fatalf("step 3 settled %s as %+v, want it failed at run %d: %+v", s.name(), run, s.passed.CheckRunID, s.settled)
		}
	}

	stale := s.failed
	stale.Conclusion = "success"
	observeEvidence(t, s.r.store, stale)
	if run := s.failedRun(t, "step 4 evidence"); !run.Unresolved {
		t.Fatalf("step 4: the stale success left run %d resolved: %+v", run.ID, run)
	}
	st := s.record(t, "step 4 record")
	t.Logf("step 4 record settlementReady: %t", settlementReady(st))
	if check := st.Checks[s.name()]; check.Status != "in_progress" || check.Conclusion != "" {
		t.Fatalf("step 4: the record's entry of %s is %+v, want in_progress with no conclusion while run %d is unresolved", s.name(), check, s.failed.CheckRunID)
	}
	return s
}

// name is the check name both Apps' runs share.
func (s *sharedNameSchedule) name() string {
	return s.failed.CheckName
}

// record logs the pull request's record as the bucket holds it and answers it decoded.
func (s *sharedNameSchedule) record(t *testing.T, label string) State {
	t.Helper()
	raw, _, revision := storedRaw(t, s.r.store, s.key)
	t.Logf("%s at revision %d: %s", label, revision, raw)
	var st State
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	return st
}

// legacyWrite answers the record the build before's write left, failing t unless that write was a
// real one, past the revision before, stored as the build before stores a record: schema 1 and no
// ext.
func (s *sharedNameSchedule) legacyWrite(t *testing.T, label string, before uint64) State {
	t.Helper()
	_, wire, revision := storedRaw(t, s.r.store, s.key)
	st := s.record(t, label)
	if _, ext := wire["ext"]; revision <= before || ext || string(wire["schema"]) != "1" || st.Ext != nil {
		t.Fatalf("%s: the build before's write left revision %d (was %d), ext stored %t, schema %s; want a moved revision, no ext and schema 1",
			label, revision, before, ext, wire["schema"])
	}
	return st
}

// failedRun logs the head's evidence record and answers its run of App A.
func (s *sharedNameSchedule) failedRun(t *testing.T, label string) cievidence.CheckRun {
	t.Helper()
	value := evidenceOf(t, s.r.store, s.failed)
	t.Logf("%s: %s", label, marshalled(t, value))
	i := slices.IndexFunc(value.Record.CheckRuns, func(run cievidence.CheckRun) bool { return run.ID == int64(s.failed.CheckRunID) })
	if i < 0 {
		t.Fatalf("the evidence record holds no run %d: %+v", s.failed.CheckRunID, value.Record.CheckRuns)
	}
	return value.Record.CheckRuns[i]
}

// settleNoPass runs the unresolved sibling's last step, this build's summary pass, logs the record
// after it, the evidence record and every settlement published, and fails where a settlement of
// the pass puts the shared name in passed while run 100 is unresolved, or where run 100 is no longer
// unresolved with no read answer.
func (s *sharedNameSchedule) settleNoPass(t *testing.T) {
	t.Helper()
	after := s.r.settleNow(t, s.pub, s.logger, s.key)
	t.Logf("step 6 pass published %d settlements", len(after))
	s.record(t, "step 6 record")
	unresolved := s.failedRun(t, "step 6 evidence")
	for i, settlement := range settlementsOf(t, s.pub.all()) {
		t.Logf("settlement %d of %d at generation %d: %s", i+1, s.pub.count(), settlement.Generation, marshalled(t, settlement))
	}
	if !unresolved.Unresolved {
		t.Errorf("step 6: run %d is resolved with no read answer: %+v", unresolved.ID, unresolved)
	}
	for _, settlement := range after {
		if slices.Contains(settlement.Passed.Checks, s.name()) && unresolved.Unresolved {
			t.Errorf("step 6 published %s passed at generation %d (run %+v) while run %d is unresolved; the first settlement was at generation %d",
				s.name(), settlement.Generation, runOf(t, settlement, s.name()), s.failed.CheckRunID, s.settled.Generation)
		}
	}
}

// settleNoChange runs one more summary pass and fails unless it published nothing and left the
// record's revision as it was: a restored record is not written again.
func (s *sharedNameSchedule) settleNoChange(t *testing.T) {
	t.Helper()
	_, _, before := storedRaw(t, s.r.store, s.key)
	if again := s.r.settleNow(t, s.pub, s.logger, s.key); len(again) != 0 {
		t.Fatalf("the pass after the restoration published %+v, want nothing", again)
	}
	if _, _, after := storedRaw(t, s.r.store, s.key); after != before {
		t.Fatalf("the pass after the restoration wrote the record again, revision %d to %d", before, after)
	}
}

// marshalled is value as JSON, for a log line.
func marshalled(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
