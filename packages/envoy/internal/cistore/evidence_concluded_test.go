package cistore

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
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

// frozenStrip rewrites key's record in the shape the frozen 843acbaa writer stores it (frozenWrite)
// and waits for s's copy to hold it, and answers the revision written.
func frozenStrip(t *testing.T, s *Store, key string) uint64 {
	t.Helper()
	revision := frozenWrite(t, s, key, nil)
	cachedAt(t, s, key, revision)
	return revision
}

// frozenWrite rewrites key's record in the shape the frozen 843acbaa writer stores it, as the
// replay's frozenMainState builds it: every field 843acbaa's State knows (each check's app_id and
// merge_window, the claim, settled_hash and the verify fields among them) kept, each check's
// concluded and ext dropped, schema 1, and then edit, where set, changes the record as that writer's
// own write would. It is a conditional write at the revision it read, waits for no copy, and
// answers the revision written.
func frozenWrite(t *testing.T, s *Store, key string, edit func(wire map[string]json.RawMessage, checks map[string]map[string]json.RawMessage)) uint64 {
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
	delete(wire, "ext")
	wire["schema"] = json.RawMessage("1")
	if edit != nil {
		edit(wire, checks)
	}
	if wire["checks"], err = json.Marshal(checks); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(wire)
	if err != nil {
		t.Fatal(err)
	}
	revision, err := kv.Update(testnats.Context(t), key, raw, entry.Revision())
	if err != nil {
		t.Fatalf("the frozen 843acbaa rewrite: %v", err)
	}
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

// The 843acbaa-shape row through summarizer.pass: an older writer's write under this build's
// claim drops values that writer does not know (Concluded, schema 2 and Ext). Where restoring only
// those values from live evidence returns the record to the claim's snapshot, the one store-owned
// repair keeps the claim at its generation on every path that would otherwise refuse it; any other
// difference keeps the refusal and the existing re-arm, at the exact generation R6 gives.
func TestADroppedValueRepairKeepsTheStandingClaim(t *testing.T) {
	passed, failed := concludedObservation(t, 100, "completed", "success"), concludedObservation(t, 200, "completed", "failure")
	skipped := concludedObservation(t, 300, "completed", "skipped")
	const captured = "concluded-read-100s-200f-300k.envelope.json"
	other := concludedObservationOf(t, sharedAppA, 200, "completed", "success")
	own := concludedObservation(t, 300, "completed", "success")

	t.Run("an older Dispatch's answer under the claim", func(t *testing.T) {
		c := newClaimRig(t, true, passed, failed, skipped)
		claimed, wait := c.claimed(t)
		c.olderAnswer(t, wait.requested)
		stripped := c.record(t)
		if stripped.Checks["lint"].Concluded != (ConcludedRun{}) || stripped.Ext != nil || stripped.Schema != recordSchema ||
			!reflect.DeepEqual(stripped.Claim, claimed.Claim) || stripped.Generation != claimed.Generation {
			t.Fatalf("the older answer left %+v, want no concluded run, no Ext, schema 1 and the claim", stripped)
		}
		c.pass(t)
		c.settledAt(t, claimed, captured)
	})

	t.Run("(1a) a copy still holding the stripped row after the repair", func(t *testing.T) {
		c := newClaimRig(t, true, passed, failed, skipped)
		claimed, wait := c.claimed(t)
		c.olderAnswer(t, wait.requested)
		stripped := c.record(t)
		if _, _, repaired, err := c.s.repairDropped(c.key); err != nil || !repaired {
			t.Fatalf("the repair of the stripped record: repaired %t, %v", repaired, err)
		}
		plantRow(t, c.s, c.key, stripped)
		c.z.pass(t.Context(), c.pub, logging.New("test"), c.fake.Now().UnixMilli())
		c.settledAt(t, claimed, captured)
	})

	t.Run("(1b) a second listener takes the claim over from its stripped row", func(t *testing.T) {
		c := newClaimRig(t, true, passed, failed, skipped)
		claimed, wait := c.claimed(t)
		c.olderAnswer(t, wait.requested)
		c.fake.Advance(claimWindow(claimed.Claim, 0) + time.Second)
		s2, z2 := c.peer(t, true)
		c.passOf(t, s2, z2)
		taken := c.record(t)
		if taken.Claim == nil || taken.Claim.ID != claimed.Claim.ID || taken.Generation != claimed.Generation || taken.Claim.ClaimedAt <= claimed.Claim.ClaimedAt {
			t.Fatalf("the second listener did not take the claim over at generation %d: %+v", claimed.Generation, taken.Claim)
		}
		if adopted, ok := z2.waitOf(c.key); !ok || adopted.requested != wait.requested {
			t.Fatalf("the takeover did not adopt request %d: %+v", wait.requested, adopted)
		}
		c.pass(t)
		if c.pub.count() != 0 || !reflect.DeepEqual(c.record(t).Claim, taken.Claim) {
			t.Fatalf("the first holder's old wait published %d or changed the claim to %+v", c.pub.count(), c.record(t).Claim)
		}
		if _, ok := c.z.waitOf(c.key); ok {
			t.Fatal("the first holder kept its old wait")
		}
		c.passOf(t, s2, z2)
		c.settledAt(t, claimed, captured)
	})

	t.Run("(1e) a second listener renews a claim taken with verify off from its stripped row", func(t *testing.T) {
		c := newClaimRig(t, false, passed, failed, skipped)
		claimed := c.claimOnly(t)
		frozenStrip(t, c.s, c.key)
		c.fake.Advance(claimWindow(claimed.Claim, 0) + time.Second)
		s2, z2 := c.peer(t, false)
		c.passOf(t, s2, z2)
		c.settledAt(t, claimed, captured)
	})

	t.Run("(1c) a strip after the copy's check and before publish's first claim check", func(t *testing.T) {
		c := newClaimRig(t, true, passed, failed, skipped)
		claimed, wait := c.claimed(t)
		c.answer(t, wait.requested)
		answered := c.record(t)
		frozenStrip(t, c.s, c.key)
		plantRow(t, c.s, c.key, answered)
		c.z.pass(t.Context(), c.pub, logging.New("test"), c.fake.Now().UnixMilli())
		c.settledAt(t, claimed, captured)
	})

	// The record another listener repairs is the record the authorization point judges again: a
	// repair that finds nothing left to write still answers the record the leader holds.
	t.Run("(1c) another listener repairs before publish's own repair", func(t *testing.T) {
		c := newClaimRig(t, true, passed, failed, skipped)
		claimed, wait := c.claimed(t)
		c.answer(t, wait.requested)
		answered := c.record(t)
		frozenStrip(t, c.s, c.key)
		plantRow(t, c.s, c.key, answered)
		other, _ := c.peer(t, true)
		repaired := c.repairFirst(t, c.s, other)
		c.z.pass(t.Context(), c.pub, logging.New("test"), c.fake.Now().UnixMilli())
		if !*repaired {
			t.Fatal("no repair of the publishing store ran: the row did not test its schedule")
		}
		c.settledAt(t, claimed, captured)
	})

	t.Run("(1d) a named equal observation before the loop", func(t *testing.T) {
		c := newClaimRig(t, true, passed, failed, skipped)
		claimed, wait := c.claimed(t)
		c.olderAnswer(t, wait.requested)
		observeEvidence(t, c.s, skipped)
		regained := c.record(t)
		if regained.Checks["lint"].Concluded.CheckRunID != 200 || regained.Generation != claimed.Generation ||
			!reflect.DeepEqual(regained.Claim, claimed.Claim) || regained.Hash() != claimed.Claim.Hash || regained.Schema != derivedSchema {
			t.Fatalf("the projection write did not restore the concluded run under the claim at generation %d: %+v", claimed.Generation, regained)
		}
		c.pass(t)
		c.settledAt(t, claimed, captured)
	})

	for _, tc := range []struct {
		name string
		runs []contracts.CIObservation
		file string
	}{{"dropping the concluded run", []contracts.CIObservation{passed, failed, skipped}, captured}, {"dropping Ext on a shared-name head", []contracts.CIObservation{other, own}, ""}} {
		t.Run("(1f) a strip between publish's last claim check and its mark, "+tc.name, func(t *testing.T) {
			c := newClaimRig(t, true, tc.runs...)
			claimed, wait := c.claimed(t)
			c.answer(t, wait.requested)
			c.pub.beforePublish = func() {
				c.pub.beforePublish = nil
				frozenWrite(t, c.s, c.key, nil)
			}
			c.pass(t)
			c.settledAt(t, claimed, tc.file)
			c.fake.Advance(time.Minute)
			c.pass(t)
			if c.pub.count() != 1 {
				t.Fatalf("the settled record published again: %d settlements", c.pub.count())
			}
		})
	}

	t.Run("(1g) a strip before the renewal's compare-and-swap, verify off", func(t *testing.T) {
		c := newClaimRig(t, false, passed, failed, skipped)
		claimed := c.claimOnly(t)
		c.fake.Advance(claimWindow(claimed.Claim, 0) + time.Second)
		s2, z2 := c.peer(t, false)
		stripped := c.stripAtFirstSwap(t, s2)
		c.passOf(t, s2, z2)
		if !*stripped {
			t.Fatal("no compare-and-swap of the renewing store ran: the row did not test its schedule")
		}
		c.settledAt(t, claimed, captured)
	})

	t.Run("(1g) another listener repairs before the refused renewal's own repair", func(t *testing.T) {
		c := newClaimRig(t, false, passed, failed, skipped)
		claimed := c.claimOnly(t)
		c.fake.Advance(claimWindow(claimed.Claim, 0) + time.Second)
		s2, z2 := c.peer(t, false)
		stripped := c.stripAtFirstSwap(t, s2)
		repaired := c.repairFirst(t, s2, c.s)
		c.passOf(t, s2, z2)
		if !*stripped || !*repaired {
			t.Fatalf("the schedule did not run: stripped %t, repaired by the other listener %t", *stripped, *repaired)
		}
		if c.pub.count() == 0 {
			// A pass that reclaimed publishes on the next: the settlement's generation shows it.
			c.passOf(t, s2, z2)
		}
		c.settledAt(t, claimed, captured)
	})

	t.Run("(1g) a strip before a verify-on renewal of a claim taken with verify off", func(t *testing.T) {
		c := newClaimRig(t, false, passed, failed, skipped)
		claimed := c.claimOnly(t)
		c.fake.Advance(claimWindow(claimed.Claim, 0) + time.Second)
		s2, z2 := c.peer(t, true)
		stripped := c.stripAtFirstSwap(t, s2)
		c.passOf(t, s2, z2)
		renewed := c.record(t)
		wait, ok := z2.waitOf(c.key)
		if !*stripped || renewed.Claim == nil || !renewed.Claim.Verify || !renewed.publishingMarked() || renewed.Generation != claimed.Generation || !ok || wait.requested == 0 {
			t.Fatalf("the verify-on renewal did not mark and ask at generation %d (stripped %t): %+v", claimed.Generation, *stripped, renewed)
		}
		c.answer(t, wait.requested)
		c.passOf(t, s2, z2)
		c.settledAt(t, claimed, captured)
	})

	t.Run("(1h) a bare answer moves the concluded run before the strip", func(t *testing.T) {
		c := newClaimRig(t, true, passed, failed, skipped)
		claimed, wait := c.claimed(t)
		later := concludedObservation(t, 250, "completed", "failure")
		c.bareAnswer(t, passed, failed, later, skipped)
		c.olderAnswer(t, wait.requested)
		c.pass(t)
		if c.pub.count() != 0 {
			t.Fatal("the claim published over a snapshot evidence moved")
		}
		observeEvidence(t, c.s, skipped)
		rearmed := c.record(t)
		if rearmed.Generation != claimed.Generation+1 || rearmed.Claim == nil || rearmed.Claim.Generation != claimed.Generation ||
			rearmed.Checks["lint"].Concluded.CheckRunID != 250 {
			t.Fatalf("the regain did not re-arm under the held claim at %d: %+v", claimed.Generation+1, rearmed)
		}
		c.settleAgainAt(t, claimed.Generation+2, "concluded-read-100s-200f-250f-300k.envelope.json")
	})

	t.Run("(1i) an older answer drops Ext on a shared-name head", func(t *testing.T) {
		c := newClaimRig(t, true, other, own)
		claimed, wait := c.claimed(t)
		c.olderAnswer(t, wait.requested)
		if stripped := c.record(t); stripped.Hash() == claimed.Claim.Hash {
			t.Fatal("dropping Ext left the snapshot unchanged: the row would not test the repair")
		}
		c.pass(t)
		c.settledAt(t, claimed, "")
	})

	t.Run("(1j) the other App's run moves before the drop", func(t *testing.T) {
		c := newClaimRig(t, true, other, own)
		claimed, wait := c.claimed(t)
		c.bareAnswer(t, concludedObservationOf(t, sharedAppA, 250, "completed", "success"), own)
		c.olderAnswer(t, wait.requested)
		c.pass(t)
		c.settleAgainAt(t, claimed.Generation+1, "")
	})

	t.Run("(1j) the older writer's write changes a check's status", func(t *testing.T) {
		c := newClaimRig(t, true, other, own)
		claimed, wait := c.claimed(t)
		requested, stream := strconv.FormatUint(wait.requested, 10), strconv.FormatInt(streamOf(t, c.writer), 10)
		revision := frozenWrite(t, c.s, c.key, func(wire map[string]json.RawMessage, checks map[string]map[string]json.RawMessage) {
			wire["verified_rev"], wire["verified_stream"] = json.RawMessage(requested), json.RawMessage(stream)
			checks["lint"]["status"], checks["lint"]["conclusion"] = json.RawMessage(`"queued"`), json.RawMessage(`""`)
		})
		cachedAt(t, c.s, c.key, revision)
		c.pass(t)
		if c.pub.count() != 0 {
			t.Fatal("the claim published over a status the older writer changed")
		}
		observeEvidence(t, c.s, own)
		if rearmed := c.record(t); rearmed.Generation != claimed.Generation+1 || rearmed.Claim == nil || rearmed.Claim.Generation != claimed.Generation {
			t.Fatalf("the write after the status change did not re-arm under the held claim at %d: %+v", claimed.Generation+1, rearmed)
		}
		c.settleAgainAt(t, claimed.Generation+2, "")
	})

	t.Run("(1k) an answer that drops Ext over a run evidence holds unresolved", func(t *testing.T) {
		ran := concludedObservation(t, 100, "completed", "success")
		r := newBridgeRig(t)
		head := evidenceHeadOf(ran)
		before := boundaryOf(t, r.writer, head)
		s := r.verifyingStore(t)
		recordAll(t, s, ran)
		c := &claimRig{bridgeRig: r, s: s, z: testSummarizer(s, 0), pub: &recPub{}, key: keyOf(ran)}
		claimed, wait := c.claimed(t)
		late := ran
		late.Conclusion = "failure"
		// A read that began before run 100's first observation proves nothing of it: its other
		// conclusion leaves the run unresolved.
		(&guardRig{bridgeRig: r}).answer(t, head, before, late)
		if !runIn(t, evidenceOf(t, c.s, ran), ran).Unresolved {
			t.Fatal("the bare answer left run 100 resolved")
		}
		c.olderAnswer(t, wait.requested)
		if stripped := c.record(t); stripped.Hash() != claimed.Claim.Hash {
			t.Fatal("the drop moved the snapshot: the row would not test projection agreement")
		}
		c.pass(t)
		held := c.record(t)
		if c.pub.count() != 0 || held.Generation != claimed.Generation+1 || held.Claim == nil || held.Claim.Generation != claimed.Generation ||
			held.Checks["lint"].Status != "in_progress" || held.Ext == nil || !slices.Contains(held.Ext.UnresolvedRuns, checkRunID(100)) {
			t.Fatalf("the drop did not re-arm to %d under the held claim with run 100 unresolved: %d published, %+v", claimed.Generation+1, c.pub.count(), held)
		}
		c.fake.Advance(claimWindow(claimed.Claim, 0) + time.Second)
		c.pass(t)
		if st := c.record(t); c.pub.count() != 0 || st.Generation != claimed.Generation+1 {
			t.Fatalf("a pass over the record that is not ready reclaimed or published: generation %d, %d published", st.Generation, c.pub.count())
		}
		c.bareAnswer(t, late)
		observeEvidence(t, c.s, late)
		if st := c.record(t); st.Generation != claimed.Generation+2 || st.Checks["lint"].Conclusion != "failure" {
			t.Fatalf("the named completion after the covering read is %+v, want generation %d failed", st, claimed.Generation+2)
		}
		c.settleAgainAt(t, claimed.Generation+3, "")
		if got := onlySettlement(t, settlementsOf(t, c.pub.all()), "the failure"); !slices.Contains(got.Failed.Checks, "lint") {
			t.Fatalf("the settlement at %d did not fail lint: %+v", claimed.Generation+3, got)
		}
	})
}

// claimRig is one listener store of a bridge rig's buckets, verify on or off, with its summary loop
// and publisher, over the record of the head its runs were recorded for.
type claimRig struct {
	*bridgeRig
	s   *Store
	z   *summarizer
	pub *recPub
	key string
}

func newClaimRig(t *testing.T, verify bool, runs ...contracts.CIObservation) *claimRig {
	t.Helper()
	r := newBridgeRig(t)
	s := r.store
	if verify {
		s = r.verifyingStore(t)
	}
	recordAll(t, s, runs...)
	return &claimRig{bridgeRig: r, s: s, z: testSummarizer(s, 0), pub: &recPub{}, key: keyOf(runs[0])}
}

// peer is another listener's store of the rig's buckets, verify on or off, and its summary loop.
func (c *claimRig) peer(t *testing.T, verify bool) (*Store, *summarizer) {
	t.Helper()
	options := []Option{WithEvidenceBucket(c.handle), WithClock(stampsOn(t, c.fake))}
	if verify {
		options = append(options, WithVerify(true))
	}
	s := openStore(t, c.conn, options...)
	return s, testSummarizer(s, 0)
}

// passOf runs one summary pass of z over s's copy once it holds the record as stored, at the rig's
// moment.
func (c *claimRig) passOf(t *testing.T, s *Store, z *summarizer) {
	t.Helper()
	_, _, revision := storedRaw(t, s, c.key)
	cachedAt(t, s, c.key, revision)
	z.pass(t.Context(), c.pub, logging.New("test"), c.fake.Now().UnixMilli())
}

func (c *claimRig) pass(t *testing.T) {
	t.Helper()
	c.passOf(t, c.s, c.z)
}

func (c *claimRig) record(t *testing.T) State {
	t.Helper()
	return getState(t, c.s, mainBuildHead.owner, mainBuildHead.repo, mainBuildHead.number, mainBuildHead.sha)
}

func (c *claimRig) head() contracts.CIHead {
	return contracts.CIHead{Owner: mainBuildHead.owner, Repo: mainBuildHead.repo, Number: mainBuildHead.number, SHA: mainBuildHead.sha}
}

// claimed runs the pass that claims the record and asks its verify request, and answers the
// claimed record and the wait.
func (c *claimRig) claimed(t *testing.T) (State, verifyWait) {
	t.Helper()
	c.pass(t)
	st := c.record(t)
	wait, ok := c.z.waitOf(c.key)
	if st.Claim == nil || !st.Claim.Verify || !ok || wait.requested == 0 {
		t.Fatalf("the pass did not claim the record and ask: %+v, wait %+v", st.Claim, wait)
	}
	return st, wait
}

// claimOnly claims the record as a holder that dies before it publishes (ClaimSettlement alone),
// and answers the claimed record.
func (c *claimRig) claimOnly(t *testing.T) State {
	t.Helper()
	st := c.record(t)
	claimed, ok, err := c.s.ClaimSettlement(c.key, st.Hash(), st.Generation, c.fake.Now().UnixMilli(), 0)
	if err != nil || !ok {
		t.Fatalf("claim: %t, %v", ok, err)
	}
	return claimed
}

// olderAnswer is an older Dispatch's MarkVerified of the verify request at requested: the record
// written in the frozen 843acbaa shape (frozenWrite) with verified_rev at requested and
// verified_stream the stream the bucket is held in now, waited for in the rig's copy.
func (c *claimRig) olderAnswer(t *testing.T, requested uint64) {
	t.Helper()
	rev, stream := strconv.FormatUint(requested, 10), strconv.FormatInt(streamOf(t, c.writer), 10)
	revision := frozenWrite(t, c.s, c.key, func(wire map[string]json.RawMessage, _ map[string]map[string]json.RawMessage) {
		wire["verified_rev"], wire["verified_stream"] = json.RawMessage(rev), json.RawMessage(stream)
	})
	cachedAt(t, c.s, c.key, revision)
}

// answer is this build's Dispatch's MarkVerified of the verify request at requested.
func (c *claimRig) answer(t *testing.T, requested uint64) {
	t.Helper()
	if _, err := c.writer.MarkVerified(t.Context(), c.head(), requested, streamOf(t, c.writer)); err != nil {
		t.Fatalf("mark verified at %d: %v", requested, err)
	}
}

// bareAnswer is Dispatch's read of the head that returned runs, at a boundary covering every
// constraint so far: it names no pull request, so it writes no record.
func (c *claimRig) bareAnswer(t *testing.T, runs ...contracts.CIObservation) {
	t.Helper()
	g := &guardRig{bridgeRig: c.bridgeRig}
	head := evidenceHeadOf(runs[0])
	g.answer(t, head, boundaryOf(t, c.writer, head), runs...)
}

// stripAtFirstSwap has s's first compare-and-swap of the rig's record find it stripped
// (frozenWrite) after its read and before its write, and answers whether the strip ran.
func (c *claimRig) stripAtFirstSwap(t *testing.T, s *Store) *bool {
	t.Helper()
	stripped := new(bool)
	s.casHook = func(key string) {
		if key == c.key {
			s.casHook = nil
			frozenWrite(t, s, key, nil)
			*stripped = true
		}
	}
	return stripped
}

// repairFirst has other, another listener's store, repair the rig's record (repairDropped) just
// before s's first repair of it reads it, and answers whether other's repair wrote.
func (c *claimRig) repairFirst(t *testing.T, s, other *Store) *bool {
	t.Helper()
	repaired := new(bool)
	s.repairHook = func(key string) {
		if key == c.key {
			s.repairHook = nil
			_, _, wrote, err := other.repairDropped(key)
			if err != nil {
				t.Errorf("the other listener's repair: %v", err)
			}
			*repaired = wrote
		}
	}
	return repaired
}

// settledAt fails t unless the rig published exactly one settlement, of claimed's generation and
// snapshot, the same as main's settlement of the same runs in testdata/main-build/<file> but for
// its generation where file is set, and the record holds it settled at that generation with no
// claim and no verify give-up.
func (c *claimRig) settledAt(t *testing.T, claimed State, file string) {
	t.Helper()
	got := onlySettlement(t, settlementsOf(t, c.pub.all()), "the row")
	if got.Generation != claimed.Generation || got.Snapshot != claimed.Claim.Hash {
		t.Fatalf("settled generation %d snapshot %s, want the claim's %d %s", got.Generation, got.Snapshot, claimed.Generation, claimed.Claim.Hash)
	}
	if file != "" {
		assertSettledAsMain(t, "the row", got, mainConcludedSettlement(t, file), false)
	}
	st := c.record(t)
	if !st.SettledEmitted || st.Generation != claimed.Generation || st.Claim != nil || st.Hash() != claimed.Claim.Hash || st.VerifyStopped != "" ||
		(claimed.Claim.Verify && st.SettledHash != claimed.Claim.Hash) {
		t.Fatalf("the record after the settlement is %+v, want it settled at %d with snapshot %s", st, claimed.Generation, claimed.Claim.Hash)
	}
}

// settleAgainAt runs the loop on past the claim's window until the record is claimed again, asked
// and answered, and fails t unless that publishes exactly one settlement, at exactly generation,
// the same as main's of testdata/main-build/<file> but for its generation where file is set.
func (c *claimRig) settleAgainAt(t *testing.T, generation uint64, file string) {
	t.Helper()
	for range 4 {
		c.fake.Advance(verifyClaimWindow + time.Second)
		c.pass(t)
		if wait, ok := c.z.waitOf(c.key); ok && wait.requested != 0 {
			c.answer(t, wait.requested)
			c.pass(t)
			break
		}
	}
	got := onlySettlement(t, settlementsOf(t, c.pub.all()), "the settlement after the refusal")
	if got.Generation != generation {
		t.Fatalf("settled at generation %d, want exactly %d", got.Generation, generation)
	}
	if file != "" {
		assertSettledAsMain(t, "the settlement after the refusal", got, mainConcludedSettlement(t, file), false)
	}
}

// plantRow puts st into s's copy as the row of the revision the bucket holds key at now, so the copy
// holds st while the bucket holds another record: a copy behind its bucket.
func plantRow(t *testing.T, s *Store, key string, st State) {
	t.Helper()
	_, _, revision := storedRaw(t, s, key)
	cachedAt(t, s, key, revision)
	_, epoch := s.watcher.Handle()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cache.Put(s.watcher, epoch, key, cachedOf(st, revision), revision) != kvwatch.Applied {
		t.Fatal("the copy refused the planted row")
	}
	s.markChangedLocked(key)
}
