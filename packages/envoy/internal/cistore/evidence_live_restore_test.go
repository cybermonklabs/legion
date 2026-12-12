package cistore

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A read answer that names no pull request writes no record, so a record this build derived can lag
// the live evidence: before this build claims or publishes it, the bridge restores it from that
// evidence on the one path legacy records take (bridgeRead, restores), so no settlement passes a
// name while live evidence holds a failure of it, at the exact generation the snapshot policy gives,
// g being the record's generation before the restoring write, with sealRecord unchanged:
//
//   - a bare answer adds App A's failure beside App B's pass the record names: the claim's bridge
//     restores other_runs at g+1 and publishes nothing, the next pass publishes the name failed at
//     g+1, and a further pass changes nothing;
//   - a bare answer reveals a newer failing run of App B itself: the same, naming that run;
//   - a claim held on the passing record at g before the bare answer, with verify off and with
//     ENVOY_CI_VERIFY on (its verify request answered): the publish's bridge restores the record,
//     whose other_runs re-arm it to g+1 under the held claim (diffExt, rearm), and refuses the
//     claim, which stays; the next pass reclaims it at g+2, and the settlement after it (with verify
//     on, on its own answered request) is the name failed at g+2;
//   - a claim held at g on a record the build before then wrote again with no Ext and the same
//     generation (its MarkVerified, as main's State stores it), while a bare answer adds App A's
//     failure: the publish's bridge restores Ext only, which moves the snapshot and no generation,
//     and refuses the claim; within the claim's window no pass reclaims or publishes, and past it
//     the reclaim settles the name failed at g+1;
//   - a record whose Ext holds a publishing mark alone reads as the build before's (derivedExt) and
//     is restored as one;
//   - a legacy record whose groups the evidence gives again is restored with no generation of its
//     own, and the next pass publishes it at g;
//   - a derived record behind the evidence in its EvidenceSeq alone defers no claim;
//   - a write of the build before landing between the claim's read of the record and the
//     restoration's write is not written over: the restoration bridges its run and keeps it.
func TestALiveReadAnswerCannotHideAnotherAppsFailureAtClaimOrPublish(t *testing.T) {
	t.Run("a bare answer adds another App's failure to a derived record", func(t *testing.T) {
		s := newSharedNameSchedule(t)
		observeEvidence(t, s.r.store, s.passed)
		derived := s.record(t, "the derived record")
		_, _, revision := storedRaw(t, s.r.store, s.key)
		s.bareAnswer(t, s.failed, s.passed)
		s.staleDerived(t, revision)
		restored := s.restoredAt(t, s.settleOnce(t), derived.Generation+1)
		if len(restored.Ext.OtherRuns) != 1 || uint64(restored.Ext.OtherRuns[0].CheckRunID) != s.failed.CheckRunID || restored.Ext.OtherRuns[0].Conclusion != "failure" {
			t.Fatalf("the restored record keeps %+v beside the name, want App A's failure", restored.Ext.OtherRuns)
		}
		s.failedAt(t, s.settleOnce(t), derived.Generation+1, s.passed.CheckRunID)
		s.settleNoChange(t)
	})

	t.Run("a bare answer reveals a newer failing run of the same App", func(t *testing.T) {
		s := newSharedNameSchedule(t)
		newer := sharedRun(t, sharedAppB, 300, "failure")
		observeEvidence(t, s.r.store, s.passed)
		derived := s.record(t, "the derived record")
		_, _, revision := storedRaw(t, s.r.store, s.key)
		s.bareAnswer(t, s.passed, newer)
		s.staleDerived(t, revision)
		restored := s.restoredAt(t, s.settleOnce(t), derived.Generation+1)
		if check := restored.Checks[s.name()]; uint64(check.CheckRunID) != newer.CheckRunID || check.Conclusion != "failure" {
			t.Fatalf("the restored record names %+v, want App B's newer failing run %d", check, newer.CheckRunID)
		}
		s.failedAt(t, s.settleOnce(t), derived.Generation+1, newer.CheckRunID)
		s.settleNoChange(t)
	})

	t.Run("a claim held before the bare answer, verify off", func(t *testing.T) {
		s := newSharedNameSchedule(t)
		observeEvidence(t, s.r.store, s.passed)
		claimed := s.claim(t)
		g := claimed.Generation
		s.bareAnswer(t, s.failed, s.passed)
		outcome := testSummarizer(s.r.store, 0).publish(s.pub, s.logger, s.key, s.failed.SHA, claimed.Generation, claimed.Claim.Hash, claimed.Claim.ID, claimed.Claim.ClaimedAt, 0, s.r.fake.Now().UnixMilli())
		s.noPass(t, settlementsOf(t, s.pub.all()), "the publish of the claim held before the bare answer")
		if s.pub.count() != 0 || outcome != publishRefused {
			t.Fatalf("the publish of the stale claim answered %v with %d settlements, want it refused with none", outcome, s.pub.count())
		}
		s.staleClaim(t, claimed, g+1)
		s.reclaimedAt(t, s.settleOnce(t), g+2)
		s.failedAt(t, s.settleOnce(t), g+2, s.passed.CheckRunID)
		s.settleNoChange(t)
	})

	t.Run("a claim held before the bare answer, verify on", func(t *testing.T) {
		s := newSharedNameSchedule(t)
		verifying := s.r.verifyingStore(t)
		z := testSummarizer(verifying, 0)
		observeEvidence(t, s.r.store, s.passed)
		if published := s.passOf(t, verifying); len(published) != 0 {
			t.Fatalf("the verifying pass published %+v before an answer", published)
		}
		claimed := s.record(t, "the claimed record")
		if claimed.Claim == nil || !claimed.Claim.Verify {
			t.Fatalf("the verifying pass left the claim %+v, want a verify claim", claimed.Claim)
		}
		g := claimed.Generation
		oldRequest := requestOf(t, z, s.key)
		s.verifyAnswer(t, oldRequest, verifying)
		s.bareAnswer(t, s.failed, s.passed)
		s.noPass(t, s.passOf(t, verifying), "the answered verify claim's publish after the bare answer")
		if s.pub.count() != 0 {
			t.Fatalf("the answered stale claim published %d settlements, want none", s.pub.count())
		}
		s.staleClaim(t, claimed, g+1)
		s.reclaimedAt(t, s.passOf(t, verifying), g+2)
		if published := s.passOf(t, verifying); len(published) != 0 {
			t.Fatalf("the claim at the new generation published %+v before its own answer", published)
		}
		again := s.record(t, "the claim at the new generation")
		if again.Claim == nil || again.Claim.Generation != g+2 || !again.Claim.Verify {
			t.Fatalf("the pass after the reclaim left the claim %+v, want a verify claim of generation %d", again.Claim, g+2)
		}
		request := requestOf(t, z, s.key)
		if request <= oldRequest {
			t.Fatalf("the reclaim reused verify request %d, want one newer than %d", request, oldRequest)
		}
		s.verifyAnswer(t, request, verifying)
		s.failedAt(t, s.passOf(t, verifying), g+2, s.passed.CheckRunID)
	})

	t.Run("a legacy restore that moves a claimed snapshot and no generation", func(t *testing.T) {
		s := newSharedNameSchedule(t)
		observeEvidence(t, s.r.store, s.passed)
		claimed := s.claim(t)
		g, hash := claimed.Generation, claimed.Hash()
		s.bareAnswer(t, s.failed, s.passed)
		s.mainMarkVerified(t)
		legacy := s.record(t, "the build before's write under the claim")
		if legacy.Ext != nil || legacy.Generation != g || legacy.Claim == nil || !reflect.DeepEqual(*legacy.Claim, *claimed.Claim) || legacy.Hash() != hash {
			t.Fatalf("the build before's write left %+v, want no Ext, generation %d, the claim and its snapshot %s", legacy, g, hash)
		}
		outcome := testSummarizer(s.r.store, 0).publish(s.pub, s.logger, s.key, s.failed.SHA, claimed.Generation, claimed.Claim.Hash, claimed.Claim.ID, claimed.Claim.ClaimedAt, 0, s.r.fake.Now().UnixMilli())
		s.noPass(t, settlementsOf(t, s.pub.all()), "the publish over the build before's write")
		if s.pub.count() != 0 || outcome != publishRefused {
			t.Fatalf("the publish over the restored snapshot answered %v with %d settlements, want it refused with none", outcome, s.pub.count())
		}
		restored := s.staleClaim(t, claimed, g)
		if restored.Hash() == hash || len(restored.Ext.OtherRuns) != 1 || restored.Ext.OtherRuns[0].Conclusion != "failure" {
			t.Fatalf("the restoration left the snapshot %s (claimed %s) and other_runs %+v, want App A's failure restored beside the claim", restored.Hash(), hash, restored.Ext.OtherRuns)
		}
		if published := s.settleOnce(t); len(published) != 0 {
			t.Fatalf("the pass within the claim's window published %+v", published)
		}
		if within := s.record(t, "the pass within the claim's window"); within.Generation != g || within.Claim == nil || within.Claim.Generation != g {
			t.Fatalf("the pass within the claim's window left generation %d and claim %+v, want both at %d", within.Generation, within.Claim, g)
		}
		s.r.fake.Advance(time.Second)
		s.reclaimedAt(t, s.settleOnce(t), g+1)
		s.failedAt(t, s.settleOnce(t), g+1, s.passed.CheckRunID)
	})

	t.Run("a record whose Ext holds a publishing mark alone", func(t *testing.T) {
		s := newSharedNameSchedule(t)
		observeEvidence(t, s.r.store, s.passed)
		marked := s.rewrite(t, func(st *State) {
			st.Ext = &RecordExt{Publishing: &PublishingMark{Generation: st.Generation, Snapshot: st.Hash()}}
		})
		if derivedExt(marked.Ext) != nil {
			t.Fatalf("the record holding a publishing mark alone reads as this build's: %+v", marked.Ext)
		}
		s.bareAnswer(t, s.failed, s.passed)
		restored := s.restoredAt(t, s.settleOnce(t), marked.Generation)
		if restored.Ext.EvidenceSeq != evidenceOf(t, s.r.store, s.failed).Seq || len(restored.Ext.OtherRuns) != 1 {
			t.Fatalf("the restoration left Ext %+v, want it derived from the evidence with App A's failure", restored.Ext)
		}
		s.failedAt(t, s.settleOnce(t), marked.Generation, s.passed.CheckRunID)
	})

	t.Run("a legacy record whose groups the evidence gives again", func(t *testing.T) {
		s := newSharedNameSchedule(t)
		observeEvidence(t, s.r.store, s.passed)
		s.mainMarkVerified(t)
		legacy := s.record(t, "the build before's write")
		restored := s.restoredAt(t, s.settleOnce(t), legacy.Generation)
		if restored.Ext.EvidenceSeq != evidenceOf(t, s.r.store, s.failed).Seq || restored.Hash() != legacy.Hash() {
			t.Fatalf("the restoration left Ext %+v and snapshot %s, want Ext derived again and the build before's snapshot %s", restored.Ext, restored.Hash(), legacy.Hash())
		}
		settled := onlySettlement(t, s.settleOnce(t), "the pass after the restoration")
		if settled.Generation != legacy.Generation || !slices.Contains(settled.Passed.Checks, s.name()) {
			t.Fatalf("the settlement %+v is not the name passed at exactly generation %d", settled, legacy.Generation)
		}
		s.settleNoChange(t)
	})

	t.Run("a derived record behind the evidence in its sequence alone", func(t *testing.T) {
		s := newSharedNameSchedule(t)
		observeEvidence(t, s.r.store, s.passed)
		_, _, revision := storedRaw(t, s.r.store, s.key)
		s.bareAnswer(t, s.passed)
		st := s.record(t, "the derived record after an equal bare answer")
		if value := evidenceOf(t, s.r.store, s.passed); st.Ext.EvidenceSeq >= value.Seq {
			t.Fatalf("the equal bare answer left the record at evidence %d, the evidence at %d; want the record behind", st.Ext.EvidenceSeq, value.Seq)
		}
		if bridged, err := s.r.store.bridgeBeforeClaim(s.key); err != nil || bridged {
			t.Fatalf("the claim's bridge of a record behind in its sequence alone answered %t, %v; want no write", bridged, err)
		}
		if _, _, after := storedRaw(t, s.r.store, s.key); after != revision {
			t.Fatalf("the claim's bridge wrote the record, revision %d to %d", revision, after)
		}
		settled := onlySettlement(t, s.settleOnce(t), "the pass over the record behind in its sequence alone")
		if settled.Generation != st.Generation || !slices.Contains(settled.Passed.Checks, s.name()) {
			t.Fatalf("the settlement %+v is not the name passed at generation %d", settled, st.Generation)
		}
	})

	t.Run("a derived record differs in listing metadata alone", func(t *testing.T) {
		s := newSharedNameSchedule(t)
		observeEvidence(t, s.r.store, s.passed)
		original := s.record(t, "the original derived record")
		s.bareAnswer(t, s.passed)
		st := s.rewrite(t, func(st *State) {
			st.Ext.Listing = &Listing{By: listedByRecord, At: 1}
		})
		_, _, revision := storedRaw(t, s.r.store, s.key)
		if st.Hash() != original.Hash() || st.Generation != original.Generation {
			t.Fatal("the listing-only input changed a settlement identity")
		}
		if bridged, err := s.r.store.bridgeBeforeClaim(s.key); err != nil || bridged {
			t.Fatalf("listing metadata deferred authorization: %t, %v", bridged, err)
		}
		if _, _, after := storedRaw(t, s.r.store, s.key); after != revision {
			t.Fatalf("listing metadata caused a rewrite, revision %d to %d", revision, after)
		}
		settled := onlySettlement(t, s.settleOnce(t), "the listing-only record")
		if settled.Generation != original.Generation || !slices.Contains(settled.Passed.Checks, s.name()) {
			t.Fatalf("the listing-only record did not publish at its unchanged generation: %+v", settled)
		}
	})

	t.Run("a write of the build before between the claim's read and the restoration", func(t *testing.T) {
		s := newSharedNameSchedule(t)
		observeEvidence(t, s.r.store, s.passed)
		s.bareAnswer(t, s.failed, s.passed)
		late := sharedRun(t, sharedAppB, 300, "failure")
		late.CheckName = "late"
		main := s.r.mainFold(t)
		raced := false
		s.r.store.casHook = func(key string) {
			if key != s.key || raced {
				return
			}
			raced = true
			if _, err := main.Record(t.Context(), late); err != nil {
				t.Error(err)
			}
		}
		bridged, err := s.r.store.bridgeBeforeClaim(s.key)
		s.r.store.casHook = nil
		if err != nil || !bridged || !raced {
			t.Fatalf("the claim's bridge answered %t, %v, with the build before's write landed %t; want a restoring write", bridged, err, raced)
		}
		st := s.record(t, "the record after the raced restoration")
		if check := st.Checks[late.CheckName]; uint64(check.CheckRunID) != late.CheckRunID || check.Conclusion != "failure" || derivedExt(st.Ext) == nil || len(st.Ext.OtherRuns) != 1 {
			t.Fatalf("the raced restoration left %+v, want the build before's run kept and App A's failure restored", st)
		}
		if i := evidenceOf(t, s.r.store, s.failed).runIndex(int64(late.CheckRunID)); i < 0 {
			t.Fatal("the raced restoration did not bridge the build before's run into the evidence")
		}
		settled := onlySettlement(t, s.settleOnce(t), "the pass after the raced restoration")
		if !slices.Contains(settled.Failed.Checks, s.name()) || !slices.Contains(settled.Failed.Checks, late.CheckName) {
			t.Fatalf("the settlement %+v does not put both names in failed", settled)
		}
	})
}

