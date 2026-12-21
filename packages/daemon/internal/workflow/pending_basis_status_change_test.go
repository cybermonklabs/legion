package workflow

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// retroAct is the act that ends a step's wait on LEGION-100's request where Dispatch shows
// LEGION-100 in retro, at the seed's read (judgeBasisRead) or at an event no session made
// (endPendingOnLeave).
const retroAct = "Dispatch shows LEGION-100 retro, so LEGION-100 is accepted."

// Who makes an event of LEGION-100's issue in these tests (ancestorEvent): a person, a person
// writing with a person-scoped token, whose event names the token's session and carries
// by_person, a session that has no Dispatch status authority on the running root, or the
// daemon.
const (
	byPerson        = "alice"
	byPersonsBearer = "ses-alices-token"
	bySession       = "session-outside"
	byDaemon        = "daemon"
)

// ancestorEvent is the event of LEGION-100's issue at seq showing status, as the decoder makes it
// of the event Dispatch writes: changed says the event's changed list holds status
// (intake.DispatchIssue.StatusChanged), which makes a done an issue.closed, and by says who made it
// (byPerson, byPersonsBearer, bySession, byDaemon).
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
	case byPersonsBearer:
		fact.ActorSession, fact.PersonScoped = byPersonsBearer, true
	default:
		fact.PersonActor = by
	}
	return fact
}

// ancestorRecorded writes the status LEGION-100's record last took from Dispatch, at seq, as
// admission's observation (admit's recordObservation) or a boot listing records it: applyMirrored
// applies an event with no admission behind the engine.
func ancestorRecorded(t *testing.T, pool *pgxpool.Pool, status string, seq int64) {
	t.Helper()
	ancestor := issueRecord(t, pool, basisAncestor)
	ancestor.DispatchStatus, ancestor.LastDispatchSeq = status, seq
	seedIssue(t, pool, *ancestor)
}

// setBacksOn is every set-back of LEGION-100 still in the outbox (record.ReassertStatusRow),
// oldest first.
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

// stillWaits fails t unless LEGION-208's spec step still waits on ask-100 after what, with no
// basis-ended notice written.
func stillWaits(t *testing.T, pool *pgxpool.Pool, what string) {
	t.Helper()
	if gate := gatesOf(t, pool, gatedRoot)[record.DesignStepSpec]; !gate.PendingOnBasis() || record.GateOpen(gate) {
		t.Fatalf("the spec step after %s = %#v, want it still waiting on ask-100", what, gate)
	}
	if got := noticesOfKind(t, pool, gatedRoot, "basis-ended"); len(got) != 0 {
		t.Fatalf("basis-ended notices after %s = %#v, want none", what, got)
	}
}

// sessionRetroSetBack applies a session's retro of LEGION-100 at seq 12, with its changed list, over
// the record's in_progress at seq 11: this foreign root write queues a
// set-back over retro observed at seq 12, and the step's wait stands.
func sessionRetroSetBack(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
	t.Helper()
	ancestorRecorded(t, pool, "in_progress", 11)
	applyMirrored(t, pool, engine, "session-retro", ancestorEvent(12, "retro", true, bySession))
	if got, want := setBacksOn(t, pool), []record.StatusWrite{record.ReassertStatusWrite("in_progress", "retro", 12)}; !slices.Equal(got, want) {
		t.Fatalf("set-backs of %s after the session's retro = %+v, want %+v", basisAncestor, got, want)
	}
	stillWaits(t, pool, "the session's retro")
}

// spent says whether the fact under id is marked applied, as applyFacts marks it (source api).
func spent(t *testing.T, pool *pgxpool.Pool, id string) bool {
	t.Helper()
	var marked bool
	if err := pool.QueryRow(t.Context(), `select exists (select 1 from processed_events where source = 'api' and event_id = $1)`, id).Scan(&marked); err != nil {
		t.Fatalf("read the mark of %s: %v", id, err)
	}
	return marked
}

// A person's status change after a session's write the daemon sets back retires that set-back in
// the change's own transaction (retireSupersededSetBacks), as the outbox would finish it without
// writing (the daemon's setBackOwed): the set-back undoes the session's write at seq 12, and the
// person's in_progress at seq 13 came after it. The in_progress is no leave, so the wait stands.
// The person's retro at seq 14 then finds no set-back over retro, and the copy of Dispatch showing
// it, so it ends the wait at its own event, with one basis-ended notice and no seed, though the
// status lane that held the set-back never ran. A person writing with a person-scoped token is a
// person here too, though the event names the token's session: neither move is set back.
func TestAStatusChangeAfterASetBackRetiresItSoAPersonsRetroEndsTheWaitAtItsEvent(t *testing.T) {
	t.Parallel()
	for _, person := range []string{byPerson, byPersonsBearer} {
		t.Run(person, func(t *testing.T) {
			t.Parallel()
			pool, engine, _ := registeredPending(t)
			sessionRetroSetBack(t, pool, engine)
			seeds := len(pendingSeeds(t, pool, gatedRoot))

			applyMirrored(t, pool, engine, "person-in-progress", ancestorEvent(13, "in_progress", true, person))
			if left := setBacksOn(t, pool); len(left) != 0 {
				t.Fatalf("set-backs of %s after the person's in_progress at seq 13 = %+v, want none: the change supersedes the set-back of seq 12", basisAncestor, left)
			}
			stillWaits(t, pool, "the person's in_progress")
			ancestorRecorded(t, pool, "in_progress", 13)

			applyMirrored(t, pool, engine, "person-retro", ancestorEvent(14, "retro", true, person))
			ended(t, pool, retroAct)
			if got := len(pendingSeeds(t, pool, gatedRoot)); got != seeds {
				t.Fatalf("pending-basis seeds after the person's retro = %d, want the %d before it: the event ended the wait itself", got, seeds)
			}
		})
	}
}

