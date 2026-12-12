package cistore

import (
	"reflect"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
)

// A mask is a persisted projection, never a source observation. This holds for a guarded queued
// run and for a shared name whose highest-id run is resolved but another App's run masks the name.
// A bare answer can advance evidence without changing either PR entry or its evidence_seq. The
// claim's bridge then restores the stale mask from live evidence once, as queued with no marker,
// committing no evidence version and asking no read, and writes nothing on the next claim.
func TestAMaskedProjectionNeverInventsSourceProgress(t *testing.T) {
	for _, shared := range []bool{false, true} {
		t.Run("shared name "+strconv.FormatBool(shared), func(t *testing.T) {
			g, runs := maskedQueuedHead(t, shared)
			head := evidenceHeadOf(runs[0])
			initial := evidenceOf(t, g.store, runs[0])
			assertQueuedSource(t, initial, runs)
			projected := g.record(t, runs[0])
			if shared && (projected.Checks[runs[0].CheckName].CheckRunID != 200 || !slices.Equal(markerOf(projected), []uint64{100})) {
				t.Fatalf("the name is not masked by the other App alone: %+v", projected)
			}
			// The first answer supplies metadata but cannot clear the guard. Its bridge must not
			// mistake the running placeholder for source progress.
			g.answer(t, head, initial.Guards[100].Seq-1, runs...)
			first := evidenceOf(t, g.store, runs[0])
			assertQueuedSource(t, first, runs)
			liveGuard(t, first, runs[0])
			if first.Seq <= projected.Ext.EvidenceSeq || g.record(t, runs[0]).Ext.EvidenceSeq != projected.Ext.EvidenceSeq {
				t.Fatal("the bare answer did not leave a stale masked PR projection behind")
			}
			listed := listedAsk(t, g.writer, head)
			g.answer(t, head, first.Seq, runs...)
			doneAsking(t, g.writer, head, listed)
			settled := evidenceOf(t, g.store, runs[0])
			assertQueuedSource(t, settled, runs)
			if settled.hasLiveGuard() || settled.holdsForRead() || !settled.Complete || settled.AskReason != "" {
				t.Fatalf("the qualifying queued answer did not discharge the hold: %+v", settled)
			}
			assertEvidenceAsk(t, g.store, runs[0], false)
			if rewritten, err := g.store.bridgeBeforeClaim(keyOf(runs[0])); err != nil || !rewritten {
				t.Fatalf("the claim's bridge did not restore the stale masked projection after the bare answer: %t, %v", rewritten, err)
			}
			restored := g.record(t, runs[0])
			entries := []Check{restored.Checks[runs[0].CheckName]}
			if restored.Ext != nil {
				entries = append(entries, restored.Ext.OtherRuns...)
			}
			for _, entry := range entries {
				if entry.Status != "queued" || entry.Conclusion != "" {
					t.Fatalf("the restored record projects %+v, want each run queued as the evidence holds it", restored)
				}
			}
			if markerOf(restored) != nil {
				t.Fatalf("the restored record keeps the stale marker %v", markerOf(restored))
			}
			if after := evidenceOf(t, g.store, runs[0]); after.Seq != settled.Seq || after.Ledger.Changes != settled.Ledger.Changes {
				t.Fatalf("restoring the projection committed evidence %d over %d", after.Seq, settled.Seq)
			}
			if rewritten, err := g.store.bridgeBeforeClaim(keyOf(runs[0])); err != nil || rewritten {
				t.Fatalf("the claim's bridge wrote the restored record again: %t, %v", rewritten, err)
			}
			assertQueuedSource(t, evidenceOf(t, g.store, runs[0]), runs)
			assertEvidenceAsk(t, g.store, runs[0], false)
		})
	}
}

