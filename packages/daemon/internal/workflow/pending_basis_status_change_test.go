package workflow

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

const retroAct = "Dispatch shows LEGION-100 retro, so LEGION-100 is accepted."

const (
	byPerson  = "alice"
	bySession = "session-outside"
	byDaemon  = "daemon"
)

func ancestorEvent(seq int64, status string, changed bool, by string) intake.DispatchIssue {
	fact := intake.DispatchIssue{Key: basisAncestor, Type: "issue.updated", Seq: seq, Status: status, Title: "ancestor", Rank: "T",
		HandedOver: true, ResolvedRepo: "sjawhar/legion", StatusChanged: changed}
	if changed && status == record.DoneStatus {
		fact.Type = "issue.closed"
	}
	switch by {
	case byDaemon:
		fact.DaemonActor = true
	case bySession:
		fact.ActorSession = bySession
	default:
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

func setBacksOn(t *testing.T, pool *pgxpool.Pool) []record.StatusWrite {
	t.Helper()
	var writes []record.StatusWrite
	for _, row := range issueOutboxOf(t, pool, basisAncestor, string(record.OutboxKindDispatchStatus)) {
		var write record.StatusWrite
		if err := json.Unmarshal(row.payload, &write); err != nil {
			t.Fatalf("decode a status row of %s: %v", basisAncestor, err)
		}
		if write.Kind == record.ReassertStatusRow {
			writes = append(writes, write)
		}
	}
	return writes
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

func sessionRetroSetBack(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
	t.Helper()
	ancestorRecorded(t, pool, "in_progress", 11)
	applyMirrored(t, pool, engine, "session-retro", ancestorEvent(12, "retro", true, bySession))
	if got, want := setBacksOn(t, pool), []record.StatusWrite{record.ReassertStatusWrite("in_progress", "retro", 12)}; !slices.Equal(got, want) {
		t.Fatalf("set-backs of %s after the session's retro = %+v, want %+v", basisAncestor, got, want)
	}
	stillWaits(t, pool, "the session's retro")
}

func spent(t *testing.T, pool *pgxpool.Pool, id string) bool {
	t.Helper()
	var marked bool
	if err := pool.QueryRow(t.Context(), `select exists (select 1 from processed_events where source = 'api' and event_id = $1)`, id).Scan(&marked); err != nil {
		t.Fatalf("read the mark of %s: %v", id, err)
	}
	return marked
}

func TestAStatusChangeAfterASetBackRetiresItSoAPersonsRetroEndsTheWaitAtItsEvent(t *testing.T) {
	t.Parallel()
	pool, engine, _ := registeredPending(t)
	sessionRetroSetBack(t, pool, engine)
	seeds := len(pendingSeeds(t, pool, gatedRoot))

	applyMirrored(t, pool, engine, "person-in-progress", ancestorEvent(13, "in_progress", true, byPerson))
	if left := setBacksOn(t, pool); len(left) != 0 {
		t.Fatalf("set-backs of %s after the person's in_progress at seq 13 = %+v, want none: the change supersedes the set-back of seq 12", basisAncestor, left)
	}
	stillWaits(t, pool, "the person's in_progress")
	ancestorRecorded(t, pool, "in_progress", 13)

	applyMirrored(t, pool, engine, "person-retro", ancestorEvent(14, "retro", true, byPerson))
	ended(t, pool, retroAct)
	if got := len(pendingSeeds(t, pool, gatedRoot)); got != seeds {
		t.Fatalf("pending-basis seeds after the person's retro = %d, want the %d before it: the event ended the wait itself", got, seeds)
	}
}

func TestALaterSessionsStatusChangeRetiresTheEarlierSetBackAndKeepsItsOwn(t *testing.T) {
	t.Parallel()
	pool, engine, _ := registeredPending(t)
	sessionRetroSetBack(t, pool, engine)

	later := ancestorEvent(13, "needs_review", true, bySession)
	later.ActorSession = "session-outside-later"
	applyMirrored(t, pool, engine, "session-needs-review", later)

	if got, want := setBacksOn(t, pool), []record.StatusWrite{record.ReassertStatusWrite("in_progress", "needs_review", 13)}; !slices.Equal(got, want) {
		t.Fatalf("set-backs of %s after the session's needs_review at seq 13 = %+v, want %+v: the change retires the set-back of seq 12 and is set back itself", basisAncestor, got, want)
	}
	stillWaits(t, pool, "the session's needs_review")
}

func TestAnEditTheDaemonsChangeOrTheSetBacksOwnEventRetireNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		event intake.DispatchIssue
	}{
		{name: "title-edit", event: func() intake.DispatchIssue {
			edit := ancestorEvent(13, "retro", false, byPerson)
			edit.Title = "ancestor renamed"
			return edit
		}()},
		{name: "daemon-status-change", event: ancestorEvent(13, "in_progress", true, byDaemon)},
		{name: "equal-sequence-replay", event: ancestorEvent(12, "retro", true, bySession)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine, _ := registeredPending(t)
			sessionRetroSetBack(t, pool, engine)
			before := setBacksOn(t, pool)

			applyMirrored(t, pool, engine, tc.name, tc.event)

			if got := setBacksOn(t, pool); !slices.Equal(got, before) {
				t.Fatalf("set-backs of %s after the event = %+v, want %+v: it supersedes nothing", basisAncestor, got, before)
			}
			stillWaits(t, pool, tc.name)
		})
	}

	t.Run("sequence-zero-legacy-row", func(t *testing.T) {
		t.Parallel()
		pool, engine, _ := registeredPending(t)
		ancestorRecorded(t, pool, "retro", 12)
		copyReading(t, pool, basisAncestor, "retro", 12)
		legacy := record.ReassertStatusWrite("in_progress", "retro", 0)
		seedOutboxRow(t, pool, basisAncestor, legacy)

		applyMirrored(t, pool, engine, "person-in-progress", ancestorEvent(13, "in_progress", true, byPerson))
		if got := setBacksOn(t, pool); !slices.Equal(got, []record.StatusWrite{legacy}) {
			t.Fatalf("set-backs of %s after the person's in_progress = %+v, want the legacy row %+v: a row with no sequence is retired by nothing", basisAncestor, got, legacy)
		}
		ancestorRecorded(t, pool, "in_progress", 13)
		applyMirrored(t, pool, engine, "person-retro", ancestorEvent(14, "retro", true, byPerson))
		stillWaits(t, pool, "the person's retro over the legacy set-back")
	})

	t.Run("daemon-retro", func(t *testing.T) {
		t.Parallel()
		pool, engine, _ := registeredPending(t)
		ancestorRecorded(t, pool, "in_progress", 12)
		routes := record.ReassertStatusWrite("in_progress", "retro", 12)
		seedOutboxRow(t, pool, basisAncestor, routes)
		seeds := len(pendingSeeds(t, pool, gatedRoot))

		applyMirrored(t, pool, engine, "daemon-retro", ancestorEvent(13, "retro", true, byDaemon))

		stillWaits(t, pool, "the daemon's own retro")
		if got := len(pendingSeeds(t, pool, gatedRoot)); got != seeds {
			t.Fatalf("pending-basis seeds after the daemon's own retro = %d, want the %d before it: a sign_off's write ahead is no cue", got, seeds)
		}
		if got := setBacksOn(t, pool); !slices.Equal(got, []record.StatusWrite{routes}) {
			t.Fatalf("set-backs of %s after the daemon's own retro = %+v, want the route's %+v", basisAncestor, got, routes)
		}
	})
}

