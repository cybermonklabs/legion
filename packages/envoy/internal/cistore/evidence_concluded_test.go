package cistore

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
)

// fillCarriedConflicts keeps, for every completed run of value, two carried conclusions of one
// class, failure and timed_out, as a series at its largest keeps them (takeCarried): the bound tests
// count them in a value at the bound.
func fillCarriedConflicts(value *evidenceValue) {
	for _, run := range value.Record.CheckRuns {
		if run.Status == cievidence.RunCompleted {
			value.CarriedConflicts = append(value.CarriedConflicts, carriedConflict{ID: run.ID, Conclusion: "failure"}, carriedConflict{ID: run.ID, Conclusion: "timed_out"})
		}
	}
	slices.SortFunc(value.CarriedConflicts, compareCarriedConflicts)
}

// concludedObservation is run id of lint, App 57789's, as testdata/main-build's concluded-run files
// hold it (capture.txt, captureLint): the capture and this build map the same object.
func concludedObservation(t *testing.T, id uint64, status, conclusion string) contracts.CIObservation {
	t.Helper()
	return concludedObservationOf(t, sharedAppB, id, status, conclusion)
}

// concludedObservationOf is concludedObservation of the App app.
func concludedObservationOf(t *testing.T, app [2]string, id uint64, status, conclusion string) contracts.CIObservation {
	t.Helper()
	completed := ""
	if status == "completed" {
		completed = "2026-12-01T09:56:00Z"
	}
	return mainBuildRun(t, "check_run", fmt.Sprintf(`{"id": %d, "name": "lint", "head_sha": %q,
		"status": %q, "conclusion": %q, "started_at": "2026-12-01T09:51:00Z", "completed_at": %q,
		"html_url": "https://github.com/acme/widgets/runs/%d", "check_suite": {"id": 9001}, "app": {"id": %s, "slug": %q}}`,
		id, mainBuildHead.sha, status, conclusion, completed, id, app[0], app[1]))
}

// mainConcludedRecords is testdata/main-build/<name>.records.jsonl: the record main's writer stored
// after each write of the case, decoded with this build's State.
func mainConcludedRecords(t *testing.T, name string) []State {
	t.Helper()
	lines := bytes.Split(mainBuildFile(t, name+".records.jsonl"), []byte("\n"))
	records := make([]State, len(lines))
	for i, line := range lines {
		if err := json.Unmarshal(line, &records[i]); err != nil {
			t.Fatalf("%s line %d: %v", name, i+1, err)
		}
	}
	return records
}

// mainConcludedSettlement is the settlement main published in testdata/main-build/<file>.
func mainConcludedSettlement(t *testing.T, file string) Summary {
	t.Helper()
	var env contracts.Envelope
	if err := json.Unmarshal(mainBuildFile(t, file), &env); err != nil {
		t.Fatal(err)
	}
	var sum Summary
	if err := json.Unmarshal([]byte(env.Payload), &sum); err != nil {
		t.Fatal(err)
	}
	return sum
}

// assertChecksOfMain fails t unless derived holds main's checks byte for byte, its concluded runs
// among them, and, where hashed, main's snapshot.
func assertChecksOfMain(t *testing.T, what string, derived, main State, hashed bool) {
	t.Helper()
	got, err := json.Marshal(derived.Checks)
	if err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(main.Checks)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) || (hashed && derived.Hash() != main.Hash()) {
		t.Fatalf("%s: this build's checks %s hash %s; main's %s hash %s", what, got, derived.Hash(), want, main.Hash())
	}
}

// assertSettledAsMain fails t unless want, main's settlement of the same runs, is got whole, or,
// where this build settled the head before or counts its generation by its own changes of the
// snapshot (fresh false), whole but for the generation and whether it supersedes a settlement.
func assertSettledAsMain(t *testing.T, what string, got, want Summary, fresh bool) {
	t.Helper()
	if !fresh {
		want.Generation, want.SupersededSettlement = got.Generation, got.SupersededSettlement
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: this build settled %+v; main %+v", what, got, want)
	}
}

// Run 200 decides below the skipped run even when either lower run arrives last.
func TestTheEvidenceConcludedRunMatchesTheFoldInEveryArrivalOrder(t *testing.T) {
	runs := map[uint64]contracts.CIObservation{
		100: concludedObservation(t, 100, "completed", "failure"),
		200: concludedObservation(t, 200, "completed", "success"),
		300: concludedObservation(t, 300, "completed", "skipped"),
	}
	for _, order := range [][3]uint64{{100, 200, 300}, {100, 300, 200}, {200, 100, 300}, {200, 300, 100}, {300, 100, 200}, {300, 200, 100}} {
		name := fmt.Sprintf("concluded-order-%d-%d-%d", order[0], order[1], order[2])
		t.Run(name, func(t *testing.T) {
			compareConcludedPaths(t, name, runs[order[0]], runs[order[1]], runs[order[2]])
		})
	}
}