// After expiry the only surviving state may be a lossy running placeholder. Its bridge keeps a
// held queued lower bound without invented times, never exposes it in a revision, and independently
// restamps the marker's guard. A pre-expiry queued answer cannot discharge that guard; a qualifying
// whole or partial queued answer supplies the real source fields and clears it.
func TestAnExpiredMaskedProjectionWaitsForAQualifyingQueuedAnswer(t *testing.T) {
	for _, shared := range []bool{false, true} {
		for _, partial := range []bool{false, true} {
			t.Run("shared "+strconv.FormatBool(shared)+" partial "+strconv.FormatBool(partial), func(t *testing.T) {
				g, runs := maskedQueuedHead(t, shared)
				head := evidenceHeadOf(runs[0])
				boundary := evidenceOf(t, g.store, runs[0]).Seq
				g.discharge(t, runs[0])
				g.expire(t, expiryPaths[1], runs[0])
				if rewritten, err := g.store.bridgeBeforeClaim(keyOf(runs[0])); err != nil || !rewritten {
					t.Fatalf("recovering the masked record answered %t, %v", rewritten, err)
				}
				restored := evidenceOf(t, g.store, runs[0])
				guard := liveGuard(t, restored, runs[0])
				if guard.Seq != restored.LowestSeq || guard.Seq <= boundary {
					t.Fatalf("the marker was not restamped at S1 above the old boundary: %+v", guard)
				}
				assertQueuedSource(t, restored, runs)
				for _, o := range runs {
					run := runIn(t, restored, o)
					if !run.Held || !run.StartedAt.IsZero() || !run.CompletedAt.IsZero() {
						t.Fatalf("the placeholder invented source state or time: %+v", run)
					}
				}
				if len(restored.revisionRecord().CheckRuns) != 0 || restored.settled() {
					t.Fatal("a revision exposes the held lower bound as actual GitHub state")
				}
				g.answer(t, head, boundary, runs...)
				old := evidenceOf(t, g.store, runs[0])
				assertQueuedSource(t, old, runs)
				if again := liveGuard(t, old, runs[0]); again != guard {
					t.Fatalf("the pre-expiry answer changed the new guard: %+v", again)
				}
				assertEvidenceAsk(t, g.store, runs[0], true)
				listed := listedAsk(t, g.writer, head)
				if partial {
					g.partial(t, head, old.Seq, runs...)
				} else {
					g.answer(t, head, old.Seq, runs...)
				}
				doneAsking(t, g.writer, head, listed)
				read := evidenceOf(t, g.store, runs[0])
				assertQueuedSource(t, read, runs)
				if read.hasLiveGuard() || read.holdsForRead() || read.AskReason != "" || read.Complete == partial {
					t.Fatalf("the qualifying queued answer did not recover the head: %+v", read)
				}
				for _, o := range runs {
					actual := runIn(t, read, o)
					if actual.AppSlug != o.AppSlug || actual.CheckSuiteID != evidenceNumber(o.CheckSuiteID) || actual.StartedAt != parseEvidenceTime(o.StartedAt) {
						t.Fatalf("the queued read did not supply source metadata: %+v", actual)
					}
				}
				assertEvidenceAsk(t, g.store, runs[0], false)
			})
		}
	}
}

func maskedQueuedHead(t *testing.T, shared bool) (*guardRig, []contracts.CIObservation) {
	t.Helper()
	g := newGuardRig(t)
	low := sharedRun(t, sharedAppA, 100, "")
	low.Status, low.Conclusion, low.CompletedAt, low.ObservedAt = "queued", "", "", low.StartedAt
	g.legacyWrite(t, low)
	observeEvidence(t, g.store, low)
	runs := []contracts.CIObservation{low}
	if shared {
		high := low
		high.CheckRunID, high.AppID, high.AppSlug = 200, sharedAppB[0], sharedAppB[1]
		observeEvidence(t, g.store, high)
		runs = append(runs, high)
	}
	g.assertMasked(t, low, low.CheckName, 100)
	return g, runs
}

func assertQueuedSource(t *testing.T, value evidenceValue, observations []contracts.CIObservation) {
	t.Helper()
	for _, o := range observations {
		if run := runIn(t, value, o); run.Status != cievidence.RunQueued || run.Conclusion != "" {
			t.Fatalf("a running placeholder became source progress: %+v", run)
		}
	}
}

// A legacy entry in progress with no conclusion is a display, not a source observation: once a
// record holds no Ext, the build before's entry of a real in-progress observation cannot be told
// from this build's projection of an unresolved or guarded run. Against a run the series knows
// queued it moves nothing and commits no evidence version, and the claim's bridge derives queued
// back into the pull request's record. The build before's genuine source facts still order by
// CompareRun: its completed entry of the run advances it, held, at one version, keeping the run's
// metadata and its whole queued state as its last full row; and its entry of a status before the
// start of a run the series lacks is taken, held, at that status and time, as no display's lower
// bound.
func TestALegacyProgressEntryIsADisplayAndALegacyCompletionStillAdvancesAQueuedRun(t *testing.T) {
	g := newGuardRig(t)
	queued := capturedRunAt(t, "queued")
	observeEvidence(t, g.store, queued)
	before := evidenceOf(t, g.store, queued)
	g.legacyWrite(t, capturedRunAt(t, "in_progress"))
	if rewritten, err := g.store.bridgeBeforeClaim(keyOf(queued)); err != nil || !rewritten {
		t.Fatalf("the claim's bridge did not restore the legacy record: %t, %v", rewritten, err)
	}
	value := evidenceOf(t, g.store, queued)
	if run := runIn(t, value, queued); value.Seq != before.Seq || value.Ledger.Changes != before.Ledger.Changes || !reflect.DeepEqual(run, runIn(t, before, queued)) || len(value.LowerBounds) != 0 {
		t.Fatalf("the legacy progress entry changed the known queued run or committed: %+v at %d (was %d)", run, value.Seq, before.Seq)
	}
	if check := g.record(t, queued).Checks[queued.CheckName]; check.Status != "queued" || check.Conclusion != "" {
		t.Fatalf("the claim's bridge left the legacy entry %+v, want queued derived back from the evidence", check)
	}
	if value.hasLiveGuard() {
		t.Fatal("active evidence incorrectly seeded an Option X guard")
	}

	g.legacyWrite(t, capturedRunAt(t, "completed"))
	if rewritten, err := g.store.bridgeBeforeClaim(keyOf(queued)); err != nil || !rewritten {
		t.Fatalf("the legacy completion was not bridged: %t, %v", rewritten, err)
	}
	advanced := evidenceOf(t, g.store, queued)
	run := runIn(t, advanced, queued)
	if run.Status != cievidence.RunCompleted || run.Conclusion != cievidence.ConclusionSuccess || !run.Held || run.AppSlug != queued.AppSlug ||
		run.CheckSuiteID != evidenceNumber(queued.CheckSuiteID) || advanced.Ledger.Changes != value.Ledger.Changes+1 {
		t.Fatalf("the legacy completion did not advance the run at one version, keeping its metadata: %+v, changes %d after %d", run, advanced.Ledger.Changes, value.Ledger.Changes)
	}
	if full, ok := advanced.LastFull[run.ID]; !ok || !reflect.DeepEqual(full, runIn(t, before, queued)) {
		t.Fatalf("the sparse completion kept %+v as the run's last full row, want its whole queued state", advanced.LastFull)
	}

	waiting := capturedRunAt(t, "waiting")
	waiting.CheckRunID, waiting.CheckName = queued.CheckRunID+1, "deploy"
	g.legacyWrite(t, waiting)
	if rewritten, err := g.store.bridgeBeforeClaim(keyOf(queued)); err != nil || !rewritten {
		t.Fatalf("the legacy pre-start entry was not bridged: %t, %v", rewritten, err)
	}
	imported := evidenceOf(t, g.store, queued)
	pre := runIn(t, imported, waiting)
	if _, bound := imported.LowerBounds[pre.ID]; pre.Status != cievidence.RunWaiting || !pre.Held || pre.StartedAt.IsZero() || bound ||
		imported.Ledger.Changes != advanced.Ledger.Changes+1 {
		t.Fatalf("the legacy pre-start entry was not taken as its own source fact at one version: %+v (a lower bound %t), changes %d after %d",
			pre, bound, imported.Ledger.Changes, advanced.Ledger.Changes)
	}
}

