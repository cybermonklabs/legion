package record

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store"
)

// The record reads proved, unproved and stale marks without judging their credit. Clearing the
// selected mark is transactional. Starting the acceptance clears it without a separate consume.
func TestTheRecordClearsOnlyTheSelectedSignOff(t *testing.T) {
	st := migratedStore(t)
	records := NewStore()
	acceptance := TaskPlace{Kind: "step", Position: 5}
	at := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	const architect = "legion-legion-legion-1-architect"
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
	read := func(ctx context.Context, tx pgx.Tx, issue, what string, generation uint64, unproved string) {
		t.Helper()
		got, err := SignOffsOf(ctx, tx, issue)
		must(t, err)
		if generation == 0 {
			if len(got) != 0 {
				t.Fatalf("%s: sign-offs = %+v, want none", what, got)
			}
			return
		}
		want := SignOff{Task: "default", Place: acceptance, Generation: generation, SignedAt: at, Unproved: unproved}
		want.ID = TaskID{issue: issue, id: want.Task, generation: generation}
		if len(got) != 1 || got[0] != want {
			t.Fatalf("%s: sign-offs = %+v, want [%+v]", what, got, want)
		}
	}
	clear := func(what string, current, generation uint64, unproved string) {
		t.Helper()
		inTx(t, st, func(tx pgx.Tx) {
			read(t.Context(), tx, "LEGION-1", what, generation, unproved)
			if generation != 0 {
				must(t, records.ClearSignOff(t.Context(), tx, runTask(t, tx, "LEGION-1", current, "default"), acceptance, generation, at))
			}
			read(t.Context(), tx, "LEGION-1", "after "+what, 0, "")
		})
	}
	mark := func(generation uint64) {
		t.Helper()
		inTx(t, st, func(tx pgx.Tx) {
			must(t, records.MarkSignedOff(t.Context(), tx, runTask(t, tx, "LEGION-1", generation, "default"), acceptance, at))
		})
	}
	clearRolledBack := func(what, unproved string) {
		t.Helper()
		errRolledBack := errors.New("the move's next write failed")
		if err := store.Transact(context.Background(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			read(ctx, tx, "LEGION-1", what, 1, unproved)
			must(t, records.ClearSignOff(ctx, tx, runTask(t, tx, "LEGION-1", 1, "default"), acceptance, 1, at))
			read(ctx, tx, "LEGION-1", "before rollback", 0, "")
			return errRolledBack
		}); !errors.Is(err, errRolledBack) {
			t.Fatalf("%s: the move's transaction = %v, want it rolled back by %v", what, err, errRolledBack)
		}
	}

	inTx(t, st, func(tx pgx.Tx) { raise(tx, "LEGION-1", 1, at) })
	clear("before any sign-off", 1, 0, "")
	mark(1)
	clearRolledBack("a proved sign-off", "")
	clear("the move after the rolled-back one", 1, 1, "")
	clear("a second move into merging", 1, 0, "")

	mark(1)
	clear("a move of the next generation", 2, 1, "")
	clear("the sign-off's own generation, after the next one's move", 1, 0, "")
	mark(2)
	inTx(t, st, func(tx pgx.Tx) {
		task := runTask(t, tx, "LEGION-1", 2, "default")
		must(t, records.ClearSignOff(t.Context(), tx, task, acceptance, 1, at))
		read(t.Context(), tx, "LEGION-1", "a later generation at the same time", 2, "")
		if err := records.ClearSignOff(t.Context(), tx, task, acceptance, 2, at.Add(time.Second)); err == nil {
			t.Fatal("clearing a different timestamp in the same generation succeeded")
		}
		read(t.Context(), tx, "LEGION-1", "a different timestamp in the same generation", 2, "")
		must(t, records.ClearSignOff(t.Context(), tx, task, acceptance, 2, at))
	})

	// What the backfill writes where the records prove neither owed nor used.
	const reason = "a merger start of this generation is recorded"
	backfill := func() {
		t.Helper()
		if _, err := st.Pool().Exec(t.Context(), `insert into step_sign_offs (issue, task, kind, place, generation, unproved, signed_at)
			values ('LEGION-1', 'default', 'step', 5, 1, $1, $2)
			on conflict (issue, task, kind, place) do update set generation = 1, unproved = excluded.unproved`, reason, at); err != nil {
			t.Fatal(err)
		}
	}
	backfill()
	clearRolledBack("an unproved sign-off", reason)
	clear("the move after the rolled-back one", 1, 1, reason)
	clear("a second move into merging", 1, 0, "")
	backfill()
	clear("a move of the next generation", 2, 1, reason)
	clear("the unproved sign-off's own generation, after the next one's move", 1, 0, "")
	backfill()
	mark(1)
	clear("a move after a proved sign-off replaced the unproved one", 1, 1, "")

	mark(1)
	inTx(t, st, func(tx pgx.Tx) { raise(tx, "LEGION-1", 1, at.Add(time.Hour)) })
	clear("a move after the acceptance started again", 1, 0, "")
	backfill()
	inTx(t, st, func(tx pgx.Tx) { raise(tx, "LEGION-1", 1, at.Add(2*time.Hour)) })
	clear("a move after the acceptance started again over an unproved sign-off", 1, 0, "")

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
	clear("a move after the boot opened the acceptance again", 1, 0, "")

	other := "LEGION-2"
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(t.Context(), tx, records, issueFixture(other)))
		task := runTask(t, tx, other, 3, "default")
		must(t, records.MarkSignedOff(t.Context(), tx, task, acceptance, at))
		if got, found, err := records.LatestRun(t.Context(), tx, other, acceptance.StepPlace("default")); err != nil || found {
			t.Fatalf("the sign-off of a place with no run fabricated %+v (found %t), %v", got, found, err)
		}
		read(t.Context(), tx, other, "a sign-off with no run", 3, "")
		must(t, records.ClearSignOff(t.Context(), tx, task, acceptance, 3, at))
		read(t.Context(), tx, other, "cleared sign-off with no run", 0, "")
		must(t, records.MarkSignedOff(t.Context(), tx, task, acceptance, at))
		if starts := raise(tx, other, 3, at); starts != 1 {
			t.Fatalf("the next start of that place = %d; want the count 1", starts)
		}
		read(t.Context(), tx, other, "the acceptance started", 0, "")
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
	mark := func(generation uint64, at time.Time) {
		t.Helper()
		inTx(t, st, func(tx pgx.Tx) {
			must(t, records.MarkSignedOff(t.Context(), tx, runTask(t, tx, "LEGION-1", generation, "default"), acceptance, at))
		})
	}
	read := func(what string, want SignOff) {
		want.ID = TaskID{issue: "LEGION-1", id: want.Task, generation: want.Generation}
		t.Helper()
		inTx(t, st, func(tx pgx.Tx) {
			got, err := SignOffsOf(t.Context(), tx, "LEGION-1")
			if err != nil || len(got) != 1 || got[0] != want {
				t.Fatalf("%s: the sign-offs of LEGION-1 = %+v, %v; want only %+v", what, got, err, want)
			}
		})
	}
	mark(1, first)
	read("the sign-off", SignOff{Task: "default", Place: acceptance, Generation: 1, SignedAt: first})
	mark(1, first.Add(time.Hour))
	read("a replay of the sign-off an hour later", SignOff{Task: "default", Place: acceptance, Generation: 1, SignedAt: first})
	mark(2, first.Add(2*time.Hour))
	read("the next generation's sign-off", SignOff{Task: "default", Place: acceptance, Generation: 2, SignedAt: first.Add(2 * time.Hour)})
}
