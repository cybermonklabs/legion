//go:build testhooks

package search_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api/search"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/logtest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

type scriptedWriter struct {
	reads            int
	unwritten        int
	moved            int64
	movedInAWriteOut int64
	writeOuts        int
	err              error
	names            []string
	namesAlone       [][]string
	besideSteps      bool
}

func (w *scriptedWriter) SearchItemsUnwritten(context.Context) (store.SearchItemsUnwritten, error) {
	w.reads++
	return store.SearchItemsUnwritten{Rows: w.unwritten, Moved: w.moved}, nil
}

func (w *scriptedWriter) WriteOutSearchIndexes(_ context.Context, _ store.SearchItemsUnwritten, besideSteps bool) ([]string, error) {
	w.writeOuts++
	w.besideSteps = besideSteps
	w.moved += w.movedInAWriteOut
	if w.err != nil {
		return nil, w.err
	}
	w.unwritten = 0
	return w.names, nil
}

func (w *scriptedWriter) WriteOutSearchNames(_ context.Context, names []string, _ bool) ([]string, error) {
	w.namesAlone = append(w.namesAlone, names)
	return w.names, w.err
}

// process starts a worker process that writes out beside the steps, with the one keyword list or with the
// lists of each kind, and answers what runs its next pass. That pass must write every index out writeOuts
// times and answer ok.
func (w *scriptedWriter) process(t *testing.T, c clock.Clock, oneList bool) (run func(when string, writeOuts int, ok bool)) {
	return w.processWith(t, c, search.SearchIndexUpkeep{OneList: oneList, JoinsInSteps: true})
}

func (w *scriptedWriter) processWith(t *testing.T, c clock.Clock, upkeep search.SearchIndexUpkeep) (run func(when string, writeOuts int, ok bool)) {
	pass := search.NewSearchIndexWriteOutForTest(c, w, upkeep)
	return func(when string, writeOuts int, ok bool) {
		t.Helper()
		before := w.writeOuts
		if ran := search.SearchIndexWriteOutRunForTest(pass, t.Context()); ran != ok {
			t.Errorf("%s the pass answers %t, want %t", when, ran, ok)
		}
		if wrote := w.writeOuts - before; wrote != writeOuts {
			t.Errorf("%s the pass writes every index out %d times, want %d", when, wrote, writeOuts)
		}
	}
}

// While a step of one job runs, the other job writes the indexes out and clears the notes of the rows
// that were saved meanwhile. Both jobs run as a worker runs them. A stand-in for bm25_compact_step
// waits for a lock that the test holds, so the step does not end.
//
// Negative controls: write-outs under the lease of the steps, or by the job that runs the steps, leave
// every note while the step runs.
func TestTheNotesAreClearedWhileAStepRuns(t *testing.T) {
	t.Parallel()
	const held = 73021
	ctx, stop := context.WithCancel(testwait.Context(t))
	defer stop()
	database := storetest.Open(t)
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%.80s: %v", statement, err)
		}
	}
	is := func(condition string, args ...any) (is bool) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select `+condition, args...).Scan(&is); err != nil {
			t.Fatal(err)
		}
		return is
	}
	oweJoins(t, database)
	exec(`alter function bm25_compact_step(regclass) rename to bm25_compact_step_itself`)
	exec(`create function bm25_compact_step(index regclass) returns boolean language plpgsql as $$
		begin
			perform pg_advisory_xact_lock(73021);
			return bm25_compact_step_itself(index);
		end $$`)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock($1)`, held); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{}, 2)
	start := func(job func(context.Context, *store.Store)) {
		go func() {
			job(ctx, database)
			ended <- struct{}{}
		}()
	}
	upkeep := search.SearchIndexUpkeep{OneList: true, JoinsInSteps: true}
	start(func(ctx context.Context, database *store.Store) {
		search.RunSearchIndexCompaction(ctx, database, upkeep)
	})
	stepRuns := func() bool {
		t.Helper()
		return is(`exists (select from pg_locks where locktype = 'advisory' and classid = 0 and objid = $1::int::oid and not granted
			and database = (select oid from pg_database where datname = current_database()))`, held)
	}
	testwait.Eventually(t, "a step to run", stepRuns)
	exec(`insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
		select 'comment', 'beside-' || n, now(), 'comment', 'beside-' || n, 'saved beside a step', to_tsvector('english', 'saved beside a step')
		  from generate_series(1, $1::int) n`, store.SearchItemsUnwrittenDue)
	if !is(`count(*) = $1 from search_items_unwritten where id like 'beside-%'`, store.SearchItemsUnwrittenDue) {
		t.Fatal("the saves beside the step left another number of notes than rows")
	}
	start(func(ctx context.Context, database *store.Store) { search.RunSearchIndexWriteOut(ctx, database, upkeep) })
	testwait.Eventually(t, "the write-out to clear every note", func() bool {
		return is(`not exists (select from search_items_unwritten)`)
	})
	if !stepRuns() {
		t.Error("the step ended before the notes were cleared, so they show nothing")
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	stop()
	testwait.Receive(t, "the first job to end with its context", ended)
	testwait.Receive(t, "the second job to end with its context", ended)
}