// Neutral runs and completed reruns still decide alone; non-concluding older runs decide nothing;
// a primary that has not concluded, whether queued, in progress or projected in progress, keeps the
// highest readable lower run that concluded.
func TestTheEvidenceConcludedRunFollowsTheFoldThroughReruns(t *testing.T) {
	failed := concludedObservation(t, 200, "completed", "failure")
	skipped := concludedObservation(t, 300, "completed", "skipped")
	queued := concludedObservation(t, 300, "queued", "")
	for _, tc := range []struct {
		name, main string
		runs       []contracts.CIObservation
	}{
		{"a failed run below a skipped run", "concluded-rerun-failed-below-skipped", []contracts.CIObservation{skipped, failed, failed}},
		{"a skipped run above a failed run", "concluded-rerun-skipped-above-failed", []contracts.CIObservation{failed, skipped, failed}},
		{"a rerun that concludes keeps no concluded run", "concluded-rerun-passes", []contracts.CIObservation{skipped, failed, concludedObservation(t, 400, "completed", "success")}},
		{"a neutral run decides alone", "concluded-rerun-neutral-decides-alone", []contracts.CIObservation{failed, concludedObservation(t, 300, "completed", "neutral"), failed}},
		{"a neutral run arrives first", "concluded-rerun-neutral-first", []contracts.CIObservation{concludedObservation(t, 300, "completed", "neutral"), failed}},
		{"older runs that did not conclude", "concluded-rerun-older-not-concluding", []contracts.CIObservation{skipped,
			concludedObservation(t, 100, "queued", ""), concludedObservation(t, 150, "in_progress", ""),
			concludedObservation(t, 200, "completed", ""), concludedObservation(t, 250, "completed", "skipped")}},
		{"a queued primary above a concluding run", "concluded-queued-primary", []contracts.CIObservation{failed, queued, concludedObservation(t, 300, "in_progress", ""), skipped}},
		{"an older run arriving last below a queued primary", "concluded-older-last-under-queued", []contracts.CIObservation{queued, failed, skipped}},
	} {
		t.Run(tc.name, func(t *testing.T) { compareConcludedPaths(t, tc.main, tc.runs...) })
	}

	// An unresolved rerun projects in progress, as main's record of the readable runs holds an
	// in-progress primary, and so concludes nothing.
	t.Run("a masked primary", func(t *testing.T) {
		r := newBridgeRig(t)
		passed, rerun := concludedObservation(t, 100, "completed", "success"), concludedObservation(t, 300, "completed", "success")
		late := rerun
		late.Conclusion = "failure"
		derived := observeConcludedSteps(t, r, passed, failed, rerun, late)
		if !runIn(t, evidenceOf(t, r.store, late), late).Unresolved {
			t.Fatal("the two completions left run 300 resolved")
		}
		main := mainConcludedRecords(t, "concluded-masked-primary")
		assertChecksOfMain(t, "the masked primary", derived, main[len(main)-1], true)
	})

	// Another App's unresolved newest run of the name masks a readable primary that concluded;
	// main's record cannot hold that run (other_runs), so the snapshot differs from main's.
	t.Run("a shared name masked by another App's unresolved run", func(t *testing.T) {
		r := newBridgeRig(t)
		other := concludedObservationOf(t, sharedAppA, 200, "completed", "success")
		otherLate := other
		otherLate.Conclusion = "failure"
		derived := observeConcludedSteps(t, r, concludedObservation(t, 100, "completed", "failure"), other,
			concludedObservation(t, 300, "completed", "success"), otherLate)
		main := mainConcludedRecords(t, "concluded-shared-name-masked")
		assertChecksOfMain(t, "the masked shared name", derived, main[len(main)-1], false)
		if derived.Ext == nil || len(derived.Ext.OtherRuns) != 1 || derived.Ext.OtherRuns[0].CheckRunID != 200 {
			t.Fatalf("the record does not hold App %s's run in other_runs: %+v", sharedAppA[0], derived.Ext)
		}
	})

	// A completed entry the build before wrote is a sparse source fact the bridge takes held; it
	// stays a candidate below the rerun.
	t.Run("a sparse fact of the build before stays a candidate", func(t *testing.T) {
		r := newBridgeRig(t)
		observeEvidence(t, r.store, concludedObservation(t, 100, "completed", "success"))
		if err := r.mainFold(t).Record(t.Context(), failed); err != nil {
			t.Fatal(err)
		}
		_, wire, _ := storedRaw(t, r.store, keyOf(failed))
		if string(wire["schema"]) != "1" || wire["ext"] != nil {
			t.Fatalf("the build before's write is not a legacy record: schema %s, ext %s", wire["schema"], wire["ext"])
		}
		observeEvidence(t, r.store, skipped)
		if run := runIn(t, evidenceOf(t, r.store, failed), failed); !run.Held || run.Status != "completed" {
			t.Fatalf("the bridge did not take run 200 as a held sparse fact: %+v", run)
		}
		derived := getState(t, r.store, mainBuildHead.owner, mainBuildHead.repo, mainBuildHead.number, mainBuildHead.sha)
		main := mainConcludedRecords(t, "concluded-sparse-candidate")
		assertChecksOfMain(t, "the sparse candidate", derived, main[len(main)-1], true)
		got := onlySettlement(t, r.settleNow(t, &recPub{}, logging.New("test"), keyOf(skipped)), "the sparse candidate")
		assertSettledAsMain(t, "the sparse candidate", got, mainConcludedSettlement(t, "concluded-sparse-candidate.envelope.json"), false)
	})
}

