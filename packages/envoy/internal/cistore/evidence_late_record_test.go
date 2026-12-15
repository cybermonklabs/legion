package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"slices"
	"strconv"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

// testBridgedPullsWithinBound is the series' bridged pull-request keys at the record's bound: beside
// held runs whose output is already empty, the keys a value holds fill its record until the change
// that adds the next one would pass maxRecordBytes compressed, and that change is refused before
// commit for the record bound, dropping no key; random numbers stand in for a head's pull requests
// so deflate cannot fold them away.
func testBridgedPullsWithinBound(t *testing.T) {
	r := newRevisionRig(t, evidenceBucketConfig())
	random := rand.New(rand.NewPCG(43, 44))
	head := evidenceHead(capturedEvidenceRun(t))
	runs := make([]cievidence.CheckRun, 300)
	for i := range runs {
		runs[i] = evidenceRun(capturedRunAt(t, "completed"))
		runs[i].ID += int64(i)
		runs[i].Output, runs[i].Held = cievidence.Output{}, true
	}
	pulls := make([]string, 400_000)
	for i := range pulls {
		pulls[i] = strconv.FormatUint(random.Uint64N(1<<40), 10)
	}
	valueOf := func(n int) evidenceValue {
		value := evidenceValue{Kind: evidenceKind, Series: "bridged", Seq: 2, LowestSeq: 1, FirstSeq: 1,
			Record: cievidence.Record{Head: head, CheckRuns: runs}}
		value.BridgedPulls = slices.SortedFunc(slices.Values(pulls[:n]), comparePullNumbers)
		return value
	}
	fits := func(n int) bool {
		value := valueOf(n)
		data, _, err := recordBytes(&value)
		if err != nil {
			t.Fatal(err)
		}
		return data != nil && len(data) <= maxRecordBytes
	}
	low, high := 1, len(pulls)
	if !fits(low) || fits(high) {
		t.Fatal("the bridged keys do not straddle the record bound")
	}
	for high-low > 1 {
		if mid := (low + high) / 2; fits(mid) {
			low = mid
		} else {
			high = mid
		}
	}
	largest := valueOf(low)
	if _, err := r.store.encodeEvidence(&largest); err != nil || len(largest.BridgedPulls) != low {
		t.Fatalf("the largest set of bridged keys was not kept whole: %v", err)
	}
	repo := head.Owner + "/" + head.Repo
	before := r.store.refusals.count(repo, refusedRecordBound)
	over := valueOf(high)
	if _, err := r.store.encodeEvidence(&over); !errors.Is(err, bus.ErrTooLarge) || len(over.BridgedPulls) != high ||
		r.store.refusals.count(repo, refusedRecordBound) != before+1 {
		t.Fatalf("the change adding key %d answered %v with %d keys kept and %d record-bound refusals (was %d); want it refused for the record bound, every key kept",
			high, err, len(over.BridgedPulls), r.store.refusals.count(repo, refusedRecordBound), before)
	}
	t.Logf("bridged keys: %d fit the record bound beside %d held runs; %d refuse", low, len(runs), high)
}

// testWrittenKeyAtItsCap is the series' written key at maxWrittenBytes: a write of the next pull
// request that would pass the cap is refused, the key stays out of it, and that pull request's next
// legacy record is guarded as a record the series first bridges after its first change.
func testWrittenKeyAtItsCap(t *testing.T) {
	g := newGuardRig(t)
	o := holdRun(t, 100, "lint", "completed", "success", "1")
	observeEvidence(t, g.store, o)
	head := evidenceHeadOf(o)
	series := evidenceOf(t, g.store, o).Series
	refused := ""
	for n := 10_000; refused == ""; n++ {
		if n == 10_000+maxWrittenBytes {
			t.Fatalf("%d pull requests joined the written key with no refusal at its cap", maxWrittenBytes)
		}
		number := strconv.Itoa(n)
		switch err := g.store.recordWritten(t.Context(), head, series, number); {
		case errors.Is(err, errWrittenBound):
			refused = number
		case err != nil:
			t.Fatal(err)
		}
	}
	written := writtenKeyOf(t, g.store, head, series)
	data, err := json.Marshal(written)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(written, refused) || len(data) > maxWrittenBytes || len(written) < 60 {
		t.Fatalf("the written key holds %d pull requests in %d bytes (refused %s in it %t), want about seventy within %d and the refused one out",
			len(written), len(data), refused, slices.Contains(written, refused), maxWrittenBytes)
	}
	late := o
	late.Number = refused
	olderWriters[0].write(t, g, late)
	observeEvidence(t, g.store, o)
	liveGuard(t, evidenceOf(t, g.store, o), o)
	if lines := g.seededIn(series); len(lines) != 1 || lines[0]["reason"] != guardByLateRecord {
		t.Fatalf("the series logged %v, want one seeded line for the refused pull request's legacy record", lines)
	}
}