// After the down file of search_items_unwritten a pass has no note to read. It ends well and says
// nothing.
//
// Negative control: a pass that takes the missing table for a failure logs an ERROR line each time.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the lines of the pass.
func TestAWriteOutPassWithoutTheNotesSaysNothing(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(testwait.Context(t), `alter table search_items_unwritten rename to search_items_unwritten_away`); err != nil {
		t.Fatal(err)
	}
	if !search.SearchIndexWriteOutRunForTest(search.NewSearchIndexWriteOutForTest(clock.Real(), database, search.SearchIndexUpkeep{OneList: true}), testwait.Context(t)) {
		t.Error("the pass failed")
	}
	for _, record := range records.Records() {
		if record.Level >= slog.LevelWarn {
			t.Errorf("the pass logged %s %q, want nothing above INFO", record.Level, record.Message)
		}
	}
}

// The first write-out of a process needs one note. After it, a pass writes the indexes out once enough
// notes can be cleared, or ten minutes after it first saw one. A write-out that finds the lease held,
// or search_items being rebuilt, is tried again at the next pass and is no failure; one that fails
// makes the pass a failed one.
//
// Negative controls: a pass that counts the ten minutes from its last write-out writes out at once; one
// that asks as much of the first write-out as of a later one leaves the first note.
func TestAPassWritesTheIndexesOutAtEnoughNotesOrTenMinutesAfterTheFirst(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Unix(0, 0))
	writer := &scriptedWriter{}
	run := writer.process(t, fake, true)
	run("with no note at the start", 0, true)
	writer.unwritten, writer.err = 1, store.ErrSearchIndexStepHeld
	run("with a note, no write-out yet and the lease held", 1, true)
	writer.err = nil
	run("with a note and no write-out yet", 1, true)
	run("with no note", 0, true)
	fake.Advance(time.Hour)
	writer.unwritten = 1
	run("with a first note", 0, true)
	fake.Advance(10*time.Minute - time.Second)
	run("a second before the ten minutes end", 0, true)
	fake.Advance(time.Second)
	run("ten minutes after the first note", 1, true)
	writer.unwritten = store.SearchItemsUnwrittenDue - 1
	run("with one note too few", 0, true)
	writer.unwritten = store.SearchItemsUnwrittenDue
	writer.err = store.ErrSearchIndexStepHeld
	run("with enough notes and the lease held", 1, true)
	writer.err = store.ErrSearchItemsRebuilt
	run("with enough notes and search_items being rebuilt", 1, true)
	writer.err = store.ErrSearchIndexJoinsInWrites
	run("with enough notes and an index that joins in its writes", 1, true)
	writer.err = errors.New("the server went away")
	run("with a write-out that fails", 1, false)
	writer.err = nil
	run("with enough notes", 1, true)
	run("after the write-out", 0, true)
	if !writer.besideSteps {
		t.Error("the write-outs run between the steps, want them beside the steps")
	}

	between := writer.processWith(t, fake, search.SearchIndexUpkeep{OneList: true})
	writer.unwritten = 1
	between("between the steps, with a note and no write-out yet", 1, true)
	writer.unwritten = store.SearchItemsUnwrittenDueBetweenSteps - 1
	between("between the steps, with one note too few", 0, true)
	writer.unwritten = store.SearchItemsUnwrittenDueBetweenSteps
	between("between the steps, with enough notes", 1, true)
	if writer.besideSteps {
		t.Error("the write-outs run beside the steps, want them between the steps")
	}
}