// A later session's status change supersedes the set-back of an earlier session's write and is
// set back in turn: after one session's retro at seq 12, set back over retro, a second session,
// which also holds no claim in LEGION-100's tree, writes needs_review at seq 13. The event retires
// the set-back observed at seq 12 in its own transaction (retireSupersededSetBacks), and the
// daemon sets the second session's root write back too, so the outbox holds one
// set-back, over needs_review and observed at seq 13. The wait stands.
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

// Nothing but a status change of anyone but the daemon, after the write a set-back undoes, retires
// that set-back, and while it stands a person's retro accepts nothing. Each case queues the
// session's set-back over retro at seq 12 first (or, for the legacy row, a set-back with no
// sequence), applies its event, and holds the set-back and the wait as they stood: a person's edit
// of the title, which carries no changed list; the daemon's own status change; the session's own
// event at seq 12 delivered again; and a person's status change over a set-back with no sequence,
// after which the person's changed retro still ends nothing. The daemon's own changed retro of an
// issue its record holds in the workflow and not accepted, a sign_off's write ahead of its fact,
// ends nothing and queues no seed (signOffWriteAhead), its changed list notwithstanding, and it
// retires the route's set-back of that write neither.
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
		// The sign_off route's set-back, queued before its write over the sequence the request was
		// fenced on (api's queueSetBack).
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

// A person's changed retro ends the wait at its own event even where the record already holds
// retro from an earlier event, at seq 12, because the status event between them, the daemon's own
// write at seq 13, has not been applied: the copy of Dispatch shows the retro at seq 14, and the
// event is at least as new as the record. The end is one basis-ended notice and queues no seed.
// With a set-back observed at seq 12 still queued, the event retires it first, and the wait ends
// all the same.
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

// A person's changed retro at seq 14 delivered after the record and the copy of Dispatch took a
// retro at seq 16 ends nothing at its event: an older or replayed change defers to the seed, as an
// event without a changed list does. It queues one seed, and that seed's read of Dispatch showing
// retro, which no set-back covers, ends the wait. Were the event's sequence not held to the
// record's, the wait would end at the event.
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

// A boot listing can record a person's retro at its event's own sequence before the event arrives:
// the record and the copy of Dispatch hold retro at seq 14. The event at seq 14, with its changed
// list, still retires the session's set-back observed at seq 12 and ends the wait at itself, since
// its sequence is at least the record's.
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

// A person's changed done at seq 13 arrives where a boot listing has put the copy of Dispatch ahead
// of the record, at a later session's retro at seq 15 that has no set-back yet, with the record at
// retro from seq 12 and the session's set-back of seq 12 still queued. The done retires that
// set-back, but its own status is no retro the copy shows, so it ends nothing at its event and
// queues one seed: a person's done stays on the seed path, whose verdict names whoever closed the
// request. Were the event's own status not held to the copy's, the wait would end at the event on
// the session's retro.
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

// A person's done stays on the seed path where a later session's retro at seq 15, with no set-back
// yet, has put the copy of Dispatch at retro, whatever the record holds of the ancestor. Each case
// applies a person's event at seq 13 whose own status is done: a changed done over a record at work
// from seq 12, the same done where the daemon records no issue of LEGION-100, an edit of the done
// issue with no changed list over a record of done from seq 12, and the same edit with no record.
// None ends the wait at its event, since its status is no retro the copy shows, and each queues
// one seed, whose verdict names whoever closed the request. Were the event's own status held to
// the copy's only where the record shows the copy's retro, each would end the wait at its event on
// the session's retro.
func TestADoneOrAnEditUnderACopysLaterRetroEndsNoWaitAtItsEvent(t *testing.T) {
	t.Parallel()
	edit := ancestorEvent(13, record.DoneStatus, false, byPerson)
	edit.Title = "ancestor renamed"
	for _, tc := range []struct {
		name string
		// recorded is the status LEGION-100's record last took from Dispatch, at seq 12, "" where the
		// daemon records no issue of LEGION-100.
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
				// registeredPending's registration on an ancestor the daemon does not record.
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

// The seed's read of Dispatch showing retro while the daemon's set-back over retro stands changes
// nothing, and its fact is left unspent (intake.Result.Unspent), so the mark of its id is
// forgotten. Once the set-back is gone, finished by the outbox without writing because a person's
// retro superseded it with an event the stream never delivered, the same read under the same id
// is no duplicate: it is judged again, and ends the wait, once. A read that changes nothing with no
// set-back over the status it read is spent as ever, so the same read again is a duplicate.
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
