package record

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store"
)

// The owner's sign-off is owed to the first move into merging of its generation, on the row of
// the acceptance's place (MarkSignedOff, TakeSignOff). The first take of that generation answers
// it owed and every later one nothing; a take inside a transaction that rolls back leaves the
// sign-off owed; a take at another generation answers nothing and clears it; the place's next
// start clears it, and so does the boot's open of a run no start counted. A sign-off of a place
// with no run is still owed, without fabricating a run, and the next start counts 1 as from none.
// A sign-off the backfill could not prove answers its reason to the first take of its generation
// alone, a rollback leaving it, and a sign-off this release records there makes it owed.
func TestTheSignOffIsOwedToTheFirstMoveIntoMergingOfItsGeneration(t *testing.T) {
	st := migratedStore(t)
	records := NewStore()
	acceptance := TaskPlace{Kind: "step", Position: 5}
	at := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	const architect = "legion-legion-legion-1-architect"
	owed := SignOffTaken{Owed: true}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(t.Context(), tx, records, issueFixture("LEGION-1")))
	})
	raise := func(tx pgx.Tx, issue string, generation uint64, at time.Time) int64 {
		t.Helper()
		place := acceptance.StepPlace("default")
		if previous, found, err := records.LatestRun(t.Context(), tx, issue, place); err != nil {
			t.Fatal(err)
		} else if found && previous.Mark == RunOpen {
			end(t, tx, previous.Ref)
		}
		run, err := records.StartRun(t.Context(), tx, runTask(t, tx, issue, generation, "default"), acceptance,
			runStart(place, architect, at))
		must(t, err)
		return run.Ref.Starts()
	}
	take := func(what string, generation uint64, want SignOffTaken) {
		t.Helper()
		inTx(t, st, func(tx pgx.Tx) {
			got, err := records.TakeSignOff(t.Context(), tx, runTask(t, tx, "LEGION-1", generation, "default"), acceptance)
			if err != nil || got != want {
				t.Fatalf("%s: TakeSignOff at generation %d = %+v, %v; want %+v", what, generation, got, err, want)
			}
		})
	}
	mark := func(generation uint64) {
		t.Helper()
		inTx(t, st, func(tx pgx.Tx) {
			must(t, records.MarkSignedOff(t.Context(), tx, runTask(t, tx, "LEGION-1", generation, "default"), acceptance, at, "read-head"))
		})
	}
	takeRolledBack := func(what string, want SignOffTaken) {
		t.Helper()
		errRolledBack := errors.New("the move's next write failed")
		if err := store.Transact(context.Background(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			got, err := records.TakeSignOff(ctx, tx, runTask(t, tx, "LEGION-1", 1, "default"), acceptance)
			if err != nil || got != want {
				t.Fatalf("%s: the take in the move that rolls back = %+v, %v; want %+v", what, got, err, want)
			}
			return errRolledBack
		}); !errors.Is(err, errRolledBack) {
			t.Fatalf("%s: the move's transaction = %v, want it rolled back by %v", what, err, errRolledBack)
		}
	}

	inTx(t, st, func(tx pgx.Tx) { raise(tx, "LEGION-1", 1, at) })
	take("before any sign-off", 1, SignOffTaken{})
	mark(1)
	takeRolledBack("a sign-off owed", owed)
	take("the move after the rolled-back one", 1, owed)
	take("a second move into merging", 1, SignOffTaken{})

	mark(1)
	take("a move of the next generation", 2, SignOffTaken{})
	take("the sign-off's own generation, after the next one's move", 1, SignOffTaken{})

	// What the backfill writes where the records prove neither owed nor used.
	const reason = "a merger start of this generation is recorded"
	unproved := SignOffTaken{Unproved: reason}
	backfill := func() {
		t.Helper()
		if _, err := st.Pool().Exec(t.Context(), `insert into step_sign_offs (issue, task, kind, place, generation, unproved, signed_at)
			values ('LEGION-1', 'default', 'step', 5, 1, $1, $2)
			on conflict (issue, task, kind, place) do update set generation = 1, unproved = excluded.unproved`, reason, at); err != nil {
			t.Fatal(err)
		}
	}
	backfill()
	takeRolledBack("an unproved sign-off", unproved)
	take("the move after the rolled-back one", 1, unproved)
	take("a second move into merging", 1, SignOffTaken{})
	backfill()
	take("a move of the next generation", 2, SignOffTaken{})
	take("the unproved sign-off's own generation, after the next one's move", 1, SignOffTaken{})
	backfill()
	mark(1)
	take("a move after a sign-off this release records over the unproved one", 1, owed)

	mark(1)
	inTx(t, st, func(tx pgx.Tx) { raise(tx, "LEGION-1", 1, at.Add(time.Hour)) })
	take("a move after the acceptance started again", 1, SignOffTaken{})
	backfill()
	inTx(t, st, func(tx pgx.Tx) { raise(tx, "LEGION-1", 1, at.Add(2*time.Hour)) })
	take("a move after the acceptance started again over an unproved sign-off", 1, SignOffTaken{})

	mark(1)
	if _, err := st.Pool().Exec(t.Context(), `update step_starts set run = 'uncounted'
		where issue = 'LEGION-1' and starts = (select max(starts) from step_starts where issue = 'LEGION-1')`); err != nil {
		t.Fatal(err)
	}
	inTx(t, st, func(tx pgx.Tx) {
		opened, err := records.OpenUncountedStep(t.Context(), tx, runTask(t, tx, "LEGION-1", 1, "default"), acceptance,
			runStart(acceptance.StepPlace("default"), architect, at))
		if err != nil || !opened {
			t.Fatalf("the boot's open of the uncounted acceptance = %t, %v; want it opened", opened, err)
		}
	})
	take("a move after the boot opened the acceptance again", 1, SignOffTaken{})

	other := "LEGION-2"
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(t.Context(), tx, records, issueFixture(other)))
		task := runTask(t, tx, other, 3, "default")
		must(t, records.MarkSignedOff(t.Context(), tx, task, acceptance, at, "read-head"))
		if got, found, err := records.LatestRun(t.Context(), tx, other, acceptance.StepPlace("default")); err != nil || found {
			t.Fatalf("the sign-off of a place with no run fabricated %+v (found %t), %v", got, found, err)
		}
		if taken, err := records.TakeSignOff(t.Context(), tx, task, acceptance); err != nil || taken != owed {
			t.Fatalf("the sign-off of a place with no run = %+v, %v; want it owed", taken, err)
		}
		must(t, records.MarkSignedOff(t.Context(), tx, task, acceptance, at, "read-head"))
		if starts := raise(tx, other, 3, at); starts != 1 {
			t.Fatalf("the next start of that place = %d; want the count 1", starts)
		}
		taken, err := records.TakeSignOff(t.Context(), tx, task, acceptance)
		if err != nil || taken != (SignOffTaken{}) {
			t.Fatalf("a take after that start = %+v, %v; want the sign-off cleared by the start", taken, err)
		}
	})
}

