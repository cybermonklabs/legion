package access

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// aheadOfTheClock is a span of revisions, in microseconds (about 11.6 days), that puts a row's
// revision far past the database's clock, so a raise above it proves the raise read the row's
// last value or its floor, and not only the clock.
const aheadOfTheClock = int64(1_000_000_000_000)

// visibilityState is one row of project_visibility_states.
type visibilityState struct {
	Closing      bool
	ClosingSince *time.Time
	Revision     int64
}

// TestVisibilityRevisionRule holds the database's write rule of a project's closing mark and
// visibility revision, and access's raises and served floor over it. Every write of a visibility
// or a closing mark raises the revision above its last value and above the database clock in
// microseconds, whoever writes it, plain SQL included; a write of public ends the closing; a
// private project is never closing; every project has its state row from its insert on, and one
// with none is a fault each read and raise answers. The raise of every project waits for each
// project's owner lock up to its bound and tries a project whose wait ran out once more after the
// others. ReadAtServedRevision answers nothing before the start raise is done, and never below the
// highest revision its process answered for the project.
func TestVisibilityRevisionRule(t *testing.T) {
	ctx := context.Background()
	viewer := viewerArg(t, *model.ServerViewer)

	t.Run("an insert's revision is above the clock read before it", func(t *testing.T) {
		database := seedAccess(t)
		clock := clockMicros(t, database)
		execState(t, database, `insert into projects (key, name, default_assignee, visibility) values ('NEW', 'New', $1, 'private')`, olga)
		state := stateOf(t, database, "NEW")
		if state.Revision <= clock || state.Closing || state.ClosingSince != nil {
			t.Errorf("NEW's state row after its insert = %+v, want not closing, no closing_since, revision above the clock before it (%d)", state, clock)
		}
	})

	t.Run("a visibility write raises it above its last value and the clock", func(t *testing.T) {
		database := seedAccess(t)
		high := clockMicros(t, database) + aheadOfTheClock
		execState(t, database, `update project_visibility_states set visibility_revision = $2 where project_key = $1`, "PUB", high)
		execState(t, database, `update projects set visibility = 'private' where key = 'PUB'`)
		if got := stateOf(t, database, "PUB").Revision; got <= high {
			t.Errorf("PUB's revision after a write of private = %d, want above its last value %d", got, high)
		}
		execState(t, database, `update project_visibility_states set visibility_revision = 1 where project_key = 'PUB'`)
		clock := clockMicros(t, database)
		execState(t, database, `update projects set visibility = 'public' where key = 'PUB'`)
		if got := stateOf(t, database, "PUB").Revision; got <= clock {
			t.Errorf("PUB's revision after a write of public = %d, want above the clock before it (%d)", got, clock)
		}
	})

	t.Run("a closing write raises it and stamps closing_since", func(t *testing.T) {
		database := seedAccess(t)
		high := clockMicros(t, database) + aheadOfTheClock
		execState(t, database, `update project_visibility_states set visibility_revision = $2 where project_key = $1`, "PUB", high)
		var before time.Time
		if err := database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&before); err != nil {
			t.Fatalf("read the clock: %v", err)
		}
		execState(t, database, `update project_visibility_states set closing = true where project_key = 'PUB'`)
		closed := stateOf(t, database, "PUB")
		if !closed.Closing || closed.Revision <= high || closed.ClosingSince == nil || closed.ClosingSince.Before(before) {
			t.Fatalf("PUB's state row after closing = %+v, want closing since %s or later, revision above its last value %d", closed, before, high)
		}
		execState(t, database, `update project_visibility_states set closing = true where project_key = 'PUB'`)
		again := stateOf(t, database, "PUB")
		if !again.Closing || again.Revision <= closed.Revision || again.ClosingSince == nil || !again.ClosingSince.Equal(*closed.ClosingSince) {
			t.Errorf("PUB's state row after a second closing write = %+v, want closing since %s still, revision above %d", again, closed.ClosingSince, closed.Revision)
		}
	})

	t.Run("a write of public ends the closing", func(t *testing.T) {
		database := seedAccess(t)
		execState(t, database, `update project_visibility_states set closing = true where project_key = 'PUB'`)
		closed := stateOf(t, database, "PUB")
		execState(t, database, `update projects set visibility = 'public' where key = 'PUB'`)
		state := stateOf(t, database, "PUB")
		if state.Closing || state.ClosingSince != nil || state.Revision <= closed.Revision {
			t.Errorf("PUB's state row after a write of public = %+v, want not closing, no closing_since, revision above %d", state, closed.Revision)
		}
	})

	t.Run("a revision-only update changes no other column", func(t *testing.T) {
		database := seedAccess(t)
		execState(t, database, `update project_visibility_states set closing = true where project_key = 'PUB'`)
		closed := stateOf(t, database, "PUB")
		execState(t, database, `update project_visibility_states set visibility_revision = 42 where project_key = 'PUB'`)
		state := stateOf(t, database, "PUB")
		if state.Revision != 42 || !state.Closing || state.ClosingSince == nil || !state.ClosingSince.Equal(*closed.ClosingSince) {
			t.Errorf("PUB's state row after a revision-only update = %+v, want revision 42, closing since %s", state, closed.ClosingSince)
		}
	})

	t.Run("a project with no state row answers the fault", func(t *testing.T) {
		database := seedAccess(t)
		var without int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from projects p
			where not exists (select 1 from project_visibility_states s where s.project_key = p.key)`).Scan(&without); err != nil || without != 0 {
			t.Fatalf("%d seeded projects have no state row (%v), want every one to have its row from its insert", without, err)
		}
		dropStateRow(t, database, "PRIV")
		before := revisionsOf(t, database)
		if _, err := ReadProject(ctx, database.Pool, "PRIV", viewer); !errors.Is(err, ErrProjectVisibilityStateMissing) || !strings.Contains(err.Error(), "PRIV") {
			t.Errorf("ReadProject(PRIV) = %v, want ErrProjectVisibilityStateMissing naming PRIV", err)
		}
		if _, err := Answer(ctx, database.Pool, "PRIV", carol); !errors.Is(err, ErrProjectVisibilityStateMissing) || !strings.Contains(err.Error(), "PRIV") {
			t.Errorf("Answer(PRIV) = %v, want ErrProjectVisibilityStateMissing naming PRIV", err)
		}
		if _, err := raiseIn(ctx, database, "PRIV", 0); !errors.Is(err, ErrProjectVisibilityStateMissing) {
			t.Errorf("RaiseVisibilityRevision(PRIV) = %v, want ErrProjectVisibilityStateMissing", err)
		}
		if err := RaiseEveryVisibilityRevision(ctx, database.Pool, 5*time.Second); err != nil {
			t.Errorf("RaiseEveryVisibilityRevision = %v, want nil: a project with no state row holds up no other", err)
		}
		after := revisionsOf(t, database)
		for _, key := range []string{"OTHER", "PUB"} {
			if after[key] <= before[key] {
				t.Errorf("%s's revision after the raise of every project = %d, want above %d", key, after[key], before[key])
			}
		}
		if _, held := after["PRIV"]; held {
			t.Errorf("the raise of every project wrote a state row for PRIV, want it to write none")
		}
	})

	t.Run("closing a private project is refused", func(t *testing.T) {
		database := seedAccess(t)
		_, err := database.Pool.Exec(ctx, `update project_visibility_states set closing = true where project_key = 'PRIV'`)
		refusedAsClosingPublic(t, "closing PRIV, a private project", err)
		if state := stateOf(t, database, "PRIV"); state.Closing {
			t.Errorf("PRIV's state row after the refused closing = %+v, want not closing", state)
		}
	})

	t.Run("inserting a closing row for a private project is refused", func(t *testing.T) {
		database := seedAccess(t)
		dropStateRow(t, database, "PRIV")
		_, err := database.Pool.Exec(ctx, `insert into project_visibility_states (project_key, closing, visibility_revision) values ('PRIV', true, 1)`)
		refusedAsClosingPublic(t, "inserting a closing state row for PRIV, a private project", err)
	})

	t.Run("a write of private on a closing project is refused", func(t *testing.T) {
		database := seedAccess(t)
		execState(t, database, `update project_visibility_states set closing = true where project_key = 'PUB'`)
		_, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'PUB'`)
		refusedAsClosingPublic(t, "a write of private on PUB while it is closing", err)
		var visibility string
		if err := database.Pool.QueryRow(ctx, `select visibility from projects where key = 'PUB'`).Scan(&visibility); err != nil || visibility != model.ProjectPublic {
			t.Errorf("PUB's visibility after the refused write = %q (%v), want public", visibility, err)
		}
	})

	t.Run("RaiseVisibilityRevision sets the row above above and its last value", func(t *testing.T) {
		database := seedAccess(t)
		high := clockMicros(t, database) + aheadOfTheClock
		execState(t, database, `update project_visibility_states set visibility_revision = $2 where project_key = $1`, "PUB", high)
		raised, err := raiseIn(ctx, database, "PUB", 0)
		if err != nil || raised <= high {
			t.Fatalf("RaiseVisibilityRevision(PUB, 0) = %d, %v, want above its last value %d", raised, err, high)
		}
		if held := stateOf(t, database, "PUB").Revision; held != raised {
			t.Errorf("PUB's row holds %d after the raise that answered %d", held, raised)
		}
		above := raised + aheadOfTheClock
		raisedAbove, err := raiseIn(ctx, database, "PUB", above)
		if err != nil || raisedAbove <= above {
			t.Fatalf("RaiseVisibilityRevision(PUB, %d) = %d, %v, want above %d", above, raisedAbove, err, above)
		}
		if held := stateOf(t, database, "PUB").Revision; held != raisedAbove {
			t.Errorf("PUB's row holds %d after the raise that answered %d", held, raisedAbove)
		}
		if _, err := raiseIn(ctx, database, "NOPE", 0); !errors.Is(err, ErrProjectNotFound) {
			t.Errorf("RaiseVisibilityRevision(NOPE) = %v, want ErrProjectNotFound", err)
		}
	})

	t.Run("RaiseEveryVisibilityRevision raises every row, a closing one included", func(t *testing.T) {
		database := seedAccess(t)
		execState(t, database, `update project_visibility_states set closing = true where project_key = 'PUB'`)
		before := revisionsOf(t, database)
		if err := RaiseEveryVisibilityRevision(ctx, database.Pool, 5*time.Second); err != nil {
			t.Fatalf("RaiseEveryVisibilityRevision: %v", err)
		}
		after := revisionsOf(t, database)
		for _, key := range []string{"OTHER", "PRIV", "PUB"} {
			if after[key] <= before[key] {
				t.Errorf("%s's revision after the raise of every project = %d, want above %d", key, after[key], before[key])
			}
		}
		if !stateOf(t, database, "PUB").Closing {
			t.Errorf("PUB is no longer closing after the raise of every project")
		}
	})

	// OTHER sorts first of the seed's keys, so the raise meets its held lock before any other
	// project's.
	t.Run("a lock held throughout fails only its own project", func(t *testing.T) {
		database := seedAccess(t)
		before := revisionsOf(t, database)
		holder := holdOwnerLock(t, database, "OTHER")
		defer holder.Rollback(ctx)
		err := RaiseEveryVisibilityRevision(ctx, database.Pool, time.Second)
		if err == nil || !strings.Contains(err.Error(), "OTHER") || strings.Contains(err.Error(), "PUB") || strings.Contains(err.Error(), "PRIV") {
			t.Errorf("RaiseEveryVisibilityRevision while OTHER's owner lock is held = %v, want an error naming OTHER alone", err)
		}
		after := revisionsOf(t, database)
		for _, key := range []string{"PRIV", "PUB"} {
			if after[key] <= before[key] {
				t.Errorf("%s's revision = %d, want above %d: a held lock of another project holds up none", key, after[key], before[key])
			}
		}
		if after["OTHER"] != before["OTHER"] {
			t.Errorf("OTHER's revision = %d while its owner lock was held, want %d", after["OTHER"], before["OTHER"])
		}
	})

	// The lock's holder lets go only once the raise's second try waits on it, and that try must
	// still be waiting then: this bound leaves the test's polls room on a loaded machine, where
	// the first case's second would not.
	t.Run("a lock let go during the second try is raised too", func(t *testing.T) {
		const lockBound = 5 * time.Second
		database := seedAccess(t)
		before := revisionsOf(t, database)
		holder := holdOwnerLock(t, database, "OTHER")
		defer holder.Rollback(ctx)
		done := make(chan error, 1)
		go func() { done <- RaiseEveryVisibilityRevision(context.Background(), database.Pool, lockBound) }()
		if early, answered, _ := storetest.AwaitOwnerLockWaiter(t, database, "the raise's first try of OTHER", done); answered {
			t.Fatalf("RaiseEveryVisibilityRevision answered %v before it waited on OTHER's held lock", early)
		}
		testwait.Until(t, "the raise to go on past OTHER and raise PUB, the last key", func() (int64, bool) {
			revision := stateOf(t, database, "PUB").Revision
			return revision, revision > before["PUB"]
		})
		if early, answered, _ := storetest.AwaitOwnerLockWaiter(t, database, "the raise's second try of OTHER", done); answered {
			t.Fatalf("RaiseEveryVisibilityRevision answered %v without trying OTHER again", early)
		}
		if err := holder.Rollback(ctx); err != nil {
			t.Fatalf("let go of OTHER's owner lock: %v", err)
		}
		if err := testwait.Receive(t, "the raise of every project to answer once OTHER's lock is free", done); err != nil {
			t.Fatalf("RaiseEveryVisibilityRevision = %v, want nil once its second try took OTHER's lock", err)
		}
		after := revisionsOf(t, database)
		for _, key := range []string{"OTHER", "PRIV", "PUB"} {
			if after[key] <= before[key] {
				t.Errorf("%s's revision after the raise of every project = %d, want above %d", key, after[key], before[key])
			}
		}
	})

	t.Run("Served keeps the highest", func(t *testing.T) {
		served := NewServedRevisions()
		served.Served("PUB", 20)
		served.Served("PUB", 10)
		if floor := served.Floor("PUB"); floor != 20 {
			t.Errorf("Floor(PUB) after serving 20 and then 10 = %d, want 20", floor)
		}
		if floor := served.Floor("PRIV"); floor != 0 {
			t.Errorf("Floor(PRIV), never served, = %d, want 0", floor)
		}
	})

	t.Run("a nil ServedRevisions reads 0 and is ready", func(t *testing.T) {
		var served *ServedRevisions
		served.MarkReady()
		served.Served("PUB", 20)
		if floor := served.Floor("PUB"); floor != 0 {
			t.Errorf("Floor(PUB) of a nil ServedRevisions = %d, want 0", floor)
		}
		ended, cancel := context.WithCancel(ctx)
		cancel()
		if err := served.Await(ended); err != nil {
			t.Errorf("Await of a nil ServedRevisions = %v, want nil: it is ready", err)
		}
	})

	t.Run("ReadAtServedRevision waits for MarkReady", func(t *testing.T) {
		database := seedAccess(t)
		served := NewServedRevisions()
		reads := 0
		read := func(ctx context.Context) (model.ProjectAccess, error) {
			reads++
			return ReadProject(ctx, database.Pool, "PUB", viewer)
		}
		ending, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()
		if _, err := ReadAtServedRevision(ending, served, database.Pool, "PUB", accessRevision, read); !errors.Is(err, context.DeadlineExceeded) || reads != 0 {
			t.Errorf("ReadAtServedRevision before MarkReady = %v after %d reads, want the context's end after none", err, reads)
		}
		served.MarkReady()
		answer, err := ReadAtServedRevision(ctx, served, database.Pool, "PUB", accessRevision, read)
		if err != nil || reads != 1 || answer.Project != "PUB" {
			t.Fatalf("ReadAtServedRevision after MarkReady = %+v, %v after %d reads, want PUB's access after one", answer, err, reads)
		}
		if floor := served.Floor("PUB"); floor != answer.VisibilityRevision {
			t.Errorf("Floor(PUB) after answering revision %d = %d, want %d", answer.VisibilityRevision, floor, answer.VisibilityRevision)
		}
	})

	t.Run("ReadAtServedRevision raises a row below the floor", func(t *testing.T) {
		database := seedAccess(t)
		execState(t, database, `update project_visibility_states set closing = true where project_key = 'PUB'`)
		served := NewServedRevisions()
		served.MarkReady()
		readBelowTheFloor(t, database, served, "PUB", func(ctx context.Context) (model.ProjectAccess, error) {
			return ReadProject(ctx, database.Pool, "PUB", viewer)
		}, accessRevision, func(answer model.ProjectAccess) bool { return answer.Closing }, true)
		readBelowTheFloor(t, database, served, "PRIV", func(ctx context.Context) (model.AccessAnswer, error) {
			return Answer(ctx, database.Pool, "PRIV", carol)
		}, func(answer model.AccessAnswer) int64 { return answer.VisibilityRevision }, func(answer model.AccessAnswer) bool { return answer.Closing }, false)

		held := stateOf(t, database, "OTHER").Revision
		reads := 0
		answer, err := ReadAtServedRevision(ctx, served, database.Pool, "OTHER", accessRevision, func(ctx context.Context) (model.ProjectAccess, error) {
			reads++
			return ReadProject(ctx, database.Pool, "OTHER", viewer)
		})
		if err != nil || reads != 1 || answer.VisibilityRevision != held {
			t.Errorf("ReadAtServedRevision(OTHER), never served = revision %d, %v after %d reads, want its row's %d after one read and no raise", answer.VisibilityRevision, err, reads, held)
		}
		if got := stateOf(t, database, "OTHER").Revision; got != held {
			t.Errorf("OTHER's row holds %d after a read at no floor, want %d: nothing raises it", got, held)
		}
	})

	t.Run("ClosingProjects gives the count and the age", func(t *testing.T) {
		database := seedAccess(t)
		if count, oldest, err := ClosingProjects(ctx, database.Pool); err != nil || count != 0 || oldest != 0 {
			t.Errorf("ClosingProjects with none closing = %d, %d, %v, want 0, 0", count, oldest, err)
		}
		execState(t, database, `update projects set visibility = 'public' where key = 'OTHER'`)
		execState(t, database, `update project_visibility_states set closing = true where project_key in ('OTHER', 'PUB')`)
		execState(t, database, `
			update project_visibility_states
			set closing_since = clock_timestamp() - case project_key when 'OTHER' then interval '2 hours' else interval '1 hour' end
			where project_key in ('OTHER', 'PUB')`)
		count, oldest, err := ClosingProjects(ctx, database.Pool)
		if err != nil || count != 2 || oldest < 7200 || oldest >= 7200+600 {
			t.Errorf("ClosingProjects with OTHER closing for 2 hours and PUB for 1 = %d, %d s, %v, want 2 and about 7200 s", count, oldest, err)
		}
	})
}