// bareAnswer is Dispatch's whole read answer of the schedule's head at the head's evidence sequence
// now, which returned runs: it names no pull request, so it writes no record.
func (s *sharedNameSchedule) bareAnswer(t *testing.T, runs ...contracts.CIObservation) {
	t.Helper()
	head := evidenceHeadOf(s.failed)
	answer := cievidence.ReadAnswer{Head: head, Read: cievidence.ReadPoint{Boundary: boundaryOf(t, s.r.writer, head), ReadAt: evidenceReadTime()}}
	for _, run := range runs {
		answer.CheckRuns = append(answer.CheckRuns, evidenceRun(run))
	}
	if _, _, err := s.r.writer.RecordAnswer(t.Context(), answer); err != nil {
		t.Fatal(err)
	}
}

// staleDerived fails t unless the bare answer left the derived record as it was at revision, now
// behind the live evidence, which still accounts for it, and the per-run gate does not hold: only
// restoration from the live evidence keeps its pass from being claimed.
func (s *sharedNameSchedule) staleDerived(t *testing.T, revision uint64) {
	t.Helper()
	_, _, now := storedRaw(t, s.r.store, s.key)
	st := s.record(t, "the derived record after the bare answer")
	value := evidenceOf(t, s.r.store, s.failed)
	if now != revision || derivedExt(st.Ext) == nil || st.Ext.EvidenceSeq >= value.Seq || !value.accountsFor(st) || value.gatesPublish(st) {
		t.Fatalf("the bare answer left the record at revision %d (was %d), derived %t, evidence %d against %d, accounted for %t, gated %t; "+
			"want it unwritten, derived, behind, accounted for and not gated", now, revision, derivedExt(st.Ext) != nil, st.Ext.EvidenceSeq, value.Seq,
			value.accountsFor(st), value.gatesPublish(st))
	}
}