// A sign-off keeps the moment of the fact that made it (MarkSignedOff's at), which SignOffsOf reads
// back with its task, place and generation. A replay of the sign-off at the same generation, at a
// later moment, keeps the first moment, so the acceptance's completion does not move; a sign-off
// of the next generation takes its own moment. The control for the replay is the next
// generation's sign-off, whose later moment is read back, so the first check cannot pass because
// the write never changes the moment at all.
func TestASignOffKeepsTheMomentOfItsFirstFactAtItsGeneration(t *testing.T) {
	st := migratedStore(t)
	records := NewStore()
	acceptance := TaskPlace{Kind: "step", Position: 5}
	first := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(t.Context(), tx, records, issueFixture("LEGION-1")))
	})
	mark := func(generation uint64, at time.Time, commit string) {
		t.Helper()
		inTx(t, st, func(tx pgx.Tx) {
			must(t, records.MarkSignedOff(t.Context(), tx, runTask(t, tx, "LEGION-1", generation, "default"), acceptance, at, commit))
		})
	}
	read := func(what string, want SignOff) {
		t.Helper()
		inTx(t, st, func(tx pgx.Tx) {
			got, err := SignOffsOf(t.Context(), tx, "LEGION-1")
			if err != nil || len(got) != 1 || got[0] != want {
				t.Fatalf("%s: the sign-offs of LEGION-1 = %+v, %v; want only %+v", what, got, err, want)
			}
		})
	}
	mark(1, first, "head-1")
	read("the sign-off", SignOff{Task: "default", Place: acceptance, Generation: 1, SignedAt: first, ReadCommit: "head-1"})
	mark(1, first.Add(time.Hour), "head-replay")
	read("a replay of the sign-off an hour later", SignOff{Task: "default", Place: acceptance, Generation: 1, SignedAt: first, ReadCommit: "head-1"})
	mark(2, first.Add(2*time.Hour), "head-2")
	read("the next generation's sign-off", SignOff{Task: "default", Place: acceptance, Generation: 2, SignedAt: first.Add(2 * time.Hour), ReadCommit: "head-2"})
}