// olderWriter is a writer of the build before that writes a pull request's record over a series of
// this build: main at the merge base (mainFold), which keeps Concluded and drops Ext, or the frozen
// 843acbaa record shape, which drops Concluded too. Each stores schema 1 and no ext.
type olderWriter struct {
	name  string
	write func(t *testing.T, g *guardRig, runs ...contracts.CIObservation)
}

var olderWriters = []olderWriter{
	{"main's fold", func(t *testing.T, g *guardRig, runs ...contracts.CIObservation) {
		t.Helper()
		fold := g.mainFold(t)
		for _, o := range runs {
			if err := fold.Record(t.Context(), o); err != nil {
				t.Fatal(err)
			}
		}
		g.assertLegacy(t, keyOf(runs[0]))
	}},
	{"843acbaa's record", func(t *testing.T, g *guardRig, runs ...contracts.CIObservation) {
		t.Helper()
		fold := g.mainFold(t)
		for _, o := range runs {
			if err := fold.Record(t.Context(), o); err != nil {
				t.Fatal(err)
			}
		}
		g.frozenShape(t, keyOf(runs[0]))
	}},
}

// frozenShape rewrites key's record as 843acbaa's writer stores it: every field its State knows,
// with no ext, no concluded run and schema 1, at the revision read.
func (g *guardRig) frozenShape(t *testing.T, key string) {
	t.Helper()
	kv := g.store.watcher.KV().WatchHandle()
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
		t.Fatal(err)
	}
	cachedAt(t, g.store, key, revision)
	g.assertLegacy(t, key)
}

// lateRuns is the schedule of row (i)'s late-record variants: the hold runs, run R (410 of test),
// which fails and then reports success in the expired series, so pull request 7's marker names it,
// and the observation of run 100 that starts the next series, naming pull request 9.
type lateRuns struct {
	holdRuns
	r, staleR, other contracts.CIObservation
}

// expiredWithLateRecord runs the expired series of the late-record variants, purges pull request
// 7's record so the next series' first change bridges none, and starts that series by an
// observation naming pull request 9. It answers the runs and the write that restores pull request
// 7's record of the expired series.
func (g *guardRig) expiredWithLateRecord(t *testing.T) (lateRuns, func()) {
	t.Helper()
	l := lateRuns{holdRuns: newHoldRuns(t), r: holdRun(t, 410, "test", "completed", "failure", "7")}
	l.staleR = l.r
	l.staleR.Conclusion = "success"
	l.other = l.passed
	l.other.Number = "9"
	for _, o := range []contracts.CIObservation{l.passed, l.failed, l.flipped, l.skipped, l.r, l.staleR} {
		observeEvidence(t, g.store, o)
	}
	if got := markerOf(g.record(t, l.skipped)); !slices.Equal(got, []uint64{410}) {
		t.Fatalf("pull request 7's record marks %v, want run 410", got)
	}
	restore := g.lateRecord(t, l.skipped)
	g.expire(t, expiryPaths[0], l.skipped)
	observeEvidence(t, g.store, l.other)
	return l, restore
}

// assertLateGuard fails t unless pull request 7's record, guarded by Option X, projects lint and
// each of names in progress at exactly generation, publishes nothing, and the series logged one
// seeded line for a record first bridged after its first change.
func (g *guardRig) assertLateGuard(t *testing.T, l lateRuns, generation uint64, names ...string) {
	t.Helper()
	st := g.record(t, l.skipped)
	for _, name := range append([]string{"lint"}, names...) {
		if check := st.Checks[name]; check.Status != "in_progress" || check.Conclusion != "" {
			t.Fatalf("Option X left %s %+v, want it in progress with no conclusion", name, check)
		}
	}
	if st.Generation != generation {
		t.Fatalf("guard entry moved the record to %d, want exactly %d", st.Generation, generation)
	}
	g.settleNothing(t, l.skipped, "a late legacy record before a covering read")
	value := evidenceOf(t, g.store, l.skipped)
	if lines := g.seededIn(value.Series); len(lines) != 1 || lines[0]["reason"] != guardByLateRecord {
		t.Fatalf("the series logged %v, want one seeded line for a record first bridged after its first change", lines)
	}
	g.assertGuardStats(t, LegacyGuardStats{Heads: 1})
}