// settleOnce runs one summary pass of the rig's store over the schedule's record (settleNow).
func (s *sharedNameSchedule) settleOnce(t *testing.T) []Summary {
	t.Helper()
	return s.r.settleNow(t, s.pub, s.logger, s.key)
}

// passOf runs one summary pass of store, a listener of the rig's buckets, at the rig's moment, once
// its copy holds the record as the bucket does, and answers the settlements it published.
func (s *sharedNameSchedule) passOf(t *testing.T, store *Store) []Summary {
	t.Helper()
	_, _, revision := storedRaw(t, store, s.key)
	cachedAt(t, store, s.key, revision)
	before := s.pub.count()
	runSummaryTick(store, s.pub, 0, s.logger)
	return settlementsOf(t, s.pub.all()[before:])
}

// noPass fails t where a settlement of settlements puts the shared name in passed.
func (s *sharedNameSchedule) noPass(t *testing.T, settlements []Summary, what string) {
	t.Helper()
	for _, settlement := range settlements {
		if slices.Contains(settlement.Passed.Checks, s.name()) {
			t.Fatalf("%s published %s passed at generation %d while live evidence holds its failure: %+v", what, s.name(), settlement.Generation, settlement)
		}
	}
}

// restoredAt fails t unless settlements, a pass's over the stale record, put no pass of the name and
// were none at all, and the pass left the record restored from the live evidence at exactly
// generation, which it answers.
func (s *sharedNameSchedule) restoredAt(t *testing.T, settlements []Summary, generation uint64) State {
	t.Helper()
	s.noPass(t, settlements, "the pass over the stale record")
	if len(settlements) != 0 {
		t.Fatalf("the pass over the stale record published %+v, want the record restored first", settlements)
	}
	st := s.record(t, "the restored record")
	if derivedExt(st.Ext) == nil || st.Generation != generation {
		t.Fatalf("the pass left the record derived %t at generation %d, want it restored at exactly %d", derivedExt(st.Ext) != nil, st.Generation, generation)
	}
	return st
}

