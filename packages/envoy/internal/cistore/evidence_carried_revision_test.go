package cistore

import (
	"reflect"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
)

// A run a published revision carried stays in every later revision of its series (R4), each
// revision as the revisions stream delivered it to Dispatch's durable:
//
//   - A completed entry the build before wrote (mainFold), which lacks R2's fields, advances a run a
//     published revision carried in progress whole: the claim's bridge takes it at one version,
//     the run held at the completion for ordering, projection and settlement, and the next
//     published revision carries the run's last full row, the in-progress one, whole, never the new
//     status with the old output, not complete, with a read owed. Bridging the same sparse fact
//     again commits nothing. An equal full webhook is still equal to that source-established
//     completion: it commits no evidence version or revision and retains the hold, last-full row
//     and read owed. Only an accepted source advance or qualifying read replaces the held state.
//     The full read here then publishes the run completed, the revision complete, and ends the
//     kept row.
//   - An entry in progress with no conclusion of a record the build before wrote, after its
//     MarkVerified dropped Ext, is a display against a run the series knows: it commits nothing, and
//     the run stays whole and in the next revision.
//   - A display of a run the series does not know is a held queued lower bound: one version, its
//     bridge version kept apart from the run's Seq, and no revision carries it until a source
//     observation or read confirms it; its display again commits nothing.
func TestACarriedRevisionRunStaysInSubsequentRevisionsUntilAFullRead(t *testing.T) {
	t.Run("a sparse completion of a carried run", func(t *testing.T) {
		c := newCarriedRig(t)
		running := c.running(t)
		observeEvidence(t, c.r.store, running)
		first := c.next(t, "the revision of the run in progress")
		carried := revisionRun(t, first, running)
		if carried.Status != cievidence.RunInProgress || carried.Held || carried.Output.Summary == "" {
			t.Fatalf("the first revision carries %+v, want the run in progress whole, with its output", carried)
		}
		before := c.value(t)
		metadataRead := cievidence.ReadPoint{Boundary: before.Seq, ReadAt: evidenceReadTime()}

		completed := running
		completed.Status, completed.Conclusion = "completed", "success"
		completed.CompletedAt, completed.ObservedAt = running.StartedAt, running.StartedAt
		if err := c.main.Record(t.Context(), completed); err != nil {
			t.Fatal(err)
		}
		if rewritten, err := c.r.store.bridgeBeforeClaim(c.key); err != nil || !rewritten {
			t.Fatalf("the claim's bridge of the build before's completion answered %t, %v", rewritten, err)
		}
		advanced := c.value(t)
		working := runIn(t, advanced, running)
		if working.Status != cievidence.RunCompleted || working.Conclusion != cievidence.ConclusionSuccess || !working.Held || advanced.Ledger.Changes != before.Ledger.Changes+1 {
			t.Fatalf("the sparse completion left %+v at %d changes (was %d), want the run held completed at one version", working, advanced.Ledger.Changes, before.Ledger.Changes)
		}
		if advanced.hasLiveGuard() || len(advanced.LowerBounds) != 0 || len(advanced.LastFull) != 1 ||
			!reflect.DeepEqual(advanced.LastFull[working.ID], carried) {
			t.Fatalf("the sparse source has guards %+v, bounds %+v, retained rows %+v; want no guard or display provenance and the prior full row", advanced.Guards, advanced.LowerBounds, advanced.LastFull)
		}
		if advanced.AskReason == "" {
			t.Fatal("the head owes no read for the held run")
		}
		assertEvidenceAsk(t, c.r.store, running, true)
		second := c.next(t, "the revision after the sparse completion")
		if second.Seq <= first.Seq || second.Complete {
			t.Fatalf("the second revision is at %d (the first %d), complete %t; want a later one, not complete", second.Seq, first.Seq, second.Complete)
		}
		if kept := revisionRun(t, second, running); !reflect.DeepEqual(kept, carried) {
			t.Fatalf("the second revision carries %+v, want the run's last full row %+v whole", kept, carried)
		}

		published := c.r.streamLastSeq(t)
		if rewritten, err := c.r.store.bridgeBeforeClaim(c.key); err != nil || rewritten {
			t.Fatalf("the claim's bridge of the unchanged sparse fact answered %t, %v; want nothing written", rewritten, err)
		}
		if again := c.value(t); again.Ledger.Changes != advanced.Ledger.Changes || c.r.streamLastSeq(t) != published {
			t.Fatalf("bridging the unchanged sparse fact committed %d changes (was %d) or published", again.Ledger.Changes, advanced.Ledger.Changes)
		}

		heldSnapshot := c.r.snapshot(t, c.head)
		heldBefore := heldSnapshot.source
		if !heldSnapshot.activatedBy(heldSnapshot.sent) || len(heldSnapshot.owed()) != 0 {
			t.Fatal("the metadata schedule needs an activated head with prior revisions drained")
		}
		// The held run takes no start from the state it replaced (bridgeRun): a time it lacks matches
		// any, so only the times it knows must agree.
		full := evidenceRun(completed)
		if full.ID != working.ID || full.Status != working.Status || full.Conclusion != working.Conclusion ||
			!working.StartedAt.IsZero() && !full.StartedAt.Equal(working.StartedAt) || !full.CompletedAt.Equal(working.CompletedAt) {
			t.Fatalf("the full webhook differs in ordering fields: held %+v, incoming %+v", working, full)
		}
		if order := cievidence.CompareRun(working, full); order != cievidence.Equal {
			t.Fatalf("the full webhook compares %s, want Equal before metadata fill", order)
		}
		for _, what := range []string{"the equal full webhook", "its duplicate"} {
			observeEvidence(t, c.r.store, completed)
			snapshot := c.r.snapshot(t, c.head)
			equal := snapshot.source
			if snapshot.sourceSeq() != heldSnapshot.sourceSeq() || equal.Seq != heldBefore.Seq ||
				!reflect.DeepEqual(equal.Ledger, heldBefore.Ledger) || len(snapshot.owed()) != 0 || c.r.streamLastSeq(t) != published {
				t.Fatalf("%s changed source sequence %d to %d, ledger %+v to %+v, or revisions; want zero versions and revisions",
					what, heldSnapshot.sourceSeq(), snapshot.sourceSeq(), heldBefore.Ledger, equal.Ledger)
			}
			if run := runIn(t, equal, completed); !run.Held || !reflect.DeepEqual(run, working) ||
				!reflect.DeepEqual(equal.LastFull, heldBefore.LastFull) || equal.hasLiveGuard() || len(equal.LowerBounds) != 0 {
				t.Fatalf("%s changed the held source or retained row: run %+v, retained %+v, guards %+v, bounds %+v",
					what, run, equal.LastFull, equal.Guards, equal.LowerBounds)
			}
			if equal.AskReason == "" || equal.AskReason != heldBefore.AskReason {
				t.Fatalf("%s changed the read owed from %q to %q", what, heldBefore.AskReason, equal.AskReason)
			}
			if record := equal.revisionRecord(); equal.Complete || len(record.CheckRuns) != 1 || !reflect.DeepEqual(record.CheckRuns[0], carried) {
				t.Fatalf("%s changed the incomplete carried record: %+v", what, record)
			}
			assertEvidenceAsk(t, c.r.store, completed, true)
		}

		if metadataRead.Boundary >= working.Seq || metadataRead.Boundary >= advanced.Seq ||
			heldBefore.Read != nil && metadataRead.ReadAt.Before(heldBefore.Read.ReadAt) {
			t.Fatalf("the metadata read %+v must precede the sparse commit %d and meet recency %+v", metadataRead, advanced.Seq, heldBefore.Read)
		}
		full.Read = &metadataRead
		if order := cievidence.CompareRun(working, full); order != cievidence.Equal {
			t.Fatalf("the below-boundary metadata read compares %s, want Equal", order)
		}

		if _, _, err := c.r.writer.RecordAnswer(t.Context(), cievidence.ReadAnswer{Head: c.head, Read: metadataRead,
			CheckRuns: []cievidence.CheckRun{full}}); err != nil {
			t.Fatal(err)
		}
		third := c.next(t, "the revision of the full read")
		whole := revisionRun(t, third, running)
		if whole.Status != cievidence.RunCompleted || whole.Conclusion != cievidence.ConclusionSuccess || whole.Held || !third.Complete {
			t.Fatalf("the full read's revision carries %+v, complete %t; want the run completed whole and the revision complete", whole, third.Complete)
		}
		want := evidenceRun(completed)
		want.Seq = working.Seq
		if !reflect.DeepEqual(whole, want) || c.r.streamLastSeq(t) != published+1 {
			t.Fatalf("the full read carries %+v instead of %+v, or published other than one revision", whole, want)
		}
		if repaired := c.value(t); len(repaired.LastFull) != 0 || runIn(t, repaired, running).Held || repaired.Ledger.Changes != advanced.Ledger.Changes+1 {
			t.Fatalf("the full read left kept rows %+v at %d changes after %d; want cleared rows at exactly one version", repaired.LastFull, repaired.Ledger.Changes, advanced.Ledger.Changes)
		}
	})

	t.Run("a display against a carried run", func(t *testing.T) {
		c := newCarriedRig(t)
		running := c.running(t)
		observeEvidence(t, c.r.store, running)
		carried := revisionRun(t, c.next(t, "the revision of the run in progress"), running)
		before := c.value(t)
		mainMarkVerified(t, c.r.store, c.key)
		if rewritten, err := c.r.store.bridgeBeforeClaim(c.key); err != nil || !rewritten {
			t.Fatalf("the claim's bridge did not restore the build before's record: %t, %v", rewritten, err)
		}
		after := c.value(t)
		other := sharedRun(t, sharedAppB, running.CheckRunID+1, "success")
		other.CheckName = "other"
		observeEvidence(t, c.r.store, other)
		next := c.next(t, "the revision after another run")
		if kept := revisionRun(t, next, running); !reflect.DeepEqual(kept, carried) {
			t.Fatalf("the revision after the display carries %+v, want the run whole as before %+v", kept, carried)
		}
		revisionRun(t, next, other)
		if run := runIn(t, after, running); after.Ledger.Changes != before.Ledger.Changes || run.Held || len(after.LastFull) != 0 || len(after.LowerBounds) != 0 {
			t.Fatalf("the display against the carried run committed %d changes (was %d) or changed it: %+v", after.Ledger.Changes, before.Ledger.Changes, run)
		}
	})

	t.Run("a display of a run the series does not know", func(t *testing.T) {
		t.Run("webhook confirmation", func(t *testing.T) {
			c := newCarriedRig(t)
			running := c.running(t)
			observeEvidence(t, c.r.store, running)
			c.next(t, "the revision of the known run")
			before := c.value(t)
			display := running
			display.CheckRunID, display.CheckName = running.CheckRunID+1, "unknown"
			if err := c.main.Record(t.Context(), display); err != nil {
				t.Fatal(err)
			}
			if rewritten, err := c.r.store.bridgeBeforeClaim(c.key); err != nil || !rewritten {
				t.Fatalf("the bridge of the unknown display answered %t, %v", rewritten, err)
			}
			imported := c.value(t)
			bound := runIn(t, imported, display)
			if b, ok := imported.LowerBounds[bound.ID]; !ok || b != imported.Seq || len(imported.LowerBounds) != 1 ||
				bound.Seq != 0 || !bound.Held || bound.Status != cievidence.RunQueued || !bound.StartedAt.IsZero() || !bound.CompletedAt.IsZero() ||
				imported.Ledger.Changes != before.Ledger.Changes+1 || imported.hasLiveGuard() || len(imported.LastFull) != 0 {
				t.Fatalf("the display did not establish a distinct held queued lower bound at one version: run %+v, source %+v", bound, imported)
			}
			revision := c.next(t, "the revision of the display import")
			if revision.Complete || len(revision.Record.CheckRuns) != 1 {
				t.Fatalf("the display revision carries %+v, want only the known run, not complete", revision)
			}
			known := revisionRun(t, revision, running)
			assertEvidenceAsk(t, c.r.store, display, true)

			snapshot := c.r.snapshot(t, c.head)
			if !snapshot.activatedBy(snapshot.sent) || len(snapshot.owed()) != 0 {
				t.Fatal("source confirmation needs an activated head with prior revisions drained")
			}
			published := c.r.streamLastSeq(t)
			queued := display
			queued.Status = "queued"
			full := evidenceRun(queued)
			if order := cievidence.CompareRun(bound, full); order != cievidence.Equal {
				t.Fatalf("the queued confirmation compares %s, want Equal at the display's visible rank", order)
			}
			observeEvidence(t, c.r.store, queued)
			confirmed := c.next(t, "the revision of the first source confirmation")
			source := c.value(t)
			if source.Seq <= imported.Seq || source.Ledger.Changes != imported.Ledger.Changes+1 || c.r.streamLastSeq(t) != published+1 {
				t.Fatalf("source confirmation changed sequence %d to %d, changes %d to %d; want exactly one version and revision",
					imported.Seq, source.Seq, imported.Ledger.Changes, source.Ledger.Changes)
			}
			if run := revisionRun(t, confirmed, queued); !reflect.DeepEqual(run, full) || !reflect.DeepEqual(runIn(t, source, queued), full) {
				t.Fatalf("source confirmation carries %+v, want the full queued source %+v", run, full)
			}
			if len(source.LowerBounds) != 0 || !reflect.DeepEqual(source.Guards, imported.Guards) ||
				!reflect.DeepEqual(source.LastFull, imported.LastFull) || !reflect.DeepEqual(revisionRun(t, confirmed, running), known) {
				t.Fatalf("source confirmation changed more than the display's provenance and row: bounds %+v, guards %+v, retained %+v",
					source.LowerBounds, source.Guards, source.LastFull)
			}
			if confirmed.Complete || source.AskReason == "" || source.AskReason != imported.AskReason {
				t.Fatalf("a webhook discharged the read: complete %t, ask %q (was %q)", confirmed.Complete, source.AskReason, imported.AskReason)
			}
			assertEvidenceAsk(t, c.r.store, queued, true)

			for _, what := range []string{"the first source duplicate", "the second source duplicate"} {
				observeEvidence(t, c.r.store, queued)
				after := c.r.snapshot(t, c.head)
				if after.sourceSeq() != source.Seq || !reflect.DeepEqual(after.source, source) ||
					len(after.owed()) != 0 || c.r.streamLastSeq(t) != published+1 {
					t.Fatalf("%s changed the source or revisions; want zero versions and revisions: before %+v, after %+v", what, source, after.source)
				}
				assertEvidenceAsk(t, c.r.store, queued, true)
			}
		})

		c := newCarriedRig(t)
		running := c.running(t)
		observeEvidence(t, c.r.store, running)
		c.next(t, "the revision of the run in progress")
		before := c.value(t)
		unknown := running
		unknown.CheckRunID, unknown.CheckName = running.CheckRunID+1, "unknown"
		if err := c.main.Record(t.Context(), unknown); err != nil {
			t.Fatal(err)
		}
		if rewritten, err := c.r.store.bridgeBeforeClaim(c.key); err != nil || !rewritten {
			t.Fatalf("the claim's bridge of the unknown run's display answered %t, %v", rewritten, err)
		}
		imported := c.value(t)
		bound := runIn(t, imported, unknown)
		if b, ok := imported.LowerBounds[bound.ID]; !ok || b != imported.Seq || bound.Seq != 0 || !bound.Held || bound.Status != cievidence.RunQueued ||
			!bound.StartedAt.IsZero() || imported.Ledger.Changes != before.Ledger.Changes+1 {
			t.Fatalf("the display imported %+v with bound %d (at %d), %d changes (was %d); want a held queued lower bound with no time at one version",
				bound, imported.LowerBounds[bound.ID], imported.Seq, imported.Ledger.Changes, before.Ledger.Changes)
		}
		revision := c.next(t, "the revision of the import")
		if len(revision.Record.CheckRuns) != 1 || revision.Complete {
			t.Fatalf("the import's revision carries %+v, complete %t; want the known run alone, not complete", revision.Record.CheckRuns, revision.Complete)
		}
		revisionRun(t, revision, running)
		if check := c.record(t).Checks[unknown.CheckName]; check.Status != "queued" {
			t.Fatalf("the restored record projects the unknown run %+v, want queued", check)
		}

		if err := c.main.Record(t.Context(), unknown); err != nil {
			t.Fatal(err)
		}
		if _, err := c.r.store.bridgeBeforeClaim(c.key); err != nil {
			t.Fatal(err)
		}
		if again := c.value(t); again.Ledger.Changes != imported.Ledger.Changes || again.LowerBounds[bound.ID] != imported.Seq {
			t.Fatalf("the display again committed %d changes (was %d) or moved its bound to %d", again.Ledger.Changes, imported.Ledger.Changes, again.LowerBounds[bound.ID])
		}

		read := evidenceRun(unknown)
		if _, _, err := c.r.writer.RecordAnswer(t.Context(), cievidence.ReadAnswer{Head: c.head, Read: cievidence.ReadPoint{Boundary: imported.Seq, ReadAt: evidenceReadTime()},
			CheckRuns: []cievidence.CheckRun{evidenceRun(running), read}}); err != nil {
			t.Fatal(err)
		}
		confirmed := c.next(t, "the revision of the read")
		if run := revisionRun(t, confirmed, unknown); run.Status != cievidence.RunInProgress || run.Held || !confirmed.Complete {
			t.Fatalf("the read's revision carries %+v, complete %t; want the run whole and the revision complete", run, confirmed.Complete)
		}
		if read := c.value(t); len(read.LowerBounds) != 0 {
			t.Fatalf("the read left the lower bounds %+v", read.LowerBounds)
		}
	})

	t.Run("expiry clears retained rows and bridge provenance", func(t *testing.T) {
		c := newCarriedRig(t)
		running := c.running(t)
		observeEvidence(t, c.r.store, running)
		c.next(t, "the full source revision")
		completed := running
		completed.Status, completed.Conclusion = "completed", "success"
		completed.CompletedAt, completed.ObservedAt = running.StartedAt, running.StartedAt
		if err := c.main.Record(t.Context(), completed); err != nil {
			t.Fatal(err)
		}
		if _, err := c.r.store.bridgeBeforeClaim(c.key); err != nil {
			t.Fatal(err)
		}
		c.next(t, "the sparse completion revision")
		unknown := running
		unknown.CheckRunID, unknown.CheckName = running.CheckRunID+1, "unknown"
		if err := c.main.Record(t.Context(), unknown); err != nil {
			t.Fatal(err)
		}
		if _, err := c.r.store.bridgeBeforeClaim(c.key); err != nil {
			t.Fatal(err)
		}
		c.next(t, "the unknown display revision")
		before := c.value(t)
		if len(before.LastFull) != 1 || len(before.LowerBounds) != 1 {
			t.Fatalf("the expiry setup lacks retained state: rows %d, bounds %d", len(before.LastFull), len(before.LowerBounds))
		}
		stream, err := c.r.js.Stream(t.Context(), evidenceStream)
		if err != nil {
			t.Fatal(err)
		}
		if err := stream.Purge(t.Context(), jetstream.WithPurgeSubject(evidenceFilter(c.head))); err != nil {
			t.Fatal(err)
		}
		fresh := sharedRun(t, sharedAppB, running.CheckRunID+2, "success")
		fresh.Number, fresh.CheckName = "", "fresh"
		observeEvidence(t, c.r.store, fresh)
		recreated := c.next(t, "the recreated series revision")
		after := c.value(t)
		if before.Series == after.Series || len(after.LastFull) != 0 || len(after.LowerBounds) != 0 {
			t.Fatal("the recreated series retained prior-series full rows or provenance")
		}
		if recreated.Complete || len(recreated.Record.CheckRuns) != 1 {
			t.Fatalf("the recreated series exposes expired history: %+v", recreated)
		}
		revisionRun(t, recreated, fresh)
	})
}