// assertCoveredRead answers a covering read of the true runs and fails t unless the named write
// after it settles pull request 7 at exactly generation, failed by each of failing, naming run
// 200's failure as lint's concluded run.
func (g *guardRig) assertCoveredRead(t *testing.T, l lateRuns, generation uint64, read []contracts.CIObservation, failing ...string) {
	t.Helper()
	g.answer(t, evidenceHeadOf(l.skipped), evidenceOf(t, g.store, l.skipped).Seq, read...)
	g.assertGuardStats(t, LegacyGuardStats{})
	observeEvidence(t, g.store, l.skipped)
	if st := g.record(t, l.skipped); st.Generation != generation {
		t.Fatalf("the named write after the covering read moved the record to %d, want exactly %d", st.Generation, generation)
	}
	settled := onlySettlement(t, g.settle(t, l.skipped), "the named write after the covering read")
	if settled.Generation != generation || !slices.Equal(settled.Failed.Checks, failing) || !slices.Equal(settled.ConcludedRuns, failedConcluded) {
		t.Fatalf("the settlement is %+v, want generation %d failing %v naming %+v", settled, generation, failing, failedConcluded)
	}
}

// testLateLegacyRecords is row (i)'s variants: a writer of the build before rewrites pull request
// 7's record, or makes it, before this build bridges it, so the record carries no ext and the
// series first bridges it after its first change; Option X guards every run it bridges.
func testLateLegacyRecords(t *testing.T) {
	for _, older := range olderWriters {
		t.Run("variant one, an entry the expired series marked, by "+older.name, func(t *testing.T) {
			g := newGuardRig(t)
			l, restore := g.expiredWithLateRecord(t)
			restore()
			older.write(t, g, l.skipped)
			before := g.record(t, l.skipped).Generation
			observeEvidence(t, g.store, l.staleR)
			if !runIn(t, evidenceOf(t, g.store, l.r), l.r).Unresolved {
				t.Fatal("the stale completion of R after the bridge left it resolved")
			}
			g.assertLateGuard(t, l, before+1, "test")
			g.assertCoveredRead(t, l, before+2, append(l.read(), l.r), "test")
		})

		t.Run("variant two, a stale completion the older writer saw, by "+older.name, func(t *testing.T) {
			g := newGuardRig(t)
			l, restore := g.expiredWithLateRecord(t)
			restore()
			stale := holdRun(t, 420, "build", "completed", "success", "7")
			older.write(t, g, l.skipped, stale)
			before := g.record(t, l.skipped).Generation
			observeEvidence(t, g.store, l.skipped)
			liveGuard(t, evidenceOf(t, g.store, stale), stale)
			g.assertLateGuard(t, l, before+1, "build", "test")
			failed := stale
			failed.Conclusion = "failure"
			g.assertCoveredRead(t, l, before+2, append(l.read(), l.r, failed), "build", "test")
		})

		t.Run("variant three, an entry of a run the series knows, by "+older.name, func(t *testing.T) {
			g := newGuardRig(t)
			l, restore := g.expiredWithLateRecord(t)
			queued := holdRun(t, 410, "test", "queued", "", "9")
			observeEvidence(t, g.store, queued)
			restore()
			older.write(t, g, l.skipped)
			before := g.record(t, l.skipped).Generation
			observeEvidence(t, g.store, l.staleR)
			liveGuard(t, evidenceOf(t, g.store, l.r), l.r)
			g.assertLateGuard(t, l, before+1, "test")
			g.assertCoveredRead(t, l, before+2, append(l.read(), l.r), "test")
		})

		t.Run("variant four, a naming commit whose record write never commits, by "+older.name, func(t *testing.T) {
			g := newGuardRig(t)
			l, _ := g.expiredWithLateRecord(t)
			docs := holdRun(t, 600, "docs", "completed", "success", "7")
			ctx, stop := context.WithCancel(t.Context())
			g.store.casHook = func(key string) {
				if key == keyOf(l.skipped) {
					stop()
				}
			}
			if err := g.store.Record(ctx, docs); err == nil {
				t.Fatal("the write that stopped before pull request 7's record answered no error")
			}
			g.store.casHook = nil
			if runIn(t, evidenceOf(t, g.store, docs), docs).ID != 600 {
				t.Fatal("the naming change did not commit")
			}
			if _, err := g.store.watcher.KV().WatchHandle().Get(testnats.Context(t), keyOf(l.skipped)); err == nil {
				t.Fatal("pull request 7's record exists after the write that stopped before it")
			}
			older.write(t, g, l.staleR, l.skipped)
			before := g.record(t, l.skipped).Generation
			observeEvidence(t, g.store, docs)
			liveGuard(t, evidenceOf(t, g.store, l.r), l.r)
			g.assertLateGuard(t, l, before+1, "test")
			g.assertCoveredRead(t, l, before+2, append(l.read(), l.r, docs), "test")
		})

		t.Run("variant four, a record write that loses its race, by "+older.name, func(t *testing.T) {
			g := newGuardRig(t)
			l, _ := g.expiredWithLateRecord(t)
			docs := holdRun(t, 600, "docs", "completed", "success", "7")
			var once sync.Once
			g.store.casHook = func(key string) {
				if key == keyOf(l.skipped) {
					once.Do(func() { older.write(t, g, l.staleR, l.skipped) })
				}
			}
			observeEvidence(t, g.store, docs)
			g.store.casHook = nil
			value := evidenceOf(t, g.store, l.r)
			liveGuard(t, value, l.r)
			if slices.Contains(value.written, "7") {
				t.Fatal("the losing record write added pull request 7 to the written key")
			}
			st := g.record(t, l.skipped)
			if check := st.Checks["test"]; check.Status != "in_progress" || derivedExt(st.Ext) == nil {
				t.Fatalf("the retry after the lost race left test %+v, want it guarded in this build's record", check)
			}
			g.settleNothing(t, l.skipped, "the retry after the lost race")
			if lines := g.seededIn(value.Series); len(lines) != 1 || lines[0]["reason"] != guardByLateRecord {
				t.Fatalf("the series logged %v, want one seeded line for the record first bridged by the retry", lines)
			}
			g.assertCoveredRead(t, l, st.Generation+1, append(l.read(), l.r, docs), "test")
		})
	}
}