// failedAt fails t unless settlements, one pass's, are one settlement putting the name in failed at
// exactly generation, naming run id, and no settlement published so far put the name in passed.
func (s *sharedNameSchedule) failedAt(t *testing.T, settlements []Summary, generation, id uint64) {
	t.Helper()
	s.noPass(t, settlementsOf(t, s.pub.all()), "the schedule")
	settled := onlySettlement(t, settlements, "the pass after the restoration")
	if !slices.Contains(settled.Failed.Checks, s.name()) || runOf(t, settled, s.name()).ID != id || settled.Generation != generation {
		t.Fatalf("the settlement %+v is not %s failed at run %d at exactly generation %d", settled, s.name(), id, generation)
	}
}

// claim is this build's claim of the schedule's record as its copy holds it, at the rig's moment.
func (s *sharedNameSchedule) claim(t *testing.T) State {
	t.Helper()
	_, _, revision := storedRaw(t, s.r.store, s.key)
	cachedAt(t, s.r.store, s.key, revision)
	cached, _ := s.r.store.cached(s.key)
	claimed, ok, err := s.r.store.ClaimSettlement(s.key, cached.Hash(), cached.Generation, s.r.fake.Now().UnixMilli(), 0)
	if err != nil || !ok {
		t.Fatalf("this build's claim: %t, %v", ok, err)
	}
	return claimed
}