// carriedRig adds the old-build writer and durable to the existing revision rig.
type carriedRig struct {
	r       *revisionRig
	main    *Store
	head    cievidence.Head
	key     string
	durable jetstream.Consumer
}

func newCarriedRig(t *testing.T) *carriedRig {
	t.Helper()
	r := newRevisionRig(t, evidenceBucketConfig())
	r.makeStream(t, nil)
	durable := r.durable(t)
	r.startLoop(t, r.store, RevisionLoopConfig{Revisions: r.js, Send: true})
	o := capturedEvidenceRun(t)
	return &carriedRig{r: r, main: openStore(t, r.conn), head: evidenceHead(o),
		key: Key(o.Owner, o.Repo, o.Number, o.SHA), durable: durable}
}

// running is the captured run in progress, whole, with an output.
func (c *carriedRig) running(t *testing.T) contracts.CIObservation {
	t.Helper()
	o := capturedRunAt(t, "in_progress")
	o.OutputTitle, o.OutputSummary = "carried", "the output of the run in progress"
	return o
}

// next takes the next revision the durable delivers and waits until the head owes none.
func (c *carriedRig) next(t *testing.T, what string) cievidence.Revision {
	t.Helper()
	got := c.r.receive(t, c.durable, 1)[0].revision
	c.r.awaitSnapshot(t, c.head, what+" acknowledged", func(snap headSnapshot) bool { return len(snap.owed()) == 0 })
	return got
}

// value is the head's source series as the stream's leader holds it.
func (c *carriedRig) value(t *testing.T) evidenceValue {
	t.Helper()
	return c.r.snapshot(t, c.head).source
}

// record is the pull request's record of the head.
func (c *carriedRig) record(t *testing.T) State {
	t.Helper()
	o := capturedEvidenceRun(t)
	return getState(t, c.r.store, o.Owner, o.Repo, o.Number, o.SHA)
}

// revisionRun is revision's run of o, failing t where it carries none.
func revisionRun(t *testing.T, revision cievidence.Revision, o contracts.CIObservation) cievidence.CheckRun {
	t.Helper()
	for _, run := range revision.Record.CheckRuns {
		if run.ID == int64(o.CheckRunID) {
			return run
		}
	}
	t.Fatalf("the revision %d carries no run %d: %+v", revision.Seq, o.CheckRunID, revision.Record.CheckRuns)
	return cievidence.CheckRun{}
}
