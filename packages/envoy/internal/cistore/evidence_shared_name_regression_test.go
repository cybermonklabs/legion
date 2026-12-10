package cistore

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
)

// A shared name's failure must not pass after the build before writes the pull request's record
// while one App's run of the name is unresolved: the schedule of the ci-fold model's
// aSharedNameFailureCannotPassAfterABuildBeforeWriteTest (tests/models/ci-fold), on live evidence
// throughout, with no expiry, no read answer and no observation the schedule does not name.
//
//  1. App A's run 100 of the name completes failure, the first observation the evidence takes.
//  2. App B's run 200 of the same name completes success.
//  3. This build's summary pass settles the pull request with the name failed: App B's pass does
//     not hide App A's failure (settledPlacement).
//  4. A stale observation of run 100 completing success makes it unresolved, and the name's entry
//     is expected in progress with no conclusion while either App's newest run of it is
//     unresolved.
//  5. The build before (mainFold, a store with no evidence bucket) writes the record, stored with
//     schema 1 and no Ext: it takes run 200's completion again at an equal time, or a completion of
//     another check of the head, App A's run 300 of the name late.
//  6. This build's summary pass runs, through bridgeBeforeClaim and bridgeBeforePublish.
//
// No settlement published after the third step may put the name in passed while run 100 is
// unresolved. A step's expectation that does not hold is an error rather than a stop, so the
// schedule runs to its last pass and each record and settlement is logged either way.
func TestASharedNameFailureCannotPassAfterABuildBeforeWrite(t *testing.T) {
	t.Run("the build before takes run 200 again", func(t *testing.T) {
		s := startSharedNameSchedule(t)
		if err := s.r.mainFold(t).Record(t.Context(), s.passed); err != nil {
			t.Fatal(err)
		}
		st := s.record(t, "step 5 record")
		s.failedRun(t, "step 5 evidence")
		t.Logf("step 5 record settlementReady: %t", settlementReady(st))
		if check := st.Checks[s.name()]; st.Schema != recordSchema || st.Ext != nil ||
			uint64(check.CheckRunID) != s.passed.CheckRunID || check.Status != "completed" || check.Conclusion != "success" {
			t.Errorf("step 5: the build before's write left schema %d, Ext held %t and the entry of %s %+v; want schema %d, no Ext and run %d completed success",
				st.Schema, st.Ext != nil, s.name(), check, recordSchema, s.passed.CheckRunID)
		}
		s.settleNoPass(t)
	})

	t.Run("the build before writes another check", func(t *testing.T) {
		s := startSharedNameSchedule(t)
		another := sharedRun(t, sharedAppA, 300, "success")
		another.CheckName = "late"
		if err := s.r.mainFold(t).Record(t.Context(), another); err != nil {
			t.Fatal(err)
		}
		st := s.record(t, "step 5 record")
		s.failedRun(t, "step 5 evidence")
		t.Logf("step 5 record settlementReady: %t", settlementReady(st))
		if check := st.Checks[another.CheckName]; st.Schema != recordSchema || st.Ext != nil ||
			uint64(check.CheckRunID) != another.CheckRunID || check.Status != "completed" || check.Conclusion != "success" {
			t.Errorf("step 5: the build before's write left schema %d, Ext %s and the entry of %s %+v; want schema %d, no Ext, no other_runs and run %d completed success",
				st.Schema, marshalled(t, st.Ext), another.CheckName, check, recordSchema, another.CheckRunID)
		}
		s.record(t, "step 6 record before the pass")
		s.settleNoPass(t)
	})
}

// sharedNameSchedule is one run of TestASharedNameFailureCannotPassAfterABuildBeforeWrite's
// schedule on its own rig, through its fourth step (startSharedNameSchedule).
type sharedNameSchedule struct {
	r *bridgeRig
	// failed is App A's run 100 of the name, failed; passed is App B's run 200 of it, passed.
	failed, passed contracts.CIObservation
	key            string
	pub            *recPub
	logger         *logging.Logger
	// settled is the third step's settlement, the name failed.
	settled Summary
}

// startSharedNameSchedule runs the schedule's first four steps on a rig of its own: both Apps'
// completions, this build's pass settling the name failed, and the stale success that leaves run
// 100 unresolved.
func startSharedNameSchedule(t *testing.T) *sharedNameSchedule {
	t.Helper()
	failed := sharedRun(t, sharedAppA, 100, "failure")
	s := &sharedNameSchedule{
		r:      newBridgeRig(t),
		failed: failed,
		passed: sharedRun(t, sharedAppB, 200, "success"),
		key:    Key(failed.Owner, failed.Repo, failed.Number, failed.SHA),
		pub:    &recPub{},
		logger: logging.New("test"),
	}
	observeEvidence(t, s.r.store, s.failed)
	observeEvidence(t, s.r.store, s.passed)

	s.settled = onlySettlement(t, s.r.settleNow(t, s.pub, s.logger, s.key), "step 3, the pass after both completions")
	t.Logf("step 3 settlement at generation %d: %s", s.settled.Generation, marshalled(t, s.settled))
	if run := runOf(t, s.settled, s.name()); run.ID != s.passed.CheckRunID || !slices.Contains(s.settled.Failed.Checks, s.name()) {
		t.Fatalf("step 3 settled %s as %+v, want it failed at run %d: %+v", s.name(), run, s.passed.CheckRunID, s.settled)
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
		t.Errorf("step 4: the record's entry of %s is %+v, want in_progress with no conclusion while run %d is unresolved", s.name(), check, s.failed.CheckRunID)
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

// settleNoPass runs the schedule's last step, this build's summary pass, logs the record after it,
// the evidence record and every settlement published, and fails where a settlement of the pass puts
// the shared name in passed while run 100 is unresolved.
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
			t.Errorf("step 6 published %s passed at generation %d (run %+v) while run %d is unresolved; step 3 settled it failed at generation %d",
				s.name(), settlement.Generation, runOf(t, settlement, s.name()), s.failed.CheckRunID, s.settled.Generation)
		}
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