// A record the series already knows keeps the live-evidence restoration when a writer of the build
// before rewrites it: the next write restores Ext, and Concluded where the writer dropped it, at the
// record's generation, seeds no guard and publishes nothing again. The series knows it by a bridge
// of a change that committed -- here the first change of a series made again after an expiry, whose
// hold a whole read then releases -- or by this build's committed write of it after such a change,
// the one change of its series.
func TestARecordTheSeriesKnowsIsRestoredNotGuarded(t *testing.T) {
	for _, older := range []struct {
		name    string
		rewrite func(t *testing.T, g *guardRig, key string)
	}{
		{"main's verify answer", func(t *testing.T, g *guardRig, key string) { mainMarkVerified(t, g.store, key) }},
		{"843acbaa's record", func(t *testing.T, g *guardRig, key string) { g.frozenShape(t, key) }},
	} {
		for _, known := range []string{"bridged", "written"} {
			t.Run(known+", rewritten by "+older.name, func(t *testing.T) {
				g := newGuardRig(t)
				verifying := g.verifyingStore(t)
				z := testSummarizer(verifying, 0)
				r := newHoldRuns(t)
				if known == "bridged" {
					for _, o := range r.read() {
						observeEvidence(t, g.store, o)
					}
					g.expire(t, expiryPaths[0], r.skipped)
				}
				observeEvidence(t, g.store, r.skipped)
				if known == "bridged" {
					g.answer(t, evidenceHeadOf(r.skipped), evidenceOf(t, g.store, r.skipped).Seq, r.read()...)
					observeEvidence(t, g.store, r.skipped)
				}
				value := evidenceOf(t, g.store, r.skipped)
				if (known == "bridged") != slices.Contains(value.BridgedPulls, "7") || (known == "written") != slices.Contains(value.written, "7") {
					t.Fatalf("the series knows pull request 7 by bridges %v and writes %v, want it %s", value.BridgedPulls, value.written, known)
				}
				key := keyOf(r.skipped)
				pub := &recPub{}
				if published := settleVerifyingPass(t, g, verifying, z, pub, key); len(published) != 0 {
					t.Fatalf("the verifying pass published %+v before an answer", published)
				}
				head := contracts.CIHead{Owner: r.skipped.Owner, Repo: r.skipped.Repo, Number: r.skipped.Number, SHA: r.skipped.SHA}
				if _, err := g.writer.MarkVerified(t.Context(), head, requestOf(t, z, key), streamOf(t, g.writer)); err != nil {
					t.Fatal(err)
				}
				settled := onlySettlement(t, settleVerifyingPass(t, g, verifying, z, pub, key), "the verified settlement")
				generation := settled.Generation
				seeded := len(g.seededLines())
				older.rewrite(t, g, key)
				observeEvidence(t, g.store, r.skipped)
				st := g.record(t, r.skipped)
				if derivedExt(st.Ext) == nil || st.Generation != generation {
					t.Fatalf("this build's next write left ext %+v at generation %d, want the record restored at %d", st.Ext, st.Generation, generation)
				}
				if value := evidenceOf(t, g.store, r.skipped); len(value.Guards) != 0 || len(g.seededLines()) != seeded {
					t.Fatalf("the rewrite of a known record seeded guards %+v, logging %v", value.Guards, g.seededLines()[seeded:])
				}
				if again := settleVerifyingPass(t, g, verifying, z, pub, key); len(again) != 0 {
					t.Fatalf("the restored record published again: %+v", again)
				}
			})
		}
	}
}