// A delayed record from a prior series can introduce its marker after the current series has
// already observed that run without proof. Recognising its mask must preserve source state but
// still seed a new guard and ask a read. A covered guard then makes the delayed marker inert: the
// claim's bridge restores the record from the evidence once, with no evidence version, and then
// writes nothing.
func TestALateMarkerSeedsOnlyWhenTheCurrentSeriesLacksProof(t *testing.T) {
	g := newGuardRig(t)
	failed, late := failedAndLate(t)
	g.unresolvedAfterPublishedFailure(t, failed, late)
	raw, _, _ := storedRaw(t, g.store, keyOf(failed))
	g.expire(t, expiryPaths[1], failed)
	if err := g.store.kv().WatchHandle().Purge(t.Context(), keyOf(failed)); err != nil {
		t.Fatal(err)
	}
	bare := failed
	bare.Number = ""
	observeEvidence(t, g.store, bare)
	current := evidenceOf(t, g.store, failed)
	g.unreadable(t, evidenceHeadOf(failed), current.Seq)
	g.discharge(t, failed)
	before := evidenceOf(t, g.store, failed)
	putRaw(t, g.store, keyOf(failed), raw)
	if rewritten, err := g.store.bridgeBeforeClaim(keyOf(failed)); err != nil || !rewritten {
		t.Fatalf("the late marker did not seed a guard: %t, %v", rewritten, err)
	}
	guarded := evidenceOf(t, g.store, failed)
	if guard := liveGuard(t, guarded, failed); guard.Seq != guarded.Seq || guard.Seq <= before.Seq {
		t.Fatalf("the late marker did not seed at its own bridge version: %+v", guard)
	}
	assertEvidenceAsk(t, g.store, failed, true)
	if run := runIn(t, guarded, failed); run.Status != cievidence.RunCompleted || run.Conclusion != cievidence.ConclusionFailure {
		t.Fatalf("the late mask replaced the real source state: %+v", run)
	}
	g.answer(t, evidenceHeadOf(failed), guarded.Seq, failed)
	g.discharge(t, failed)
	answered := evidenceOf(t, g.store, failed)
	if rewritten, err := g.store.bridgeBeforeClaim(keyOf(failed)); err != nil || !rewritten {
		t.Fatalf("the claim's bridge did not restore the covered marker's projection: %t, %v", rewritten, err)
	}
	if rewritten, err := g.store.bridgeBeforeClaim(keyOf(failed)); err != nil || rewritten {
		t.Fatalf("the covered marker was not inert: %t, %v", rewritten, err)
	}
	if after := evidenceOf(t, g.store, failed); after.Seq != answered.Seq || after.hasLiveGuard() {
		t.Fatalf("the covered marker committed again or rearmed: %+v", after.Guards)
	}
	if st := g.record(t, failed); markerOf(st) != nil || st.Checks[failed.CheckName].Conclusion != "failure" {
		t.Fatalf("the restored record keeps the marker %v or projects %+v, want the read's failure", markerOf(st), st.Checks[failed.CheckName])
	}
	assertEvidenceAsk(t, g.store, failed, false)
}
