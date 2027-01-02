package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

const retroAct = "Dispatch shows LEGION-100 retro, so LEGION-100 is accepted."

const (
	byPerson = "alice"
	byDaemon = "daemon"
)

func ancestorEvent(seq int64, status string, changed bool, by string) intake.DispatchIssue {
	fact := intake.DispatchIssue{Key: basisAncestor, Type: "issue.updated", Seq: seq, Status: status, Title: "ancestor", Rank: "T",
		HandedOver: true, ResolvedRepo: "sjawhar/legion", StatusChanged: changed}
	if changed && status == record.DoneStatus {
		fact.Type = "issue.closed"
	}
	if by == byDaemon {
		fact.DaemonActor = true
	} else {
		fact.PersonActor = by
	}
	return fact
}

func ancestorRecorded(t *testing.T, pool *pgxpool.Pool, status string, seq int64) {
	t.Helper()
	ancestor := issueRecord(t, pool, basisAncestor)
	ancestor.DispatchStatus, ancestor.LastDispatchSeq = status, seq
	seedIssue(t, pool, *ancestor)
}

func stillWaits(t *testing.T, pool *pgxpool.Pool, what string) {
	t.Helper()
	if gate := gatesOf(t, pool, gatedRoot)[record.DesignStepSpec]; !gate.PendingOnBasis() || record.GateOpen(gate) {
		t.Fatalf("the spec step after %s = %#v, want it still waiting on ask-100", what, gate)
	}
	if got := noticesOfKind(t, pool, gatedRoot, "basis-ended"); len(got) != 0 {
		t.Fatalf("basis-ended notices after %s = %#v, want none", what, got)
	}
}

func TestTheDaemonsOwnRetroIsNoCue(t *testing.T) {
	t.Parallel()
	pool, engine, _ := registeredPending(t)
	ancestorRecorded(t, pool, "in_progress", 12)
	seeds := len(pendingSeeds(t, pool, gatedRoot))

	applyMirrored(t, pool, engine, "daemon-retro", ancestorEvent(13, "retro", true, byDaemon))

	stillWaits(t, pool, "the daemon's own retro")
	if got := len(pendingSeeds(t, pool, gatedRoot)); got != seeds {
		t.Fatalf("pending-basis seeds after the daemon's own retro = %d, want the %d before it: a sign_off's write ahead is no cue", got, seeds)
	}
}

func TestAPersonsRetroThatSupersedesAnUnappliedStatusEndsTheWaitAtItsEvent(t *testing.T) {
	t.Parallel()
	pool, engine, _ := registeredPending(t)
	ancestorRecorded(t, pool, "retro", 12)
	copyReading(t, pool, basisAncestor, "retro", 12)
	seeds := len(pendingSeeds(t, pool, gatedRoot))

	applyMirrored(t, pool, engine, "person-retro", ancestorEvent(14, "retro", true, byPerson))

	ended(t, pool, retroAct)
	if got := len(pendingSeeds(t, pool, gatedRoot)); got != seeds {
		t.Fatalf("pending-basis seeds after the person's retro = %d, want the %d before it: the event ended the wait itself", got, seeds)
	}
}

func TestAnOlderStatusChangeUnderANewerRecordDefersToTheSeed(t *testing.T) {
	t.Parallel()
	pool, engine, apply := registeredPending(t)
	ancestorRecorded(t, pool, "retro", 16)
	copyReading(t, pool, basisAncestor, "retro", 16)
	seeds := pendingSeeds(t, pool, gatedRoot)

	applyMirrored(t, pool, engine, "late-retro", ancestorEvent(14, "retro", true, byPerson))

	stillWaits(t, pool, "the person's retro at seq 14 under the record's seq 16")
	if queued := pendingSeeds(t, pool, gatedRoot); len(queued) != len(seeds)+1 || queued[len(queued)-1] != theSeed {
		t.Fatalf("pending-basis seeds after the late retro = %#v, want the %d before it and the cue's %#v", queued, len(seeds), theSeed)
	}

	apply("late-retro-seed", seedRead(requestOpen(), intake.AncestorRead{Status: "retro", HandedOver: true}))
	ended(t, pool, retroAct)
}