// readBelowTheFloor holds ReadAtServedRevision to the floor of key, a project read answers below
// it: the answer comes from a second read, after one raise, at a revision above the floor, with the
// row's closing mark, and is what the row then holds and what served records.
func readBelowTheFloor[T any](t *testing.T, database *store.Store, served *ServedRevisions, key string, read func(context.Context) (T, error), revision func(T) int64, closing func(T) bool, wantClosing bool) {
	t.Helper()
	floor := stateOf(t, database, key).Revision + aheadOfTheClock
	served.Served(key, floor)
	reads := 0
	answer, err := ReadAtServedRevision(context.Background(), served, database.Pool, key, revision, func(ctx context.Context) (T, error) {
		reads++
		return read(ctx)
	})
	if err != nil {
		t.Fatalf("ReadAtServedRevision(%s) below the floor %d: %v", key, floor, err)
	}
	got := revision(answer)
	if reads != 2 || got <= floor {
		t.Errorf("ReadAtServedRevision(%s) below the floor %d = revision %d after %d reads, want above the floor after two", key, floor, got, reads)
	}
	if closing(answer) != wantClosing {
		t.Errorf("ReadAtServedRevision(%s) answered closing %t, want %t, as the row holds", key, closing(answer), wantClosing)
	}
	if held := stateOf(t, database, key).Revision; held != got {
		t.Errorf("%s's row holds %d after ReadAtServedRevision answered %d", key, held, got)
	}
	if recorded := served.Floor(key); recorded != got {
		t.Errorf("Floor(%s) after ReadAtServedRevision answered %d = %d", key, got, recorded)
	}
}