// compareConcludedPaths writes runs through this build, a second apart as main's capture wrote
// them, and compares each record with main's of the same step (testdata/main-build/<name>), then the
// settlement of the last with main's.
func compareConcludedPaths(t *testing.T, name string, runs ...contracts.CIObservation) {
	t.Helper()
	r := newBridgeRig(t)
	main := mainConcludedRecords(t, name)
	if len(main) != len(runs) {
		t.Fatalf("%s holds %d records, the row writes %d runs", name, len(main), len(runs))
	}
	for step, run := range runs {
		r.fake.Advance(time.Second)
		observeEvidence(t, r.store, run)
		derived := getState(t, r.store, mainBuildHead.owner, mainBuildHead.repo, mainBuildHead.number, mainBuildHead.sha)
		what := fmt.Sprintf("%s step %d run %d", name, step+1, run.CheckRunID)
		assertChecksOfMain(t, what, derived, main[step], true)
		if derived.Generation != main[step].Generation || derived.LastEventAt != main[step].LastEventAt {
			t.Fatalf("%s: generation %d last-event %d; main's %d %d", what, derived.Generation, derived.LastEventAt, main[step].Generation, main[step].LastEventAt)
		}
	}
	got := onlySettlement(t, r.settleNow(t, &recPub{}, logging.New("test"), keyOf(runs[0])), name)
	assertSettledAsMain(t, name, got, mainConcludedSettlement(t, name+".envelope.json"), true)
}

// observeConcludedSteps writes runs through this build, a second apart, failing t unless the
// generation moves by exactly one at each change of the record's snapshot, and answers the last
// record.
func observeConcludedSteps(t *testing.T, r *bridgeRig, runs ...contracts.CIObservation) State {
	t.Helper()
	var last State
	for step, run := range runs {
		r.fake.Advance(time.Second)
		observeEvidence(t, r.store, run)
		derived := getState(t, r.store, mainBuildHead.owner, mainBuildHead.repo, mainBuildHead.number, mainBuildHead.sha)
		if step > 0 {
			want := last.Generation
			if derived.Hash() != last.Hash() {
				want++
			}
			if derived.Generation != want {
				t.Fatalf("step %d run %d: generation %d, want %d", step+1, run.CheckRunID, derived.Generation, want)
			}
		}
		last = derived
	}
	return last
}