// settleVerifyingPass runs one summary pass of z, a summarizer of verifying, over key once
// verifying's copy holds the record as the bucket does, and answers what it published.
func settleVerifyingPass(t *testing.T, g *guardRig, verifying *Store, z *summarizer, pub *recPub, key string) []Summary {
	t.Helper()
	_, _, revision := storedRaw(t, verifying, key)
	cachedAt(t, verifying, key, revision)
	before := pub.count()
	z.pass(t.Context(), pub, g.logger, g.fake.Now().UnixMilli())
	return settlementsOf(t, pub.all()[before:])
}

// A read counts as proof against a guard only from a boundary at or above the version of the
// constraint the bridge imports (row (k)): a read begun before run R became unresolved, answered
// after the expiry, proves nothing of R to a late record that marks R, or to a late record of the
// build before, in either order of the answer and the record.
func TestAnOldReadIsNoProofForALateRecord(t *testing.T) {
	for _, late := range []struct {
		name   string
		legacy bool
	}{{"a late record whose marker names R", false}, {"a late record of the build before", true}} {
		for _, answerFirst := range []bool{false, true} {
			order := "the record, then the old answer"
			if answerFirst {
				order = "the old answer, then the record"
			}
			t.Run(late.name+", "+order, func(t *testing.T) {
				g := newGuardRig(t)
				r := holdRun(t, 410, "test", "completed", "failure", "7")
				observeEvidence(t, g.store, r)
				old := evidenceOf(t, g.store, r).Seq
				stale := r
				stale.Conclusion = "success"
				observeEvidence(t, g.store, stale)
				if got := markerOf(g.record(t, r)); !slices.Equal(got, []uint64{410}) {
					t.Fatalf("pull request 7's record marks %v, want run 410", got)
				}
				restore := g.lateRecord(t, r)
				g.expire(t, expiryPaths[0], r)
				head := evidenceHeadOf(r)
				bridge := func() {
					restore()
					if late.legacy {
						olderWriters[0].write(t, g, stale)
					}
					other := stale
					other.Number = "9"
					observeEvidence(t, g.store, other)
				}
				if answerFirst {
					g.answer(t, head, old, stale)
					bridge()
				} else {
					observeEvidence(t, g.store, holdRun(t, 100, "lint", "completed", "success", "9"))
					bridge()
					g.answer(t, head, old, stale)
				}
				value := evidenceOf(t, g.store, r)
				guard := liveGuard(t, value, r)
				if guard.Seq <= old {
					t.Fatalf("R is guarded at %d, want above the old read's boundary %d", guard.Seq, old)
				}
				g.answer(t, head, guard.Seq-1, stale)
				liveGuard(t, evidenceOf(t, g.store, r), r)
				observeEvidence(t, g.store, r)
				if st := g.record(t, r); st.Checks["test"].Status != "in_progress" {
					t.Fatalf("R passed before a read at its guard's version: %+v", st.Checks["test"])
				}
				g.settleNothing(t, r, "R before a covering read")
				g.answer(t, head, evidenceOf(t, g.store, r).Seq, r)
				g.answer(t, head, evidenceOf(t, g.store, r).Seq, r)
				if value := evidenceOf(t, g.store, r); value.hasLiveGuard() {
					t.Fatalf("the covering reads left guards %+v", value.Guards)
				}
				observeEvidence(t, g.store, r)
				settled := onlySettlement(t, g.settle(t, r), "R after a covering read")
				if !slices.Equal(settled.Failed.Checks, []string{"test"}) {
					t.Fatalf("R settled %+v, want test failed", settled)
				}
			})
		}
	}
}

// writtenKeyOf is head's written key of series as the stream's leader holds it, nil for none.
func writtenKeyOf(t *testing.T, s *Store, head cievidence.Head, series string) []string {
	t.Helper()
	msg, ok, err := s.lastOnLeader(t.Context(), evidenceSubject(head, writtenKey(series)))
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		return nil
	}
	written, err := decodeWritten(head, msg)
	if err != nil {
		t.Fatal(err)
	}
	return written
}