// staleClaim fails t unless the refused publish left the record restored from the live evidence,
// derived, at exactly generation, still carrying the claim it refused, and answers it.
func (s *sharedNameSchedule) staleClaim(t *testing.T, claimed State, generation uint64) State {
	t.Helper()
	st := s.record(t, "the record after the refused publish")
	if derivedExt(st.Ext) == nil || st.Generation != generation || st.Claim == nil || !reflect.DeepEqual(*st.Claim, *claimed.Claim) || st.SettledEmitted {
		t.Fatalf("the refused publish left the record derived %t at generation %d with claim %+v; want it restored at exactly %d, the stale claim %+v kept",
			derivedExt(st.Ext) != nil, st.Generation, st.Claim, generation, *claimed.Claim)
	}
	return st
}

// reclaimedAt fails t unless settlements, the pass's after a refused publish, are none, and the pass
// reclaimed the stale claim, the record at exactly generation and claimed by no one.
func (s *sharedNameSchedule) reclaimedAt(t *testing.T, settlements []Summary, generation uint64) {
	t.Helper()
	if len(settlements) != 0 {
		t.Fatalf("the reclaiming pass published %+v", settlements)
	}
	if st := s.record(t, "the reclaimed record"); st.Generation != generation || st.Claim != nil {
		t.Fatalf("the reclaiming pass left generation %d and claim %+v, want exactly %d and no claim", st.Generation, st.Claim, generation)
	}
}