// A late concluded run changes a settled skipped check even though its primary run did not move,
// as main's capture of the same writes and passes does.
func TestAConcludedChangeRearmsLikeTheFold(t *testing.T) {
	forWindowPaths(t, func(t *testing.T, evidence bool) {
		conn, closeConn := connectNATS(t)
		defer closeConn()
		fake := clocktest.New(mainBuildStart)
		options, _ := windowEvidence(t, conn, evidence)
		s := openStore(t, conn, append(options, WithClock(stampsOn(t, fake)))...)
		main := mainConcludedRecords(t, "concluded-rearm")
		skipped := concludedObservation(t, 300, "completed", "skipped")
		pub := &recPub{}
		step := func(what string, want State, o ...contracts.CIObservation) {
			t.Helper()
			fake.Advance(time.Second)
			recordAll(t, s, o...)
			got := getState(t, s, skipped.Owner, skipped.Repo, skipped.Number, skipped.SHA)
			assertChecksOfMain(t, what, got, want, true)
			if got.Generation != want.Generation || got.SettledEmitted != want.SettledEmitted || got.SettledHash != want.SettledHash || got.LastEventAt != want.LastEventAt {
				t.Fatalf("%s: generation %d settled %t %q last-event %d; main's %d %t %q %d", what, got.Generation, got.SettledEmitted, got.SettledHash, got.LastEventAt,
					want.Generation, want.SettledEmitted, want.SettledHash, want.LastEventAt)
			}
		}
		settle := func(what, file string, marked State) {
			t.Helper()
			fake.Advance(5 * time.Second)
			_, _, revision := storedRaw(t, s, keyOf(skipped))
			cachedAt(t, s, keyOf(skipped), revision)
			before := pub.count()
			runSummaryTick(s, pub, 0, logging.New("test"))
			got := onlySettlement(t, settlementsOf(t, pub.all()[before:]), what)
			assertSettledAsMain(t, what, got, mainConcludedSettlement(t, file), true)
			if after := getState(t, s, skipped.Owner, skipped.Repo, skipped.Number, skipped.SHA); after.Generation != marked.Generation || after.SettledEmitted != marked.SettledEmitted || after.Hash() != marked.Hash() {
				t.Fatalf("%s: marked at generation %d settled %t; main's %d %t", what, after.Generation, after.SettledEmitted, marked.Generation, marked.SettledEmitted)
			}
		}
		step("the skipped run", main[0], skipped)
		settle("its settlement", "concluded-rearm.envelope.json", main[1])
		step("the concluded run below it", main[2], concludedObservation(t, 200, "completed", "failure"))
		settle("the settlement it re-armed", "concluded-rearm.rearmed.envelope.json", main[3])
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

// A pull request's record carries its concluded run (Check.Concluded) across a bridge as a field of
// its own, never as a run: it names no App and no source order, so no series imports it, guards it or
// gives it an App. A carried value whose run the series holds unresolved or guarded never becomes the
// record's concluded run; one of a readable run's id with another conclusion is that run's second
// completed observation, taken once for the series' life.
func TestACarriedConcludedSurvivesExpiryUnchanged(t *testing.T) {
	failed, passed := concludedObservation(t, 200, "completed", "failure"), concludedObservation(t, 100, "completed", "success")
	skipped := concludedObservation(t, 300, "completed", "skipped")
	for _, status := range []string{"queued", "in_progress"} {
		for _, path := range expiryPaths {
			t.Run("a derived record whose primary is "+status+" across "+path.name, func(t *testing.T) {
				g := newGuardRig(t)
				primary := concludedObservation(t, 300, status, "")
				observeEvidence(t, g.store, failed)
				observeEvidence(t, g.store, primary)
				before := g.record(t, primary)
				if got := before.Checks["lint"].Concluded; got.CheckRunID != 200 || got.Conclusion != "failure" {
					t.Fatalf("the %s primary keeps no concluded run of the failure below it: %+v", status, before.Checks)
				}
				g.expire(t, path, primary)
				g.fake.Advance(time.Second)
				observeEvidence(t, g.store, primary)
				after := g.record(t, primary)
				assertChecksOfMain(t, "the record after expiry and redelivery", after, before, true)
				if after.Generation != before.Generation {
					t.Fatalf("expiry and redelivery moved the generation from %d to %d", before.Generation, after.Generation)
				}
				assertCarriedNotImported(t, evidenceOf(t, g.store, primary), after, failed)
			})
		}
	}

	t.Run("a record main wrote keeps its concluded run and drops ext", func(t *testing.T) {
		g := newGuardRig(t)
		queued := concludedObservation(t, 300, "queued", "")
		recordAll(t, g.mainFold(t), failed, queued)
		_, wire, _ := storedRaw(t, g.store, keyOf(queued))
		if string(wire["schema"]) != "1" || wire["ext"] != nil || !bytes.Contains(wire["checks"], []byte(`"concluded"`)) {
			t.Fatalf("main's write is not a legacy record with a concluded run: %s", wire["checks"])
		}
		g.fake.Advance(time.Second)
		observeEvidence(t, g.store, queued)
		value := evidenceOf(t, g.store, queued)
		liveGuard(t, value, queued)
		after := g.record(t, queued)
		if got := after.Checks["lint"].Concluded; got.CheckRunID != 200 || got.Conclusion != "failure" {
			t.Fatalf("this build dropped the concluded run main's record carries: %+v", after.Checks)
		}
		assertCarriedNotImported(t, value, after, failed)
	})

	t.Run("a record the frozen 843acbaa writer wrote carries none", func(t *testing.T) {
		g := newGuardRig(t)
		queued := concludedObservation(t, 300, "queued", "")
		recordAll(t, g.mainFold(t), failed, queued)
		frozenStrip(t, g.store, keyOf(queued))
		g.fake.Advance(time.Second)
		observeEvidence(t, g.store, queued)
		after := g.record(t, queued)
		if got := after.Checks["lint"].Concluded; got != (ConcludedRun{}) {
			t.Fatalf("a concluded run came from no record and no evidence: %+v", got)
		}
		assertCarriedNotImported(t, evidenceOf(t, g.store, queued), after, failed)
	})

	// The whole-read hold projects the completed skipped primary in progress after the bridge and
	// releases it at the read; the carried concluded run stands throughout.
	t.Run("a derived record whose primary completed skipped", func(t *testing.T) {
		g := newGuardRig(t)
		observeEvidence(t, g.store, passed)
		observeEvidence(t, g.store, skipped)
		onlySettlement(t, g.settle(t, skipped), "the skipped check")
		before := g.record(t, skipped)
		g.expire(t, expiryPaths[0], skipped)
		g.fake.Advance(time.Second)
		observeEvidence(t, g.store, skipped)
		held := g.record(t, skipped)
		if check := held.Checks["lint"]; check.Status != "in_progress" || held.Generation != before.Generation+1 || check.Concluded != before.Checks["lint"].Concluded {
			t.Fatalf("the bridge's hold is not generation %d with the carried concluded run: before %+v, after %+v", before.Generation+1, before.Checks, held)
		}
		g.settleNothing(t, skipped, "the held skipped primary")
		head := evidenceHeadOf(skipped)
		g.answer(t, head, boundaryOf(t, g.writer, head), passed, skipped)
		g.fake.Advance(time.Second)
		observeEvidence(t, g.store, skipped)
		released := g.record(t, skipped)
		main := mainConcludedRecords(t, "concluded-read-100s-300k")
		assertChecksOfMain(t, "the released record", released, main[0], true)
		if released.Generation != before.Generation+2 {
			t.Fatalf("the write after the read is generation %d, want %d", released.Generation, before.Generation+2)
		}
		got := onlySettlement(t, g.settle(t, skipped), "the released check")
		assertSettledAsMain(t, "the released check", got, mainConcludedSettlement(t, "concluded-read-100s-300k.envelope.json"), false)
	})

	t.Run("two Apps' runs of a name", func(t *testing.T) {
		g := newGuardRig(t)
		other := concludedObservationOf(t, sharedAppA, 250, "completed", "failure")
		observeEvidence(t, g.store, other)
		observeEvidence(t, g.store, skipped)
		before := g.record(t, skipped)
		if before.Checks["lint"].Concluded.CheckRunID != 250 || before.Ext == nil || len(before.Ext.OtherRuns) != 1 {
			t.Fatalf("the record does not keep App %s's failure as both concluded and other run: %+v", sharedAppA[0], before)
		}
		g.expire(t, expiryPaths[1], skipped)
		g.fake.Advance(time.Second)
		observeEvidence(t, g.store, skipped)
		if run := runIn(t, evidenceOf(t, g.store, other), other); run.AppID != 15368 {
			t.Fatalf("run 250 has App %d, want App %s's from other_runs: %+v", run.AppID, sharedAppA[0], run)
		}
		g.settleNothing(t, skipped, "the held skipped primary")
		head := evidenceHeadOf(skipped)
		g.answer(t, head, boundaryOf(t, g.writer, head), other, skipped)
		g.fake.Advance(time.Second)
		observeEvidence(t, g.store, skipped)
		main := mainConcludedRecords(t, "concluded-read-two-apps")
		assertChecksOfMain(t, "the released record", g.record(t, skipped), main[0], false)
		got := onlySettlement(t, g.settle(t, skipped), "the released check")
		want := mainConcludedSettlement(t, "concluded-read-two-apps.envelope.json")
		if !slices.Equal(got.ConcludedRuns, want.ConcludedRuns) || !slices.Equal(got.CheckRuns, want.CheckRuns) {
			t.Fatalf("the settlement names %+v %+v; main's %+v %+v", got.CheckRuns, got.ConcludedRuns, want.CheckRuns, want.ConcludedRuns)
		}
	})

	t.Run("a carried run the series holds unresolved", func(t *testing.T) {
		g := newGuardRig(t)
		queued := concludedObservation(t, 300, "queued", "")
		recordAll(t, g.store, passed, failed, queued)
		saved, _, _ := storedRaw(t, g.store, keyOf(queued))
		if err := g.store.watcher.KV().WatchHandle().Purge(testnats.Context(t), keyOf(queued)); err != nil {
			t.Fatal(err)
		}
		g.expire(t, expiryPaths[1], queued)
		late := failed
		late.Conclusion = "success"
		recordAll(t, g.store, passed, late, failed, queued)
		if !runIn(t, evidenceOf(t, g.store, failed), failed).Unresolved {
			t.Fatal("the two completions left run 200 resolved")
		}
		putRaw(t, g.store, keyOf(queued), saved)
		g.fake.Advance(time.Second)
		observeEvidence(t, g.store, queued)
		value := evidenceOf(t, g.store, failed)
		if !runIn(t, value, failed).Unresolved || !slices.Contains(value.CarriedConflicts, carriedConflict{ID: 200, Conclusion: "failure"}) {
			t.Fatalf("the carried failure of the unresolved run is not kept beside it: %+v", value.CarriedConflicts)
		}
		if got := g.record(t, queued).Checks["lint"].Concluded; got.CheckRunID != 100 || got.Conclusion != "success" {
			t.Fatalf("the record took %+v, want the readable run 100 alone", got)
		}
	})

	t.Run("a carried run of a readable id with another conclusion", func(t *testing.T) {
		g := newGuardRig(t)
		succeeded := failed
		succeeded.Conclusion = "success"
		closed := func(o contracts.CIObservation) contracts.CIObservation { o.Number = "8"; return o }
		recordAll(t, g.store, succeeded, skipped, closed(succeeded), closed(skipped))
		g.expire(t, expiryPaths[1], skipped)
		g.fake.Advance(time.Second)
		observeEvidence(t, g.store, failed)
		value := evidenceOf(t, g.store, failed)
		if !runIn(t, value, failed).Unresolved || !slices.Equal(value.CarriedConflicts, []carriedConflict{{ID: 200, Conclusion: "success"}}) {
			t.Fatalf("the carried success of run 200 did not leave it unresolved and kept: %+v", value.CarriedConflicts)
		}
		assertEvidenceAsk(t, g.store, failed, true)
		if got := g.record(t, skipped).Checks["lint"].Concluded; got != (ConcludedRun{}) {
			t.Fatalf("the record took %+v, want neither value of run 200", got)
		}

		// Pull request 7's record no longer carries the value; 8's, closed, still does.
		g.fake.Advance(time.Second)
		observeEvidence(t, g.store, skipped)
		again := evidenceOf(t, g.store, failed)
		if !runIn(t, again, failed).Unresolved || again.Seq != value.Seq {
			t.Fatalf("re-bridging the kept conflict committed %d versions or left run 200 resolved", again.Seq-value.Seq)
		}

		head := evidenceHeadOf(skipped)
		g.answer(t, head, boundaryOf(t, g.writer, head), failed, skipped)
		g.fake.Advance(time.Second)
		observeEvidence(t, g.store, skipped)
		main := mainConcludedRecords(t, "concluded-read-200f-300k")
		assertChecksOfMain(t, "the record after the read", g.record(t, skipped), main[0], true)
		got := onlySettlement(t, g.settle(t, skipped), "the read's runs")
		assertSettledAsMain(t, "the read's runs", got, mainConcludedSettlement(t, "concluded-read-200f-300k.envelope.json"), false)
		settled := evidenceOf(t, g.store, failed)
		g.fake.Advance(time.Second)
		observeEvidence(t, g.store, skipped)
		if after := evidenceOf(t, g.store, failed); runIn(t, after, failed).Unresolved || after.Seq != settled.Seq || after.AskReason != "" {
			t.Fatalf("re-bridging the closed record's success after the read: unresolved %t, %d versions, ask %q",
				runIn(t, after, failed).Unresolved, after.Seq-settled.Seq, after.AskReason)
		}
	})

	// failure and timed_out share a class; each is its own observation of run 200.
	t.Run("two closed records carrying failure and timed_out", func(t *testing.T) {
		g := newGuardRig(t)
		succeeded := failed
		succeeded.Conclusion = "success"
		numbered := func(o contracts.CIObservation, number string) contracts.CIObservation { o.Number = number; return o }
		recordAll(t, g.store, succeeded, skipped, numbered(succeeded, "8"), numbered(skipped, "8"), numbered(succeeded, "9"), numbered(skipped, "9"))
		carry(t, g.store, keyOf(numbered(skipped, "8")), "failure")
		carry(t, g.store, keyOf(numbered(skipped, "9")), "timed_out")
		before := evidenceOf(t, g.store, failed)
		g.fake.Advance(time.Second)
		observeEvidence(t, g.store, skipped)
		value := evidenceOf(t, g.store, failed)
		// Pull request 7's own record carries success, the run's first completion; beside the
		// unresolved run it is kept too, so no record that still carries it unresolves the run again.
		want := []carriedConflict{{ID: 200, Conclusion: "failure"}, {ID: 200, Conclusion: "success"}, {ID: 200, Conclusion: "timed_out"}}
		if !runIn(t, value, failed).Unresolved || !slices.Equal(value.CarriedConflicts, want) || value.Seq == before.Seq {
			t.Fatalf("the two carried conclusions kept %+v, unresolved %t", value.CarriedConflicts, runIn(t, value, failed).Unresolved)
		}
		head := evidenceHeadOf(skipped)
		g.answer(t, head, boundaryOf(t, g.writer, head), failed, skipped)
		settled := evidenceOf(t, g.store, failed)
		g.fake.Advance(time.Second)
		observeEvidence(t, g.store, skipped)
		if after := evidenceOf(t, g.store, failed); runIn(t, after, failed).Unresolved || after.Seq != settled.Seq || after.AskReason != "" ||
			!slices.Equal(after.CarriedConflicts, want) {
			t.Fatalf("re-bridging after the read: unresolved %t, %d versions, ask %q, kept %+v",
				runIn(t, after, failed).Unresolved, after.Seq-settled.Seq, after.AskReason, after.CarriedConflicts)
		}
	})

	// The run's own completion arrives in a read answer: the same change meets the carried value.
	t.Run("a read answer of a run a record carries with another conclusion", func(t *testing.T) {
		g := newGuardRig(t)
		queued := concludedObservation(t, 300, "queued", "")
		other := queued
		other.Number = "8"
		recordAll(t, g.store, queued, other)
		carry(t, g.store, keyOf(other), "success")
		g.discharge(t, queued)
		head := evidenceHeadOf(queued)
		g.answer(t, head, boundaryOf(t, g.writer, head), failed, queued)
		value := evidenceOf(t, g.store, failed)
		if !runIn(t, value, failed).Unresolved || !slices.Equal(value.CarriedConflicts, []carriedConflict{{ID: 200, Conclusion: "success"}}) {
			t.Fatalf("the answer of run 200 failure beside a carried success: unresolved %t, kept %+v", runIn(t, value, failed).Unresolved, value.CarriedConflicts)
		}
		assertEvidenceAsk(t, g.store, failed, true)
	})

	// Option X guards the run of a record main wrote with no active evidence.
	t.Run("a carried run the series holds guarded", func(t *testing.T) {
		g := newGuardRig(t)
		queued := concludedObservation(t, 300, "queued", "")
		recordAll(t, g.mainFold(t), failed)
		observeEvidence(t, g.store, queued)
		liveGuard(t, evidenceOf(t, g.store, failed), failed)
		other := queued
		other.Number = "8"
		observeEvidence(t, g.store, other)
		for _, tc := range []struct {
			conclusion string
			unresolved bool
		}{{"failure", false}, {"success", true}} {
			carry(t, g.store, keyOf(other), tc.conclusion)
			before := evidenceOf(t, g.store, failed)
			g.fake.Advance(time.Second)
			observeEvidence(t, g.store, queued)
			after := evidenceOf(t, g.store, failed)
			committed := after.Seq != before.Seq
			if runIn(t, after, failed).Unresolved != tc.unresolved || committed != tc.unresolved {
				t.Fatalf("a carried %s of the guarded failure: unresolved %t, committed %t; want %t", tc.conclusion, runIn(t, after, failed).Unresolved, committed, tc.unresolved)
			}
		}
		assertEvidenceAsk(t, g.store, failed, true)
	})
}

// assertCarriedNotImported fails t unless value, the evidence after a bridge of st, holds no run,
// guard or App of carried's run, which st carries only as its concluded run, and st holds no other
// run of its name.
func assertCarriedNotImported(t *testing.T, value evidenceValue, st State, carried contracts.CIObservation) {
	t.Helper()
	if value.runIndex(int64(carried.CheckRunID)) >= 0 {
		t.Fatalf("the bridge imported the carried concluded run %d as a run: %+v", carried.CheckRunID, value.Record.CheckRuns)
	}
	if _, guarded := value.Guards[int64(carried.CheckRunID)]; guarded {
		t.Fatalf("the bridge guarded the carried concluded run %d", carried.CheckRunID)
	}
	if st.Ext != nil && len(st.Ext.OtherRuns) != 0 {
		t.Fatalf("the carried concluded run added other runs: %+v", st.Ext.OtherRuns)
	}
}

// carry writes key's record again with its check lint's concluded run concluded conclusion, as a
// record carries a concluded run another series derived.
func carry(t *testing.T, s *Store, key, conclusion string) {
	t.Helper()
	raw, _, _ := storedRaw(t, s, key)
	var st State
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	check := st.Checks["lint"]
	check.Concluded = ConcludedRun{CheckRunID: 200, Conclusion: conclusion, URL: "https://github.com/acme/widgets/runs/200", ObservedAt: "2026-12-01T09:56:00Z"}
	st.Checks["lint"] = check
	written, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	putRaw(t, s, key, written)
}

// frozenStrip rewrites key's record in the shape the frozen 843acbaa writer stores it, as the
// replay's frozenMainState builds it: every field 843acbaa's State knows (each check's app_id and
// merge_window, the claim and settled_hash among them) kept, each check's concluded and ext dropped,
// schema 1. It is a conditional write at the revision it read, and answers the revision written.
func frozenStrip(t *testing.T, s *Store, key string) uint64 {
	t.Helper()
	kv := s.watcher.KV().WatchHandle()
	entry, err := kv.Get(testnats.Context(t), key)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(entry.Value(), &wire); err != nil {
		t.Fatal(err)
	}
	var checks map[string]map[string]json.RawMessage
	if err := json.Unmarshal(wire["checks"], &checks); err != nil {
		t.Fatal(err)
	}
	for _, check := range checks {
		delete(check, "concluded")
	}
	if wire["checks"], err = json.Marshal(checks); err != nil {
		t.Fatal(err)
	}
	delete(wire, "ext")
	wire["schema"] = json.RawMessage("1")
	raw, err := json.Marshal(wire)
	if err != nil {
		t.Fatal(err)
	}
	revision, err := kv.Update(testnats.Context(t), key, raw, entry.Revision())
	if err != nil {
		t.Fatalf("the frozen 843acbaa rewrite: %v", err)
	}
	cachedAt(t, s, key, revision)
	return revision
}

// A record the frozen 843acbaa writer rewrote after it settled has no concluded run. With live
// evidence, this build's next write regains it: where the regained snapshot is the one the record
// settled at (SettledHash, kept with verify on), that write only restores what the older writer
// dropped, moves no generation and re-arms nothing; where evidence moved the concluded run, through
// a write or a bare read answer, the regain re-arms at exactly g+1 and settles as main's capture of
// the same runs does.
func TestARegainedConcludedRunRestoresOnlyAtTheSettledSnapshot(t *testing.T) {
	passed, skipped := concludedObservation(t, 100, "completed", "success"), concludedObservation(t, 300, "completed", "skipped")
	head := contracts.CIHead{Owner: mainBuildHead.owner, Repo: mainBuildHead.repo, Number: mainBuildHead.number, SHA: mainBuildHead.sha}
	settled := func(t *testing.T, beforeStrip ...contracts.CIObservation) (*Store, State) {
		t.Helper()
		r := newBridgeRig(t)
		s := r.verifyingStore(t)
		recordAll(t, s, passed, skipped)
		z, pub := testSummarizer(s, 0), &recPub{}
		_, _, revision := storedRaw(t, s, keyOf(skipped))
		cachedAt(t, s, keyOf(skipped), revision)
		z.pass(t.Context(), pub, logging.New("test"), r.fake.Now().UnixMilli())
		wait, ok := z.waitOf(keyOf(skipped))
		if !ok || wait.requested == 0 {
			t.Fatal("the verify claim asked no request")
		}
		if _, err := r.writer.MarkVerified(t.Context(), head, wait.requested, streamOf(t, r.writer)); err != nil {
			t.Fatal(err)
		}
		_, _, revision = storedRaw(t, s, keyOf(skipped))
		cachedAt(t, s, keyOf(skipped), revision)
		z.pass(t.Context(), pub, logging.New("test"), r.fake.Now().UnixMilli())
		st := getState(t, s, head.Owner, head.Repo, head.Number, head.SHA)
		if pub.count() != 1 || !st.SettledEmitted || st.SettledHash != st.Hash() || st.Checks["lint"].Concluded.CheckRunID != 100 {
			t.Fatalf("the verified settlement did not settle with its concluded run: %d published, %+v", pub.count(), st)
		}
		if len(beforeStrip) > 0 {
			g := &guardRig{bridgeRig: r}
			h := evidenceHeadOf(skipped)
			g.answer(t, h, boundaryOf(t, g.writer, h), beforeStrip...)
		}
		frozenStrip(t, s, keyOf(skipped))
		return s, st
	}
	regain := func(t *testing.T, s *Store, before State, o contracts.CIObservation, wantRun uint64, rearmed bool, main string) {
		t.Helper()
		recordAll(t, s, o)
		after := getState(t, s, head.Owner, head.Repo, head.Number, head.SHA)
		if got := after.Checks["lint"].Concluded; got.CheckRunID != checkRunID(wantRun) || after.Schema != 2 || after.Ext == nil {
			t.Fatalf("the write regained concluded run %d, schema %d, ext %+v; want run %d, schema 2 and ext", got.CheckRunID, after.Schema, after.Ext, wantRun)
		}
		want := before.Generation
		if rearmed {
			want++
		}
		if after.Generation != want || after.SettledEmitted == rearmed || (after.SettledHash == before.SettledHash) == rearmed {
			t.Fatalf("the regain left generation %d settled %t hash %q; want generation %d, re-armed %t (before: %d %q)",
				after.Generation, after.SettledEmitted, after.SettledHash, want, rearmed, before.Generation, before.SettledHash)
		}
		assertChecksOfMain(t, "the regained record", after, mainConcludedRecords(t, main)[0], true)
	}
	t.Run("a regain at the settled snapshot", func(t *testing.T) {
		s, before := settled(t)
		regain(t, s, before, skipped, 100, false, "concluded-read-100s-300k")
	})
	t.Run("a lower failure arriving after the rewrite", func(t *testing.T) {
		s, before := settled(t)
		regain(t, s, before, concludedObservation(t, 200, "completed", "failure"), 200, true, "concluded-read-100s-200f-300k")
	})
	t.Run("a bare read answer before the rewrite", func(t *testing.T) {
		s, before := settled(t, passed, concludedObservation(t, 250, "completed", "failure"), skipped)
		regain(t, s, before, skipped, 250, true, "concluded-read-100s-250f-300k")
	})
}
