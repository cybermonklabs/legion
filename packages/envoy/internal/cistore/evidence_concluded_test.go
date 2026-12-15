package cistore

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

func concludedObservation(t *testing.T, id uint64, status, conclusion string) contracts.CIObservation {
	t.Helper()
	completed := ""
	if status == "completed" {
		completed = "2026-12-01T09:56:00Z"
	}
	return mainBuildRun(t, "check_run", fmt.Sprintf(`{"id": %d, "name": "lint", "head_sha": %q,
		"status": %q, "conclusion": %q, "started_at": "2026-12-01T09:51:00Z", "completed_at": %q,
		"html_url": "https://github.com/acme/widgets/runs/%d", "check_suite": {"id": 9001}, "app": {"id": 57789, "slug": "other-app"}}`,
		id, mainBuildHead.sha, status, conclusion, completed, id))
}

// Run 200 decides below the skipped run even when either lower run arrives last.
func TestTheEvidenceConcludedRunMatchesTheFoldInEveryArrivalOrder(t *testing.T) {
	failed := concludedObservation(t, 100, "completed", "failure")
	passed := concludedObservation(t, 200, "completed", "success")
	skipped := concludedObservation(t, 300, "completed", "skipped")
	for _, order := range [][3]contracts.CIObservation{
		{failed, passed, skipped}, {failed, skipped, passed},
		{passed, failed, skipped}, {passed, skipped, failed},
		{skipped, failed, passed}, {skipped, passed, failed},
	} {
		t.Run(fmt.Sprintf("%d-%d-%d", order[0].CheckRunID, order[1].CheckRunID, order[2].CheckRunID), func(t *testing.T) {
			compareConcludedPaths(t, order[:])
		})
	}
}

// Neutral runs and completed reruns still decide alone; non-concluding older runs decide nothing.
func TestTheEvidenceConcludedRunFollowsTheFoldThroughReruns(t *testing.T) {
	failed := concludedObservation(t, 200, "completed", "failure")
	skipped := concludedObservation(t, 300, "completed", "skipped")
	for _, tc := range []struct {
		name string
		runs []contracts.CIObservation
	}{
		{"a failed run below a skipped run", []contracts.CIObservation{skipped, failed, failed}},
		{"a skipped run above a failed run", []contracts.CIObservation{failed, skipped, failed}},
		{"a rerun passes", []contracts.CIObservation{skipped, failed, concludedObservation(t, 400, "completed", "success")}},
		{"a neutral run decides alone", []contracts.CIObservation{failed, concludedObservation(t, 300, "completed", "neutral"), failed}},
		{"a neutral run arrives first", []contracts.CIObservation{concludedObservation(t, 300, "completed", "neutral"), failed}},
		{"older runs that did not conclude", []contracts.CIObservation{skipped,
			concludedObservation(t, 100, "queued", ""), concludedObservation(t, 150, "in_progress", ""),
			concludedObservation(t, 200, "completed", ""), concludedObservation(t, 250, "completed", "skipped")}},
	} {
		t.Run(tc.name, func(t *testing.T) { compareConcludedPaths(t, tc.runs) })
	}
}

func compareConcludedPaths(t *testing.T, runs []contracts.CIObservation) {
	t.Helper()
	r := newBridgeRig(t)
	fold := r.mainFold(t)
	other := mainBuildHead
	other.number, other.sha = "9", "89abcdef0123456789abcdef0123456789abcdef"
	for step, run := range runs {
		r.fake.Advance(time.Second)
		observeEvidence(t, r.store, run)
		mainRun := run
		mainRun.Number, mainRun.SHA = other.number, other.sha
		if err := fold.Record(t.Context(), mainRun); err != nil {
			t.Fatal(err)
		}
		derived := getState(t, r.store, mainBuildHead.owner, mainBuildHead.repo, mainBuildHead.number, mainBuildHead.sha)
		main := getState(t, fold, other.owner, other.repo, other.number, other.sha)
		got, err := json.Marshal(derived.Checks)
		if err != nil {
			t.Fatal(err)
		}
		want, err := json.Marshal(main.Checks)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) || derived.Hash() != main.Hash() || derived.Generation != main.Generation || derived.LastEventAt != main.LastEventAt {
			t.Fatalf("step %d run %d: evidence checks %s hash %s generation %d last-event %d; fold checks %s hash %s generation %d last-event %d",
				step, run.CheckRunID, got, derived.Hash(), derived.Generation, derived.LastEventAt, want, main.Hash(), main.Generation, main.LastEventAt)
		}
		if got, want := SummaryOf(derived).ConcludedRuns, SummaryOf(main).ConcludedRuns; !slices.Equal(got, want) {
			t.Fatalf("step %d: evidence concluded_runs %+v; fold %+v", step, got, want)
		}
	}
}