func TestAPersonsRetroThatSupersedesAnUnappliedStatusEndsTheWaitAtItsEvent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		setBack bool
	}{
		{name: "no-set-back"},
		{name: "pending-set-back", setBack: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine, _ := registeredPending(t)
			ancestorRecorded(t, pool, "retro", 12)
			copyReading(t, pool, basisAncestor, "retro", 12)
			if tc.setBack {
				seedOutboxRow(t, pool, basisAncestor, record.ReassertStatusWrite("in_progress", "retro", 12))
			}
			seeds := len(pendingSeeds(t, pool, gatedRoot))

			applyMirrored(t, pool, engine, "person-retro", ancestorEvent(14, "retro", true, byPerson))

			if left := setBacksOn(t, pool); len(left) != 0 {
				t.Fatalf("set-backs of %s after the person's retro at seq 14 = %+v, want none", basisAncestor, left)
			}
			ended(t, pool, retroAct)
			if got := len(pendingSeeds(t, pool, gatedRoot)); got != seeds {
				t.Fatalf("pending-basis seeds after the person's retro = %d, want the %d before it: the event ended the wait itself", got, seeds)
			}
		})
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
	seedOutboxRow(t, pool, basisAncestor, record.ReassertStatusWrite("in_progress", "retro", 12))
	seeds := len(pendingSeeds(t, pool, gatedRoot))

	applyMirrored(t, pool, engine, "person-retro", ancestorEvent(14, "retro", true, byPerson))

	if left := setBacksOn(t, pool); len(left) != 0 {
		t.Fatalf("set-backs of %s after the person's retro at seq 14 = %+v, want none", basisAncestor, left)
	}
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
	seedOutboxRow(t, pool, basisAncestor, record.ReassertStatusWrite("in_progress", "retro", 12))
	seeds := pendingSeeds(t, pool, gatedRoot)

	applyMirrored(t, pool, engine, "person-done", ancestorEvent(13, record.DoneStatus, true, byPerson))

	if left := setBacksOn(t, pool); len(left) != 0 {
		t.Fatalf("set-backs of %s after the person's done at seq 13 = %+v, want none", basisAncestor, left)
	}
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

func TestASeedReadUnderASetBackIsLeftUnspentAndJudgedAgain(t *testing.T) {
	t.Parallel()
	t.Run("a read under the set-back, judged again once the set-back is gone", func(t *testing.T) {
		t.Parallel()
		pool, engine, apply := registeredPending(t)
		sessionRetroSetBack(t, pool, engine)
		read := seedRead(requestOpen(), intake.AncestorRead{Status: "retro", HandedOver: true})
		const id = "seed-read-retro"

		if got := apply(id, read); got.Duplicate || !got.Unspent {
			t.Fatalf("the seed's read of retro under the set-back = %+v, want a fact applied and left unspent", got)
		}
		stillWaits(t, pool, "the seed's read under the set-back")
		if spent(t, pool, id) {
			t.Fatalf("the fact %s is marked applied after its read changed nothing under the set-back, want its mark forgotten", id)
		}

		seedRecord(t, pool, func(tx pgx.Tx) error { return record.NewStore().DropStatusWrites(t.Context(), tx, basisAncestor) })
		if got := apply(id, read); got.Duplicate || got.Unspent {
			t.Fatalf("the same read once the set-back is gone = %+v, want it judged again and spent", got)
		}
		ended(t, pool, retroAct)
		if got := apply(id, read); !got.Duplicate {
			t.Fatalf("the same read a third time = %+v, want a duplicate: the read that ended the wait is spent", got)
		}
		ended(t, pool, retroAct)
	})

	t.Run("an unchanged read with no set-back", func(t *testing.T) {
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
	})
}