func accessRevision(answer model.ProjectAccess) int64 { return answer.VisibilityRevision }

// raiseIn runs RaiseVisibilityRevision on key in a transaction of its own.
func raiseIn(ctx context.Context, database *store.Store, key string, above int64) (int64, error) {
	var raised int64
	err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		var err error
		raised, err = RaiseVisibilityRevision(ctx, tx, key, above)
		return err
	})
	return raised, err
}

// holdOwnerLock takes key's owner lock in a transaction the caller ends.
func holdOwnerLock(t *testing.T, database *store.Store, key string) pgx.Tx {
	t.Helper()
	holder, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the lock's holder: %v", err)
	}
	if err := store.LockOwner(context.Background(), holder, store.ProjectOwner(key)); err != nil {
		_ = holder.Rollback(context.Background())
		t.Fatalf("take %s's owner lock: %v", key, err)
	}
	return holder
}

// dropStateRow deletes key's state row as a restore or a replica's apply could leave it missing,
// with the ordinary triggers off.
func dropStateRow(t *testing.T, database *store.Store, key string) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `delete from project_visibility_states where project_key = $1`, key)
		return err
	}); err != nil {
		t.Fatalf("delete %s's state row: %v", key, err)
	}
}

func execState(t *testing.T, database *store.Store, statement string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), statement, args...); err != nil {
		t.Fatalf("%s: %v", strings.Join(strings.Fields(statement), " "), err)
	}
}