// A late concluded run changes a settled skipped check even though its primary run did not move.
func TestAConcludedChangeRearmsLikeTheFold(t *testing.T) {
	forWindowPaths(t, func(t *testing.T, evidence bool) {
		conn, closeConn := connectNATS(t)
		defer closeConn()
		fake := verifyFake()
		options, _ := windowEvidence(t, conn, evidence)
		options = append(options, WithClock(stampsOn(t, fake)))
		s := openStore(t, conn, options...)
		skipped := concludedObservation(t, 300, "completed", "skipped")
		failed := concludedObservation(t, 200, "completed", "failure")
		recordAll(t, s, skipped)
		before := getState(t, s, skipped.Owner, skipped.Repo, skipped.Number, skipped.SHA)
		before.SettledEmitted, before.EmittedCount, before.SettledHash = true, 1, before.Hash()
		raw, err := json.Marshal(before)
		if err != nil {
			t.Fatal(err)
		}
		putRaw(t, s, keyOf(skipped), raw)
		fake.Advance(time.Second)
		recordAll(t, s, failed)
		after := getState(t, s, skipped.Owner, skipped.Repo, skipped.Number, skipped.SHA)
		if after.Checks[skipped.CheckName].Concluded.CheckRunID != 200 || after.Hash() == before.Hash() || after.Generation != before.Generation+1 || after.SettledEmitted || after.SettledHash != "" || after.LastEventAt != fake.Now().UnixMilli() {
			t.Fatalf("the concluded-only change did not rearm: before %+v; after %+v", before, after)
		}
	})
}