func TestAListingAtTheEventsSequenceStillLetsItsRetroEndTheWait(t *testing.T) {
	t.Parallel()
	pool, engine, _ := registeredPending(t)
	ancestorRecorded(t, pool, "retro", 14)
	copyReading(t, pool, basisAncestor, "retro", 14)
	seeds := len(pendingSeeds(t, pool, gatedRoot))

	applyMirrored(t, pool, engine, "person-retro", ancestorEvent(14, "retro", true, byPerson))

	ended(t, pool, retroAct)
	if got := len(pendingSeeds(t, pool, gatedRoot)); got != seeds {
		t.Fatalf("pending-basis seeds after the person's retro = %d, want the %d before it", got, seeds)
	}
}

func TestACopyAheadOfTheRecordKeepsAPersonsDoneOnTheSeedPath(t *testing.T) {
	t.Parallel()
	pool, engine, _ := registeredPending(t)
	ancestorRecorded(t, pool, "retro", 12)
	copyReading(t, pool, basisAncestor, "retro", 15)
	seeds := pendingSeeds(t, pool, gatedRoot)

	applyMirrored(t, pool, engine, "person-done", ancestorEvent(13, record.DoneStatus, true, byPerson))

	stillWaits(t, pool, "the person's done under the copy's later retro")
	if queued := pendingSeeds(t, pool, gatedRoot); len(queued) != len(seeds)+1 || queued[len(queued)-1] != theSeed {
		t.Fatalf("pending-basis seeds after the person's done = %#v, want the %d before it and the cue's %#v", queued, len(seeds), theSeed)
	}
}

func TestADoneOrAnEditUnderACopysLaterRetroEndsNoWaitAtItsEvent(t *testing.T) {
	t.Parallel()
	edit := ancestorEvent(13, record.DoneStatus, false, byPerson)
	edit.Title = "ancestor renamed"
	for _, tc := range []struct {
		name     string
		recorded string
		event    intake.DispatchIssue
	}{
		{name: "a person's changed done, the record at work", recorded: "in_progress", event: ancestorEvent(13, record.DoneStatus, true, byPerson)},
		{name: "a person's changed done, no record", event: ancestorEvent(13, record.DoneStatus, true, byPerson)},
		{name: "a person's edit of a done issue, the record done", recorded: record.DoneStatus, event: edit},
		{name: "a person's edit of a done issue, no record", event: edit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var pool *pgxpool.Pool
			var engine *Engine
			if tc.recorded != "" {
				pool, engine, _ = registeredPending(t)
				ancestorRecorded(t, pool, tc.recorded, 12)
			} else {
				pool, engine = migratedPool(t), testEngine(config.DesignGateRootIssues, nil)
				seedGatedTree(t, pool)
				applyFacts(t, pool, engine)("register-pending", onBasis(pendingBasis(), 6))
				if gate := gatesOf(t, pool, gatedRoot)[record.DesignStepSpec]; !gate.PendingOnBasis() {
					t.Fatalf("the spec step after the pending registration on an ancestor the daemon does not record = %#v, want it pending", gate)
				}
			}
			copyReading(t, pool, basisAncestor, "retro", 15)
			seeds := pendingSeeds(t, pool, gatedRoot)

			applyMirrored(t, pool, engine, tc.name, tc.event)

			stillWaits(t, pool, tc.name+" under the copy's later retro")
			if queued := pendingSeeds(t, pool, gatedRoot); len(queued) != len(seeds)+1 || queued[len(queued)-1] != theSeed {
				t.Fatalf("pending-basis seeds after %s = %#v, want the %d before it and the cue's %#v", tc.name, queued, len(seeds), theSeed)
			}
		})
	}
}

func TestAnUnchangedSeedReadIsSpent(t *testing.T) {
	t.Parallel()
	pool, _, apply := registeredPending(t)
	read := seedRead(requestOpen(), ancestorAtWork)
	const id = "seed-read-at-work"

	if got := apply(id, read); got.Duplicate || got.Unspent {
		t.Fatalf("the seed's read of the ancestor at work = %+v, want a fact applied and spent", got)
	}
	if got := apply(id, read); !got.Duplicate {
		t.Fatalf("the same read again = %+v, want a duplicate", got)
	}
	stillWaits(t, pool, "the two reads of the ancestor at work")
}