// A key fill leaves no note of the rows that it moves, and moves a sequence on. The next pass writes the
// indexes out at once, and so does the first pass of a process that starts after a fill. Where the
// sequence moves on during a write-out, or the write-out does not end well, the pass after it writes
// out again.
//
// Negative control: a pass that takes the sequence as it stands after the write-out misses the rows
// that moved meanwhile.
func TestAPassWritesTheIndexesOutWhereAKeyFillMovedRows(t *testing.T) {
	t.Parallel()
	writer := &scriptedWriter{}
	run := writer.process(t, clocktest.New(time.Unix(0, 0)), true)
	run("before any key fill", 0, true)
	writer.moved = 3
	run("after a key fill", 1, true)
	run("with nothing moved since", 0, true)
	writer.moved++
	writer.movedInAWriteOut = 1
	run("with rows that move during the write-out", 1, true)
	writer.movedInAWriteOut = 0
	run("after rows moved during a write-out", 1, true)
	writer.moved++
	writer.err = store.ErrSearchIndexStepHeld
	run("with the lease held", 1, true)
	writer.err = store.ErrSearchItemsRebuilt
	run("with search_items being rebuilt", 1, true)
	writer.err = errors.New("the server went away")
	run("with a write-out that fails", 1, false)
	writer.err = nil
	run("after all three", 1, true)
	run("at the end", 0, true)
}

// A write-out clears the notes and leaves two indexes of the names. The process writes those two out
// again a minute later, and no other index, then the one that is still left, and then none. A later
// write-out of every index takes the place of what was left.
//
// Negative control: a process that takes the first write-out as done never writes the two out.
func TestAPassWritesTheNamesThatWereLeftOutAgainAlone(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Unix(0, 0))
	writer := &scriptedWriter{moved: 1, names: []string{"one", "two"}}
	pass := writer.process(t, fake, true)
	run := func(when string, writeOuts int, alone ...string) {
		t.Helper()
		writer.namesAlone = nil
		pass(when, writeOuts, true)
		if got := slices.Concat(writer.namesAlone...); !slices.Equal(got, alone) {
			t.Errorf("%s the pass writes the names %v out alone, want %v", when, got, alone)
		}
	}
	run("with a moved sequence", 1)
	run("right after it", 0)
	fake.Advance(time.Minute)
	writer.names = []string{"two"}
	run("a minute later", 0, "one", "two")
	fake.Advance(time.Minute)
	writer.err = store.ErrSearchIndexStepHeld
	run("with the lease held", 0, "two")
	writer.err = nil
	run("once the lease is free", 0, "two")
	fake.Advance(time.Minute)
	writer.names, writer.unwritten = nil, store.SearchItemsUnwrittenDue
	run("with enough notes", 1)
	fake.Advance(time.Minute)
	run("with none left", 0)
}

// With the lists of each kind no search reads a note, so a pass writes out only to keep the notes few: at
// store.SearchItemsUnwrittenKept of them, and neither after ten minutes nor where the sequence has moved.
// A process that starts with the one list on what this left writes out at its first pass, where the
// sequence stands moved and where only the notes are many.
//
// Negative control: a pass of the one list in place of the first one writes out at its first run.
func TestAPassForTheListsOfKindsWritesOutOnlyToKeepTheNotesFew(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Unix(0, 0))
	writer := &scriptedWriter{}
	ofKinds := writer.process(t, fake, false)
	writer.moved, writer.unwritten = 1, store.SearchItemsUnwrittenKept-1
	ofKinds("with one note too few and rows that moved", 0, true)
	fake.Advance(time.Hour)
	ofKinds("an hour later", 0, true)
	writer.unwritten = 1
	writer.process(t, fake, true)("with the one list, on a moved sequence,", 1, true)
	writer.moved, writer.unwritten = 0, store.SearchItemsUnwrittenKept-1
	writer.process(t, fake, true)("with the one list, on many notes,", 1, true)
	writer.moved, writer.unwritten = 1, store.SearchItemsUnwrittenKept
	ofKinds("with enough notes", 1, true)
	ofKinds("after that write-out", 0, true)
}

// Between two passes the job waits, on its clock, so an idle database is read once in each interval.
//
// Negative control: a job that waits for nothing reads on without a pause.
func TestTheSearchIndexWriteOutWaitsBetweenItsPasses(t *testing.T) {
	t.Parallel()
	writer := &scriptedWriter{}
	fake := clocktest.New(time.Unix(0, 0))
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		search.RunSearchIndexWriteOutOnForTest(ctx, fake, writer, search.SearchIndexUpkeep{OneList: true, JoinsInSteps: true})
	}()
	first := fake.AwaitArmed(t, "the wait after the first pass", 1)[0]
	fake.Set(first)
	fake.AwaitArmedWhere(t, "the wait after the second pass", func(armed []time.Time) bool {
		return len(armed) == 1 && armed[0].After(first)
	})
	stop()
	testwait.Receive(t, "the job to end with its context", done)
	if writer.reads != 2 {
		t.Errorf("two passes over an idle database read the notes %d times, want 2", writer.reads)
	}
}