// In a live series, a lower run the series holds unresolved or guarded above the name's highest
// readable concluding run holds a skipped primary over both (the in-series hold): main's fold would
// name that run's conclusion, which no read settled, in place of the older pass. A hidden run below
// such a concluding run holds nothing (row (j), testAHiddenRunBelowAConcludingRun).
func TestAHiddenLowerRunHoldsASkippedCheck(t *testing.T) {
	for _, guarded := range []bool{false, true} {
		name := "unresolved"
		if guarded {
			name = "guarded"
		}
		t.Run(name, func(t *testing.T) {
			g := newGuardRig(t)
			passed := concludedObservation(t, 100, "completed", "success")
			failed := concludedObservation(t, 200, "completed", "failure")
			skipped := concludedObservation(t, 300, "completed", "skipped")
			if guarded {
				if err := g.mainFold(t).Record(t.Context(), failed); err != nil {
					t.Fatal(err)
				}
				observeEvidence(t, g.store, passed)
				liveGuard(t, evidenceOf(t, g.store, failed), failed)
				// The change that guards the build before's run also anchors the whole-read hold; an
				// answer at S1 that omits run 200 releases that hold and leaves the guard, so only the
				// in-series hold can hold 300.
				g.answer(t, evidenceHeadOf(passed), evidenceOf(t, g.store, passed).Seq, passed)
				if value := evidenceOf(t, g.store, failed); value.WholeReadAt == 0 {
					t.Fatal("the answer at S1 left the whole-read hold standing")
				}
				liveGuard(t, evidenceOf(t, g.store, failed), failed)
			} else {
				observeEvidence(t, g.store, passed)
				observeEvidence(t, g.store, failed)
				late := failed
				late.Conclusion = "success"
				observeEvidence(t, g.store, late)
				if !runIn(t, evidenceOf(t, g.store, failed), failed).Unresolved {
					t.Fatal("the two completions left run 200 resolved")
				}
			}
			observeEvidence(t, g.store, skipped)
			g.assertMasked(t, skipped, skipped.CheckName)
			st := g.record(t, skipped)
			if got := SummaryOf(st).ConcludedRuns; got != nil {
				t.Fatalf("the held check names concluded runs: %+v", got)
			}
			g.settleNothing(t, skipped, "a hidden lower failure beneath a skipped run")

			// Without the hold the same evidence would tell the roles that run 100 passed.
			control := st
			control.Checks = maps.Clone(st.Checks)
			check := control.Checks[skipped.CheckName]
			check.Status, check.Conclusion = skipped.Status, skipped.Conclusion
			check.Concluded = ConcludedRun{CheckRunID: checkRunID(passed.CheckRunID), Conclusion: passed.Conclusion, URL: passed.URL, ObservedAt: passed.ObservedAt}
			control.Checks[skipped.CheckName] = check
			want := []ConcludedRunRef{{Name: skipped.CheckName, ID: 100, Conclusion: "success", Group: "passed"}}
			if !settlementReady(control) || !slices.Equal(SummaryOf(control).ConcludedRuns, want) {
				t.Fatalf("removing only the hold is not a publishable false pass: %+v", control)
			}
			raw, err := json.Marshal(control)
			if err != nil {
				t.Fatal(err)
			}
			putRaw(t, g.store, keyOf(skipped), raw)
			g.settleNothing(t, skipped, "the publish gate over a record with only its hold removed")
			g.assertMasked(t, skipped, skipped.CheckName)

			newer := concludedObservation(t, 250, "completed", "success")
			observeEvidence(t, g.store, newer)
			st = g.record(t, skipped)
			if check := st.Checks[skipped.CheckName]; check.Status != "completed" || check.Conclusion != "skipped" || check.Concluded.CheckRunID != 250 || markerOf(st) != nil {
				t.Fatalf("a readable conclusion above the hidden run did not end its hold: %+v", st)
			}
			sum := onlySettlement(t, g.settle(t, skipped), "the readable newer conclusion")
			if got := sum.ConcludedRuns; len(got) != 1 || got[0].ID != 250 || got[0].Conclusion != "success" {
				t.Fatalf("the settlement did not name the readable newer conclusion: %+v", got)
			}
		})
	}
	t.Run("(j) below the highest readable concluding run", testAHiddenRunBelowAConcludingRun)
	t.Run("(g) an unresolved run's telemetry", testUnresolvedTelemetry)
	t.Run("(l) overlapping writes", testOverlappingWrites)
}

// After expiry the bridge learns a concluded run's App from the other runs, never from the skipped
// run above it: given App A's id, App B's failure would stop being App B's newest run.
func TestAConcludedRunOfAnotherAppKeepsItsAppAcrossExpiry(t *testing.T) {
	r := newBridgeRig(t)
	failed := sharedRun(t, sharedAppB, 250, "failure")
	skipped := sharedRun(t, sharedAppA, 300, "skipped")
	observeEvidence(t, r.store, failed)
	observeEvidence(t, r.store, skipped)
	before := getState(t, r.store, skipped.Owner, skipped.Repo, skipped.Number, skipped.SHA)
	if before.Checks[skipped.CheckName].Concluded.CheckRunID != 250 || before.Ext == nil || len(before.Ext.OtherRuns) != 1 || before.Ext.OtherRuns[0].CheckRunID != 250 {
		t.Fatalf("the record does not keep App B's failure as both concluded and other run: %+v", before)
	}
	r.expireEvidence(t)
	observeEvidence(t, r.store, skipped)
	if run := runIn(t, evidenceOf(t, r.store, failed), failed); run.AppID != 57789 {
		t.Fatalf("the bridged concluded run has App %d, want App B's 57789: %+v", run.AppID, run)
	}
	after := getState(t, r.store, skipped.Owner, skipped.Repo, skipped.Number, skipped.SHA)
	got, err := json.Marshal([]any{after.Checks, after.Ext.OtherRuns})
	if err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal([]any{before.Checks, before.Ext.OtherRuns})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) || after.Hash() != before.Hash() {
		t.Fatalf("expiry changed the record: before %s hash %s; after %s hash %s", want, before.Hash(), got, after.Hash())
	}
}