// requestOf is the revision of the verify request z's wait of key carries, which must have been
// written.
func requestOf(t *testing.T, z *summarizer, key string) uint64 {
	t.Helper()
	z.mu.Lock()
	wait, ok := z.verifying[key]
	z.mu.Unlock()
	if !ok || wait.requested == 0 {
		t.Fatalf("the summary loop holds no written verify request of %s: %+v (held %t)", key, wait, ok)
	}
	return wait.requested
}

// verifyAnswer is Dispatch's answer of the schedule's head's verify request at revision, in the
// stream the bucket is held in now (MarkVerified), waited for in each cache's copy.
func (s *sharedNameSchedule) verifyAnswer(t *testing.T, revision uint64, caches ...*Store) {
	t.Helper()
	head := contracts.CIHead{Owner: s.failed.Owner, Repo: s.failed.Repo, Number: s.failed.Number, SHA: s.failed.SHA}
	if _, err := s.r.writer.MarkVerified(t.Context(), head, revision, streamOf(t, s.r.writer)); err != nil {
		t.Fatalf("mark verified at %d: %v", revision, err)
	}
	for _, cache := range caches {
		testwait.Until(t, "the copy to hold the verify answer", func() (State, bool) {
			st, ok := cache.cachedState(s.key)
			return st, ok && st.VerifiedRev >= revision
		})
	}
}

// mainMarkVerified is the build before's MarkVerified of the schedule's record (mainMarkVerified).
func (s *sharedNameSchedule) mainMarkVerified(t *testing.T) {
	t.Helper()
	mainMarkVerified(t, s.r.store, s.key)
}

// mainMarkVerified is the build before's MarkVerified of key's record in s's bucket: main's State
// (this build's without Ext, mainStateType) read from the record, its VerifiedRev set and stored
// again with schema 1 at the revision read, its generation, claim and entries as they were, and
// waited for in s's copy.
func mainMarkVerified(t *testing.T, s *Store, key string) {
	t.Helper()
	kv := s.watcher.KV().WatchHandle()
	entry, err := kv.Get(testnats.Context(t), key)
	if err != nil {
		t.Fatal(err)
	}
	decoded := reflect.New(mainStateType())
	if err := json.Unmarshal(entry.Value(), decoded.Interface()); err != nil {
		t.Fatal(err)
	}
	decoded.Elem().FieldByName("VerifiedRev").SetUint(entry.Revision())
	decoded.Elem().FieldByName("Schema").SetInt(recordSchema)
	raw, err := json.Marshal(decoded.Interface())
	if err != nil {
		t.Fatal(err)
	}
	revision, err := kv.Update(testnats.Context(t), key, raw, entry.Revision())
	if err != nil {
		t.Fatalf("the build before's MarkVerified of %s: %v", key, err)
	}
	cachedAt(t, s, key, revision)
}

// rewrite stores the schedule's record again as edit leaves it, at the revision read, and answers
// it as stored.
func (s *sharedNameSchedule) rewrite(t *testing.T, edit func(*State)) State {
	t.Helper()
	kv := s.r.store.watcher.KV().WatchHandle()
	entry, err := kv.Get(testnats.Context(t), s.key)
	if err != nil {
		t.Fatal(err)
	}
	var st State
	if err := json.Unmarshal(entry.Value(), &st); err != nil {
		t.Fatal(err)
	}
	edit(&st)
	raw, err := encodeRecord(&st)
	if err != nil {
		t.Fatal(err)
	}
	revision, err := kv.Update(testnats.Context(t), s.key, raw, entry.Revision())
	if err != nil {
		t.Fatalf("rewrite %s: %v", s.key, err)
	}
	cachedAt(t, s.r.store, s.key, revision)
	return s.record(t, "the rewritten record")
}