func stateOf(t *testing.T, database *store.Store, key string) visibilityState {
	t.Helper()
	var state visibilityState
	if err := database.Pool.QueryRow(context.Background(), `
		select closing, closing_since, visibility_revision from project_visibility_states where project_key = $1`, key).
		Scan(&state.Closing, &state.ClosingSince, &state.Revision); err != nil {
		t.Fatalf("read %s's state row: %v", key, err)
	}
	return state
}

func revisionsOf(t *testing.T, database *store.Store) map[string]int64 {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select project_key, visibility_revision from project_visibility_states`)
	if err != nil {
		t.Fatalf("read the visibility revisions: %v", err)
	}
	revisions := map[string]int64{}
	var key string
	var revision int64
	if _, err := pgx.ForEachRow(rows, []any{&key, &revision}, func() error {
		revisions[key] = revision
		return nil
	}); err != nil {
		t.Fatalf("read the visibility revisions: %v", err)
	}
	return revisions
}

// clockMicros is the database's clock in microseconds, the unit of a revision.
func clockMicros(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var clock int64
	if err := database.Pool.QueryRow(context.Background(), `select (extract(epoch from clock_timestamp()) * 1000000)::bigint`).Scan(&clock); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return clock
}

func refusedAsClosingPublic(t *testing.T, what string, err error) {
	t.Helper()
	state := store.ReadSQLState(err)
	if !state.Is(pgerrcode.CheckViolation) || state.PgError().ConstraintName != "project_visibility_states_closing_public" {
		t.Errorf("%s = %v, want check_violation (%s) naming project_visibility_states_closing_public", what, err, pgerrcode.CheckViolation)
	}
}
