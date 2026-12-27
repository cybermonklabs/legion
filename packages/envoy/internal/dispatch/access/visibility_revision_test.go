package access

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const aheadOfTheClock = int64(1_000_000_000_000)

const belowTheFloor, firstAnswer = "a read below the served floor", "a first answer"

func TestVisibilityRevisionRule(t *testing.T) {
	ctx := context.Background()

	t.Run("an insert's revision is above the clock read before it", func(t *testing.T) {
		database := seedAccess(t)
		clock := storetest.ClockMicros(t, database)
		execState(t, database, `insert into projects (key, name, default_assignee, visibility) values ('NEW', 'New', $1, 'private')`, olga)
		state := storetest.VisibilityStateOf(t, database, "NEW")
		if state.Revision <= clock || state.Closing || state.ClosingSince != nil {
			t.Errorf("NEW's state row after its insert = %+v, want not closing, no closing_since, revision above the clock before it (%d)", state, clock)
		}
	})

	t.Run("a visibility write raises it above its last value and the clock", func(t *testing.T) {
		database := seedAccess(t)
		high := storetest.ClockMicros(t, database) + aheadOfTheClock
		execState(t, database, `update project_visibility_states set visibility_revision = $2 where project_key = $1`, "PUB", high)
		execState(t, database, `update projects set visibility = 'private' where key = 'PUB'`)
		if got := storetest.VisibilityStateOf(t, database, "PUB").Revision; got <= high {
			t.Errorf("PUB's revision after a write of private = %d, want above its last value %d", got, high)
		}
		execState(t, database, `update project_visibility_states set visibility_revision = 1 where project_key = 'PUB'`)
		clock := storetest.ClockMicros(t, database)
		execState(t, database, `update projects set visibility = 'public' where key = 'PUB'`)
		if got := storetest.VisibilityStateOf(t, database, "PUB").Revision; got <= clock {
			t.Errorf("PUB's revision after a write of public = %d, want above the clock before it (%d)", got, clock)
		}
	})

	t.Run("a closing write raises it and stamps closing_since", func(t *testing.T) {
		database := seedAccess(t)
		high := storetest.ClockMicros(t, database) + aheadOfTheClock
		execState(t, database, `update project_visibility_states set visibility_revision = $2 where project_key = $1`, "PUB", high)
		var before time.Time
		if err := database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&before); err != nil {
			t.Fatalf("read the clock: %v", err)
		}
		execState(t, database, `update project_visibility_states set closing = true where project_key = 'PUB'`)
		closed := storetest.VisibilityStateOf(t, database, "PUB")
		if !closed.Closing || closed.Revision <= high || closed.ClosingSince == nil || closed.ClosingSince.Before(before) {
			t.Fatalf("PUB's state row after closing = %+v, want closing since %s or later, revision above its last value %d", closed, before, high)
		}
		execState(t, database, `update project_visibility_states set closing = true where project_key = 'PUB'`)
		again := storetest.VisibilityStateOf(t, database, "PUB")
		if !again.Closing || again.Revision <= closed.Revision || again.ClosingSince == nil || !again.ClosingSince.Equal(*closed.ClosingSince) {
			t.Errorf("PUB's state row after a second closing write = %+v, want closing since %s still, revision above %d", again, closed.ClosingSince, closed.Revision)
		}
		for _, closing := range []bool{false, true} {
			execState(t, database, `update project_visibility_states set visibility_revision = 1 where project_key = 'PUB'`)
			clock := storetest.ClockMicros(t, database)
			execState(t, database, `update project_visibility_states set closing = $1 where project_key = 'PUB'`, closing)
			if got := storetest.VisibilityStateOf(t, database, "PUB").Revision; got <= clock {
				t.Errorf("PUB's revision after a write of closing %t with its row behind the clock = %d, want above the database clock %d", closing, got, clock)
			}
		}
	})

	t.Run("a write of public ends the closing", func(t *testing.T) {
		database := seedAccess(t)
		execState(t, database, `update project_visibility_states set closing = true where project_key = 'PUB'`)
		closed := storetest.VisibilityStateOf(t, database, "PUB")
		execState(t, database, `update projects set visibility = 'public' where key = 'PUB'`)
		state := storetest.VisibilityStateOf(t, database, "PUB")
		if state.Closing || state.ClosingSince != nil || state.Revision <= closed.Revision {
			t.Errorf("PUB's state row after a write of public = %+v, want not closing, no closing_since, revision above %d", state, closed.Revision)
		}
	})

	t.Run("a revision-only update changes no other column", func(t *testing.T) {
		database := seedAccess(t)
		execState(t, database, `update project_visibility_states set closing = true where project_key = 'PUB'`)
		closed := storetest.VisibilityStateOf(t, database, "PUB")
		execState(t, database, `update project_visibility_states set visibility_revision = 42 where project_key = 'PUB'`)
		state := storetest.VisibilityStateOf(t, database, "PUB")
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
		if _, err := readProject(ctx, database.Pool, "PRIV"); !errors.Is(err, ErrProjectVisibilityStateMissing) || !strings.Contains(err.Error(), "PRIV") {
			t.Errorf("readProject(PRIV) = %v, want ErrProjectVisibilityStateMissing naming PRIV", err)
		}
		if _, err := Answer(ctx, database.Pool, "PRIV", carol); !errors.Is(err, ErrProjectVisibilityStateMissing) || !strings.Contains(err.Error(), "PRIV") {
			t.Errorf("Answer(PRIV) = %v, want ErrProjectVisibilityStateMissing naming PRIV", err)
		}
		if _, err := raiseIn(ctx, database, "PRIV", 0); !errors.Is(err, ErrProjectVisibilityStateMissing) {
			t.Errorf("raiseVisibilityRevision(PRIV) = %v, want ErrProjectVisibilityStateMissing", err)
		}
		if err := NewServedRevisions(0).RaiseEveryVisibilityRevision(ctx, database.Pool, 5*time.Second); err != nil {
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
		if state := storetest.VisibilityStateOf(t, database, "PRIV"); state.Closing {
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

	t.Run("raiseVisibilityRevision sets the row above above and its last value", func(t *testing.T) {
		database := seedAccess(t)
		high := storetest.ClockMicros(t, database) + aheadOfTheClock
		execState(t, database, `update project_visibility_states set visibility_revision = $2 where project_key = $1`, "PUB", high)
		raised, err := raiseIn(ctx, database, "PUB", 0)
		if err != nil || raised <= high {
			t.Fatalf("raiseVisibilityRevision(PUB, 0) = %d, %v, want above its last value %d", raised, err, high)
		}
		if held := storetest.VisibilityStateOf(t, database, "PUB").Revision; held != raised {
			t.Errorf("PUB's row holds %d after the raise that answered %d", held, raised)
		}
		above := raised + aheadOfTheClock
		raisedAbove, err := raiseIn(ctx, database, "PUB", above)
		if err != nil || raisedAbove <= above {
			t.Fatalf("raiseVisibilityRevision(PUB, %d) = %d, %v, want above %d", above, raisedAbove, err, above)
		}
		if held := storetest.VisibilityStateOf(t, database, "PUB").Revision; held != raisedAbove {
			t.Errorf("PUB's row holds %d after the raise that answered %d", held, raisedAbove)
		}
		if _, err := raiseIn(ctx, database, "NOPE", 0); !errors.Is(err, ErrProjectNotFound) {
			t.Errorf("raiseVisibilityRevision(NOPE) = %v, want ErrProjectNotFound", err)
		}
	})

	t.Run("RaiseEveryVisibilityRevision raises every row, a closing one included", func(t *testing.T) {
		database := seedAccess(t)
		execState(t, database, `update project_visibility_states set closing = true where project_key = 'PUB'`)
		before := revisionsOf(t, database)
		if err := NewServedRevisions(0).RaiseEveryVisibilityRevision(ctx, database.Pool, 5*time.Second); err != nil {
			t.Fatalf("RaiseEveryVisibilityRevision: %v", err)
		}
		after := revisionsOf(t, database)
		for _, key := range []string{"OTHER", "PRIV", "PUB"} {
			if after[key] <= before[key] {
				t.Errorf("%s's revision after the raise of every project = %d, want above %d", key, after[key], before[key])
			}
		}
		if !storetest.VisibilityStateOf(t, database, "PUB").Closing {
			t.Errorf("PUB is no longer closing after the raise of every project")
		}
	})

	t.Run("a lock held throughout fails only its own project", func(t *testing.T) {
		database := seedAccess(t)
		before := revisionsOf(t, database)
		lockstep.HoldOwner(t, database, &lockstep.Hold{Name: "OTHER's owner lock"}, store.ProjectOwner("OTHER"))
		err := NewServedRevisions(0).RaiseEveryVisibilityRevision(ctx, database.Pool, time.Second)
		if err == nil || !strings.Contains(err.Error(), "OTHER") || strings.Contains(err.Error(), "PUB") || strings.Contains(err.Error(), "PRIV") {
			t.Errorf("RaiseEveryVisibilityRevision while OTHER's owner lock is held = %v, want an error naming OTHER alone: OTHER sorts first of the seed's keys, so the raise meets its held lock before any other project's", err)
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

	t.Run("a lock let go during the second try is raised too", func(t *testing.T) {
		const lockBound = 5 * time.Second
		database := seedAccess(t)
		before := revisionsOf(t, database)
		hold := lockstep.HoldOwner(t, database, &lockstep.Hold{Name: "OTHER's owner lock"}, store.ProjectOwner("OTHER"))
		done := make(chan error, 1)
		go func() {
			done <- NewServedRevisions(0).RaiseEveryVisibilityRevision(context.Background(), database.Pool, lockBound)
		}()
		if early, answered, _ := storetest.AwaitOwnerLockWaiter(t, database, "the raise's first try of OTHER", done); answered {
			t.Fatalf("RaiseEveryVisibilityRevision answered %v before it waited on OTHER's held lock", early)
		}
		testwait.Until(t, "the raise to go on past OTHER and raise PUB, the last key", func() (int64, bool) {
			revision := storetest.VisibilityStateOf(t, database, "PUB").Revision
			return revision, revision > before["PUB"]
		})
		if early, answered, _ := storetest.AwaitOwnerLockWaiter(t, database, "the raise's second try of OTHER", done); answered {
			t.Fatalf("RaiseEveryVisibilityRevision answered %v without trying OTHER again: the holder lets go only once the second try waits, and a lock bound of %s leaves the test's polls room to see that wait on a loaded machine", early, lockBound)
		}
		hold.Release()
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

	t.Run("the start raise visits closing projects last", func(t *testing.T) {
		database := seedAccess(t)
		execState(t, database, `insert into projects (key, name, default_assignee, visibility) values ('AA', 'AA', $1, 'public'), ('ZZ', 'ZZ', $1, 'public')`, olga)
		execState(t, database, `update project_visibility_states set closing = true where project_key = 'AA'`)
		before := revisionsOf(t, database)
		hold := lockstep.HoldOwner(t, database, &lockstep.Hold{Name: "AA's owner lock"}, store.ProjectOwner("AA"))
		done := make(chan error, 1)
		go func() {
			done <- NewServedRevisions(0).RaiseEveryVisibilityRevision(context.Background(), database.Pool, 30*time.Second)
		}()
		if early, answered, _ := storetest.AwaitOwnerLockWaiter(t, database, "the raise's wait on AA's held lock", done); answered {
			t.Fatalf("RaiseEveryVisibilityRevision answered %v before it waited on AA's held lock", early)
		}
		if waiting := storetest.VisibilityStateOf(t, database, "ZZ").Revision; waiting <= before["ZZ"] {
			t.Errorf("ZZ's revision while the raise waits on AA's lock = %d, want above %d: AA sorts first but is closing, so the raise visits it after every project that is not", waiting, before["ZZ"])
		}
		hold.Release()
		if err := testwait.Receive(t, "the raise of every project to answer once AA's lock is free", done); err != nil {
			t.Fatalf("RaiseEveryVisibilityRevision = %v, want nil once AA's lock is free", err)
		}
		if after := revisionsOf(t, database)["AA"]; after <= before["AA"] {
			t.Errorf("AA's revision after the raise of every project = %d, want above %d", after, before["AA"])
		}
	})

	t.Run("Served keeps the highest", func(t *testing.T) {
		served := NewServedRevisions(time.Minute)
		served.Served("PUB", 20)
		served.Served("PUB", 10)
		if floor := served.Floor("PUB"); floor != 20 {
			t.Errorf("Floor(PUB) after serving 20 and then 10 = %d, want 20", floor)
		}
		if floor := served.Floor("PRIV"); floor != 0 {
			t.Errorf("Floor(PRIV), never served, = %d, want 0", floor)
		}
	})

	t.Run("a nil ServedRevisions reads 0 and leaves every answer as it is", func(t *testing.T) {
		var served *ServedRevisions
		served.Served("PUB", 20)
		if floor := served.Floor("PUB"); floor != 0 {
			t.Errorf("Floor(PUB) of a nil ServedRevisions = %d, want 0", floor)
		}
		answer, err := ReadAtServedRevision(ctx, served, nil, "PUB", time.Now(), accessRevision, func(context.Context, store.Queryer) (model.ProjectAccess, error) {
			return model.ProjectAccess{Project: "PUB", VisibilityRevision: 1}, nil
		})
		if err != nil || answer.VisibilityRevision != 1 {
			t.Errorf("ReadAtServedRevision of a nil ServedRevisions = %+v, %v, want the read's own answer at revision 1", answer, err)
		}
		written, err := WrittenAnswerAtServedRevision(ctx, served, nil, model.ProjectAccess{Project: "PUB", VisibilityRevision: 1})
		if err != nil || written.VisibilityRevision != 1 {
			t.Errorf("WrittenAnswerAtServedRevision of a nil ServedRevisions = %+v, %v, want the write's own answer at revision 1", written, err)
		}
		served.WaitRepairs()
	})

	t.Run("a project's first answer raises that project alone, and its next answer raises nothing", func(t *testing.T) {
		database := seedAccess(t)
		before := revisionsOf(t, database)
		served := NewServedRevisions(time.Minute)
		first := testwait.Receive(t, "PUB's first read to answer", startServedRead(testwait.Context(t), served, database.Pool, "PUB", time.Now()))
		if first.err != nil || first.reads != 2 || first.answer.VisibilityRevision <= before["PUB"] {
			t.Fatalf("PUB's first read = revision %d, %v after %d reads, want above its row's %d after one raise and one reread", first.answer.VisibilityRevision, first.err, first.reads, before["PUB"])
		}
		next := testwait.Receive(t, "PUB's next read to answer", startServedRead(testwait.Context(t), served, database.Pool, "PUB", time.Now()))
		if next.err != nil || next.reads != 1 || next.answer.VisibilityRevision != first.answer.VisibilityRevision {
			t.Errorf("PUB's next read = revision %d, %v after %d reads, want the first answer's %d after one", next.answer.VisibilityRevision, next.err, next.reads, first.answer.VisibilityRevision)
		}
		if floor := served.Floor("PUB"); floor != first.answer.VisibilityRevision {
			t.Errorf("Floor(PUB) after answering revision %d = %d", first.answer.VisibilityRevision, floor)
		}
		after := revisionsOf(t, database)
		for _, key := range []string{"OTHER", "PRIV"} {
			if after[key] != before[key] {
				t.Errorf("%s's row holds %d after PUB's first answer, want its previous %d", key, after[key], before[key])
			}
		}
		if err := served.RaiseEveryVisibilityRevision(ctx, database.Pool, 5*time.Second); err != nil {
			t.Fatalf("the start pass after PUB's first answer: %v", err)
		}
		passed := revisionsOf(t, database)
		if passed["PUB"] != first.answer.VisibilityRevision || passed["OTHER"] <= before["OTHER"] || passed["PRIV"] <= before["PRIV"] {
			t.Errorf("the rows after the start pass = %v, want PUB still at %d and the others above %v", passed, first.answer.VisibilityRevision, before)
		}
	})

	t.Run("a first answer after the start pass raises nothing, unless a restore put its row back", func(t *testing.T) {
		for _, restored := range []bool{false, true} {
			t.Run(fmt.Sprintf("restored %t", restored), func(t *testing.T) {
				database := seedAccess(t)
				before := storetest.VisibilityStateOf(t, database, "PRIV").Revision
				served := NewServedRevisions(time.Minute)
				if err := served.RaiseEveryVisibilityRevision(ctx, database.Pool, 5*time.Second); err != nil {
					t.Fatalf("the start pass: %v", err)
				}
				raised := storetest.VisibilityStateOf(t, database, "PRIV").Revision
				if floor := served.Floor("PRIV"); raised <= before || floor != 0 {
					t.Fatalf("the start pass left PRIV's row at %d and its served floor at %d, want above %d and no floor: it answers nothing", raised, floor, before)
				}
				wantReads := 1
				if restored {
					execState(t, database, `update project_visibility_states set visibility_revision = $2 where project_key = $1`, "PRIV", before)
					wantReads = 2
				}
				got := testwait.Receive(t, "PRIV's first read to answer", startServedRead(testwait.Context(t), served, database.Pool, "PRIV", time.Now()))
				if got.err != nil || got.reads != wantReads || got.answer.VisibilityRevision < raised || (got.answer.VisibilityRevision > raised) != restored {
					t.Errorf("PRIV's first read = revision %d, %v after %d reads, want %d reads and the pass's %d, or above it after a restore", got.answer.VisibilityRevision, got.err, got.reads, wantReads, raised)
				}
			})
		}
	})

	t.Run("a raise that commits while a project's first read runs is read again and asks for no other", func(t *testing.T) {
		database := seedAccess(t)
		served := NewServedRevisions(time.Minute)
		var raised int64
		reads := 0
		answer, err := ReadAtServedRevision(ctx, served, database.Pool, "PRIV", time.Now(), accessRevision, func(ctx context.Context, q store.Queryer) (model.ProjectAccess, error) {
			reads++
			answer, err := readProject(ctx, q, "PRIV")
			if err == nil && reads == 1 {
				err = served.RaiseEveryVisibilityRevision(ctx, database.Pool, 5*time.Second)
				raised = storetest.VisibilityStateOf(t, database, "PRIV").Revision
				lockstep.HoldOwner(t, database, &lockstep.Hold{Name: "PRIV's owner lock, which another raise would wait for"}, store.ProjectOwner("PRIV"))
			}
			return answer, err
		})
		if err != nil || reads != 2 || answer.VisibilityRevision != raised {
			t.Errorf("a first read that the start pass outran = revision %d, %v after %d reads, want the pass's %d after two", answer.VisibilityRevision, err, reads, raised)
		}
	})

	t.Run("a raise that fails under a read is tried again by the start pass after the others", func(t *testing.T) {
		database := seedAccess(t)
		execState(t, database, `
			create function fail_a_reads_raise() returns trigger language plpgsql as $$
			begin
				if new.project_key = 'OTHER' and current_setting('lock_timeout') <> '1min' then
					raise exception 'a raise without the start pass''s lock_timeout, which only a read starts, fails';
				end if;
				return new;
			end $$
		`)
		execState(t, database, `
			create trigger fail_a_reads_raise before update on project_visibility_states
			for each row execute function fail_a_reads_raise()
		`)
		before := revisionsOf(t, database)
		served := NewServedRevisions(time.Minute)
		hold := lockstep.HoldOwner(t, database, &lockstep.Hold{Name: "OTHER's owner lock"}, store.ProjectOwner("OTHER"))
		read := startServedRead(testwait.Context(t), served, database.Pool, "OTHER", time.Now())
		if early, ended, _ := storetest.AwaitOwnerLockWaiter(t, database, "the read's raise", read); ended {
			t.Fatalf("the read answered %+v before its raise waited on OTHER's held lock", early)
		}
		passed := startPass(testwait.Context(t), served, database.Pool)
		awaitPassAtSharedRaise(t)
		hold.Release()
		if got := testwait.Receive(t, "the read to be refused", read); !errors.Is(got.err, ErrRaisePending) || got.reads != 1 {
			t.Errorf("a read whose raise failed = %v after %d reads, want ErrRaisePending after one", got.err, got.reads)
		}
		if err := testwait.Receive(t, "the start pass to answer", passed); err != nil {
			t.Fatalf("the start pass that joined the failed raise = %v, want nil: it raises OTHER itself after the others", err)
		}
		after := revisionsOf(t, database)
		for _, key := range []string{"OTHER", "PRIV", "PUB"} {
			if after[key] <= before[key] {
				t.Errorf("%s's revision after the start pass = %d, want above %d", key, after[key], before[key])
			}
		}
	})

	t.Run("the start pass ends with its context while a project's lock is held", func(t *testing.T) {
		const passLed, readLed = "in its own raise", "in the raise a read started"
		for _, waiting := range []string{passLed, readLed} {
			t.Run(waiting, func(t *testing.T) {
				database := seedAccess(t)
				before := storetest.VisibilityStateOf(t, database, "OTHER").Revision
				served := NewServedRevisions(time.Minute)
				hold := lockstep.HoldOwner(t, database, &lockstep.Hold{Name: "OTHER's owner lock"}, store.ProjectOwner("OTHER"))
				lifetime, stop := context.WithCancel(testwait.Context(t))
				defer stop()
				var passed <-chan error
				var read <-chan servedRead
				if waiting == passLed {
					passed = startPass(lifetime, served, database.Pool)
					if early, ended, _ := storetest.AwaitOwnerLockWaiter(t, database, "the pass's raise", passed); ended {
						t.Fatalf("the start pass answered %v before it waited on OTHER's held lock", early)
					}
					read = startServedRead(testwait.Context(t), served, database.Pool, "OTHER", time.Now())
				} else {
					read = startServedRead(testwait.Context(t), served, database.Pool, "OTHER", time.Now())
					if early, ended, _ := storetest.AwaitOwnerLockWaiter(t, database, "the read's raise", read); ended {
						t.Fatalf("the read answered %+v before its raise waited on OTHER's held lock", early)
					}
					passed = startPass(lifetime, served, database.Pool)
					awaitPassAtSharedRaise(t)
				}
				awaitReadsAtRepair(t, 1)
				stop()
				if err := testwait.Receive(t, "the start pass to return while OTHER's lock is still held", passed); !errors.Is(err, context.Canceled) {
					t.Errorf("the canceled start pass = %v, want context.Canceled", err)
				}
				if waiting == passLed {
					if got := testwait.Receive(t, "the read that joined the pass's raise to be refused", read); !errors.Is(got.err, ErrRaisePending) || got.reads != 1 {
						t.Errorf("a read that joined the canceled raise = %v after %d reads, want ErrRaisePending after one", got.err, got.reads)
					}
					return
				}
				hold.Release()
				if got := testwait.Receive(t, "the read to answer from its own raise", read); got.err != nil || got.reads != 2 || got.answer.VisibilityRevision <= before {
					t.Errorf("the read whose raise the canceled pass had joined = revision %d, %v after %d reads, want above %d after two", got.answer.VisibilityRevision, got.err, got.reads, before)
				}
			})
		}
	})

	t.Run("PostgreSQL frees the owner lock of a raise whose process stops while it holds the lock", func(t *testing.T) {
		const parkedFor = 10 * time.Second
		type session struct {
			pid       uint32
			idleLimit string
			locks     int
			err       error
		}
		for _, raise := range []struct {
			name, parksAt string
			pending       bool
			run           func(ctx context.Context, served *ServedRevisions, pool *store.Pool) error
		}{
			{"a read's raise", "update project_visibility_states", true, func(ctx context.Context, served *ServedRevisions, pool *store.Pool) error {
				return (<-startServedRead(ctx, served, pool, "PRIV", time.Now())).err
			}},
			{"the start pass's raise", "update project_visibility_states", false, func(ctx context.Context, served *ServedRevisions, pool *store.Pool) error {
				return served.raiseInPass(ctx, pool, "PRIV", time.Minute)
			}},
		} {
			t.Run(raise.name, func(t *testing.T) {
				database := seedAccess(t)
				before := storetest.VisibilityStateOf(t, database, "PRIV").Revision
				parked, resume := make(chan session, 1), make(chan struct{})
				gate := storetest.NewStatementGate()
				gate.Arm(func(data pgx.TraceQueryStartData) bool {
					return strings.Contains(data.SQL, raise.parksAt)
				}, func(ctx context.Context, conn *pgx.Conn) {
					var at session
					at.err = conn.QueryRow(ctx, `
						select pg_backend_pid(), current_setting('idle_in_transaction_session_timeout'),
							(select count(*) from pg_locks where pid = pg_backend_pid() and locktype = 'advisory' and granted)
					`).Scan(&at.pid, &at.idleLimit, &at.locks)
					parked <- at
					testwait.Within(resume, parkedFor)
				})
				pool := storetest.Traced(t, database.Pool, gate, map[string]string{"idle_in_transaction_session_timeout": "0"})
				served := NewServedRevisions(time.Minute)
				request := testwait.Context(t)
				ended := make(chan error, 1)
				go func() { ended <- raise.run(request, served, pool) }()
				at := testwait.UntilBeforeAnswer(t, "it to stop just before its write", raise.name, ended, func() (session, bool) {
					select {
					case at := <-parked:
						return at, true
					default:
						return session{}, false
					}
				})
				if at.err != nil || at.locks == 0 || at.idleLimit != "1s" {
					t.Fatalf("%s stopped with %d advisory locks and an idle limit of %q (%v), want PRIV's owner lock and 1s over the session's own 0", raise.name, at.locks, at.idleLimit, at.err)
				}
				testwait.UntilBeforeAnswer(t, "PostgreSQL to end the stopped session", raise.name, ended, func() (int, bool) {
					var sessions int
					if err := database.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity where pid = $1`, int64(at.pid)).Scan(&sessions); err != nil {
						t.Fatalf("read whether backend %d is there: %v", at.pid, err)
					}
					return sessions, sessions == 0
				})
				close(resume)
				if err := testwait.Receive(t, raise.name+" to fail once it goes on", ended); err == nil || errors.Is(err, ErrRaisePending) != raise.pending {
					t.Errorf("%s that went on after PostgreSQL ended its session = %v, want a failure, ErrRaisePending %t", raise.name, err, raise.pending)
				}
				if held := storetest.VisibilityStateOf(t, database, "PRIV").Revision; held != before {
					t.Errorf("PRIV's row holds %d after the ended raise, want its previous %d", held, before)
				}
				got := testwait.Receive(t, "a later read to raise PRIV with the freed lock", startServedRead(testwait.Context(t), served, database.Pool, "PRIV", time.Now()))
				if got.err != nil || got.reads != 2 || got.answer.VisibilityRevision <= before {
					t.Errorf("a read after the ended raise = revision %d, %v after %d reads, want above %d after a raise of its own and two reads", got.answer.VisibilityRevision, got.err, got.reads, before)
				}
			})
		}
	})

	t.Run("ReadAtServedRevision raises a row below the floor", func(t *testing.T) {
		database := seedAccess(t)
		execState(t, database, `update project_visibility_states set closing = true where project_key = 'PUB'`)
		served := NewServedRevisions(time.Minute)
		alreadyRaised(t, database, served, "OTHER")
		readBelowTheFloor(t, database, served, "PUB", func(ctx context.Context, q store.Queryer) (model.ProjectAccess, error) {
			return readProject(ctx, q, "PUB")
		}, accessRevision, func(answer model.ProjectAccess) bool { return answer.Closing }, true)
		readBelowTheFloor(t, database, served, "PRIV", func(ctx context.Context, q store.Queryer) (model.AccessAnswer, error) {
			return Answer(ctx, q, "PRIV", carol)
		}, func(answer model.AccessAnswer) int64 { return answer.VisibilityRevision }, func(answer model.AccessAnswer) bool { return answer.Closing }, false)

		held := storetest.VisibilityStateOf(t, database, "OTHER").Revision
		reads := 0
		answer, err := ReadAtServedRevision(ctx, served, database.Pool, "OTHER", time.Now(), accessRevision, func(ctx context.Context, q store.Queryer) (model.ProjectAccess, error) {
			reads++
			return readProject(ctx, q, "OTHER")
		})
		if err != nil || reads != 1 || answer.VisibilityRevision != held {
			t.Errorf("ReadAtServedRevision(OTHER), raised but never served, = revision %d, %v after %d reads, want its row's %d after one read and no raise", answer.VisibilityRevision, err, reads, held)
		}
		if got := storetest.VisibilityStateOf(t, database, "OTHER").Revision; got != held {
			t.Errorf("OTHER's row holds %d after a read at no floor, want %d: nothing raises it", got, held)
		}
	})

	t.Run("a visibility write served while a read runs is read again and asks for no repair", func(t *testing.T) {
		const wait = 10 * time.Second
		database := seedAccess(t)
		served := NewServedRevisions(wait)
		served.Served("PUB", storetest.VisibilityStateOf(t, database, "PUB").Revision)
		started := time.Now()
		var written int64
		var rereadBy time.Time
		reads := 0
		answer, err := ReadAtServedRevision(ctx, served, database.Pool, "PUB", started, accessRevision, func(ctx context.Context, q store.Queryer) (model.ProjectAccess, error) {
			reads++
			rereadBy, _ = ctx.Deadline()
			answer, err := readProject(ctx, q, "PUB")
			if reads == 1 {
				execState(t, database, `update projects set visibility = 'private' where key = 'PUB'`)
				written = storetest.VisibilityStateOf(t, database, "PUB").Revision
				served.Served("PUB", written)
				lockstep.HoldOwner(t, database, &lockstep.Hold{Name: "PUB's owner lock, which a repair would wait for"}, store.ProjectOwner("PUB"))
			}
			return answer, err
		})
		if err != nil || reads != 2 || answer.VisibilityRevision != written || answer.Visibility != model.ProjectPrivate {
			t.Errorf("a read that a visibility write outran = %s at revision %d, %v after %d reads, want private at the write's %d after two", answer.Visibility, answer.VisibilityRevision, err, reads, written)
		}
		if !rereadBy.Equal(started.Add(wait)) {
			t.Errorf("the reread's deadline is %s, want %s after the request's arrival: %s", rereadBy, wait, started.Add(wait))
		}
		if held := storetest.VisibilityStateOf(t, database, "PUB").Revision; held != written {
			t.Errorf("PUB's row holds %d after the read, want the write's %d: no restore put it back, so nothing raises it", held, written)
		}
	})

	t.Run("a restore during a read that another read outran is repaired above the higher floor", func(t *testing.T) {
		database := seedAccess(t)
		served := NewServedRevisions(time.Minute)
		base := storetest.VisibilityStateOf(t, database, "PRIV").Revision
		served.Served("PRIV", base)
		reads := 0
		answer, err := ReadAtServedRevision(ctx, served, database.Pool, "PRIV", time.Now(), accessRevision, func(ctx context.Context, q store.Queryer) (model.ProjectAccess, error) {
			reads++
			if reads <= 2 {
				restored := served.Floor("PRIV")
				served.Served("PRIV", restored+aheadOfTheClock)
				execState(t, database, `update project_visibility_states set visibility_revision = $2 where project_key = $1`, "PRIV", restored)
			}
			return readProject(ctx, q, "PRIV")
		})
		highest := base + 2*aheadOfTheClock
		if err != nil || reads != 4 || answer.VisibilityRevision <= highest {
			t.Errorf("a read outrun and restored twice = revision %d, %v after %d reads, want above the highest served %d after the two outrun reads, one below the floor and one after its repair", answer.VisibilityRevision, err, reads, highest)
		}
		if held := storetest.VisibilityStateOf(t, database, "PRIV").Revision; held != answer.VisibilityRevision {
			t.Errorf("PRIV's row holds %d after the repair answered %d", held, answer.VisibilityRevision)
		}
	})

	t.Run("a repair raises above the floor of the moment it raises", func(t *testing.T) {
		database := seedAccess(t)
		served := NewServedRevisions(time.Minute)
		floor := storetest.VisibilityStateOf(t, database, "PRIV").Revision + aheadOfTheClock
		served.Served("PRIV", floor)
		hold := lockstep.HoldOwner(t, database, &lockstep.Hold{Name: "PRIV's owner lock"}, store.ProjectOwner("PRIV"))
		answered := startServedRead(testwait.Context(t), served, database.Pool, "PRIV", time.Now())
		if early, ended, _ := storetest.AwaitOwnerLockWaiter(t, database, "the repair", answered); ended {
			t.Fatalf("the read answered %+v before its repair waited on PRIV's held lock", early)
		}
		higher := floor + aheadOfTheClock
		served.Served("PRIV", higher)
		hold.Release()
		got := testwait.Receive(t, "the read to answer once PRIV's lock is free", answered)
		if got.err != nil || got.reads != 2 || got.answer.VisibilityRevision <= higher {
			t.Errorf("a repair whose floor rose while it waited = revision %d, %v after %d reads, want above %d after one repair and one reread", got.answer.VisibilityRevision, got.err, got.reads, higher)
		}
	})

	t.Run("a read of the old row that asks for a repair after another raised the row raises nothing", func(t *testing.T) {
		database := seedAccess(t)
		served := NewServedRevisions(time.Minute)
		floor := storetest.VisibilityStateOf(t, database, "PRIV").Revision + aheadOfTheClock
		served.Served("PRIV", floor)
		var raised int64
		reads := 0
		answer, err := ReadAtServedRevision(ctx, served, database.Pool, "PRIV", time.Now(), accessRevision, func(ctx context.Context, q store.Queryer) (model.ProjectAccess, error) {
			reads++
			answer, err := readProject(ctx, q, "PRIV")
			if err == nil && reads == 1 {
				raised, err = raiseIn(ctx, database, "PRIV", floor)
			}
			return answer, err
		})
		if err != nil || reads != 2 || answer.VisibilityRevision != raised {
			t.Errorf("a late read of the old row = revision %d, %v after %d reads, want the earlier raise's %d after two", answer.VisibilityRevision, err, reads, raised)
		}
		if held := storetest.VisibilityStateOf(t, database, "PRIV").Revision; held != raised {
			t.Errorf("PRIV's row holds %d after the late read, want the %d the earlier raise left", held, raised)
		}
	})

	t.Run("a project's callers share one raise and wait for it without a connection", func(t *testing.T) {
		const readers = 8
		const noPass, passLeads, passJoins = "", ", in the raise the start pass began", ", beside a start pass that joins their raise"
		for _, callers := range []struct {
			asks, pass, key, other string
			raises                 int
		}{
			{belowTheFloor, noPass, "PRIV", "OTHER", 1},
			{firstAnswer, noPass, "PRIV", "OTHER", 1},
			{firstAnswer, passLeads, "PRIV", "OTHER", 3},
			{firstAnswer, passJoins, "OTHER", "PRIV", 3},
		} {
			t.Run(callers.asks+callers.pass, func(t *testing.T) {
				database := seedAccess(t)
				statements := &storetest.StatementRecorder{}
				reader := storetest.Reopened(t, database, func(config *pgxpool.Config) {
					config.MaxConns, config.MinConns, config.MinIdleConns = 2, 0, 0
					config.ConnConfig.Tracer = statements
				})
				served := NewServedRevisions(time.Minute)
				alreadyRaised(t, database, served, callers.other)
				before := storetest.VisibilityStateOf(t, database, callers.key).Revision
				floor := servedFloor(t, database, served, callers.key, callers.asks)
				hold := lockstep.HoldOwner(t, database, &lockstep.Hold{Name: callers.key + "'s owner lock"}, store.ProjectOwner(callers.key))
				request := testwait.Context(t)
				var passed <-chan error
				if callers.pass == passLeads {
					passed = startPass(request, served, reader.Pool)
					if early, ended, _ := storetest.AwaitOwnerLockWaiter(t, database, "the start pass", passed); ended {
						t.Fatalf("the start pass answered %v before it waited on %s's held lock", early, callers.key)
					}
				}
				var answers []<-chan servedRead
				for range readers {
					answers = append(answers, startServedRead(request, served, reader.Pool, callers.key, time.Now()))
				}
				awaitReadsAtRepair(t, readers)
				testwait.Until(t, "the raise to wait on the held lock", func() (int, bool) {
					waiting, _ := storetest.OwnerLockWaiters(t, database)
					return waiting, waiting > 0
				})
				if callers.pass == passJoins {
					passed = startPass(request, served, reader.Pool)
					awaitPassAtSharedRaise(t)
				}
				if held := reader.Pool.Stat().AcquiredConns(); held != 1 {
					t.Fatalf("%d reads of %s and its held raise keep %d connections, want the raise's alone", readers, callers.key, held)
				}
				other := testwait.Receive(t, "the other project's read to answer while the raise is held", startServedRead(request, served, reader.Pool, callers.other, time.Now()))
				if other.err != nil || other.answer.Project != callers.other {
					t.Errorf("%s's read while %s's raise is held = %+v, %v, want its access", callers.other, callers.key, other.answer, other.err)
				}
				hold.Release()
				var got []servedRead
				for _, answered := range answers {
					got = append(got, testwait.Receive(t, "every read to answer once the lock is free", answered))
				}
				if passed != nil {
					if err := testwait.Receive(t, "the start pass to answer once the lock is free", passed); err != nil {
						t.Errorf("the start pass that shared %s's raise = %v, want nil", callers.key, err)
					}
				}
				held := storetest.VisibilityStateOf(t, database, callers.key).Revision
				for _, read := range got {
					if read.err != nil || read.reads != 2 || read.answer.VisibilityRevision != held || held <= max(before, floor) {
						t.Errorf("a read of %s = revision %d, %v after %d reads, want the one raise's %d, above the row's %d and the floor %d, after two", callers.key, read.answer.VisibilityRevision, read.err, read.reads, held, before, floor)
					}
				}
				raises := 0
				for _, sql := range statements.Statements() {
					if sql == "begin" {
						raises++
					}
				}
				if raises != callers.raises {
					t.Errorf("the callers began %d raises, want %d: one for each project raised or visited", raises, callers.raises)
				}
			})
		}
	})

	t.Run("a failed raise refuses every read that waits for it, and none reads again", func(t *testing.T) {
		const readers = 4
		const updateFails, lockHeld = "its update fails", "its lock stays held"
		for _, failure := range []struct {
			name, asks string
			wait       time.Duration
			logged     int
		}{
			{updateFails, belowTheFloor, time.Minute, 1},
			{updateFails, firstAnswer, time.Minute, 1},
			{lockHeld, belowTheFloor, 4 * time.Second, 0},
			{lockHeld, firstAnswer, 4 * time.Second, 0},
		} {
			t.Run(failure.asks+", "+failure.name, func(t *testing.T) {
				database := seedAccess(t)
				if failure.name == updateFails {
					failEveryRaise(t, database)
				}
				served := NewServedRevisions(failure.wait)
				before := storetest.VisibilityStateOf(t, database, "PRIV").Revision
				floor := servedFloor(t, database, served, "PRIV", failure.asks)
				logs := &logtest.Recorder{}
				logtest.SetDefault(t, logs)
				hold := lockstep.HoldOwner(t, database, &lockstep.Hold{Name: "PRIV's owner lock"}, store.ProjectOwner("PRIV"))
				request := testwait.Context(t)
				var answers []<-chan servedRead
				for range readers {
					answered := make(chan servedRead, 1)
					answers = append(answers, answered)
					go func() {
						var got servedRead
						got.answer, got.err = ReadAtServedRevision(request, served, database.Pool, "PRIV", time.Now(), accessRevision, func(ctx context.Context, q store.Queryer) (model.ProjectAccess, error) {
							got.reads++
							if got.reads > 1 {
								return model.ProjectAccess{}, errors.New("a failed shared repair must not read again")
							}
							return readProject(ctx, q, "PRIV")
						})
						answered <- got
					}()
				}
				if failure.name == updateFails {
					awaitReadsAtRepair(t, readers)
					hold.Release()
				}
				for _, answered := range answers {
					got := testwait.Receive(t, "every read that waits for the failed repair to be refused", answered)
					if !errors.Is(got.err, ErrRaisePending) || got.reads != 1 {
						t.Errorf("a read whose repair failed = %v after %d reads, want ErrRaisePending after its first alone", got.err, got.reads)
					}
				}
				served.WaitRepairs()
				if causes := repairErrors(logs); len(causes) != failure.logged {
					t.Errorf("the failed repair of %d reads logged ERROR with %v, want %d", readers, causes, failure.logged)
				}
				if got, raised := served.Floor("PRIV"), served.minimum("PRIV"); got != floor || raised != floor {
					t.Errorf("the refused reads left the served floor %d and the highest served or raised revision %d, want both at the previous %d", got, raised, floor)
				}
				if got := storetest.VisibilityStateOf(t, database, "PRIV").Revision; got != before {
					t.Errorf("the failed repair left revision %d, want the previous %d", got, before)
				}
			})
		}
	})

	t.Run("a request that ends leaves the repair it started to the project's other reads", func(t *testing.T) {
		database := seedAccess(t)
		reader := storetest.Reopened(t, database, func(config *pgxpool.Config) {
			config.MaxConns, config.MinConns, config.MinIdleConns = 2, 0, 0
		})
		served := NewServedRevisions(time.Minute)
		floor := storetest.VisibilityStateOf(t, database, "PRIV").Revision + aheadOfTheClock
		served.Served("PRIV", floor)
		hold := lockstep.HoldOwner(t, database, &lockstep.Hold{Name: "PRIV's owner lock"}, store.ProjectOwner("PRIV"))
		request, endRequest := context.WithCancel(testwait.Context(t))
		defer endRequest()
		first := startServedRead(request, served, reader.Pool, "PRIV", time.Now())
		if early, ended, _ := storetest.AwaitOwnerLockWaiter(t, database, "the repair", first); ended {
			t.Fatalf("the read answered %+v before its repair waited on PRIV's held lock", early)
		}
		var backend uint32
		if err := hold.Tx.QueryRow(ctx, `select pid from pg_locks where not granted and pg_backend_pid() = any(pg_blocking_pids(pid))`).Scan(&backend); err != nil {
			t.Fatalf("read the repair's backend: %v", err)
		}
		other := startServedRead(testwait.Context(t), served, reader.Pool, "PRIV", time.Now())
		awaitReadsAtRepair(t, 2)
		endRequest()
		if got := testwait.Receive(t, "the ended request's read to answer", first); !errors.Is(got.err, context.Canceled) || errors.Is(got.err, ErrRaisePending) {
			t.Errorf("the ended request's read = %v, want context.Canceled alone", got.err)
		}
		hold.Release()
		got := testwait.Receive(t, "the other read to answer once PRIV's lock is free", other)
		if got.err != nil || got.reads != 2 || got.answer.VisibilityRevision <= floor {
			t.Errorf("the other read = revision %d, %v after %d reads, want above the floor %d after two", got.answer.VisibilityRevision, got.err, got.reads, floor)
		}
		var alive bool
		if err := database.Pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity where pid = $1)`, backend).Scan(&alive); err != nil || !alive {
			t.Errorf("the repair's backend %d is alive: %t (%v), want the request's end to leave its connection open", backend, alive, err)
		}
	})

	t.Run("a second restore immediately after a raise's commit is repaired again", func(t *testing.T) {
		for _, asks := range []string{belowTheFloor, firstAnswer} {
			t.Run(asks, func(t *testing.T) {
				database := seedAccess(t)
				served := NewServedRevisions(time.Minute)
				floor := servedFloor(t, database, served, "PRIV", asks)
				tracer := storetest.NewCommitBetweenReads("commit")
				traced := storetest.TracedStore(t, database, tracer)
				var raised int64
				tracer.Arm(func() {
					if got := served.Floor("PRIV"); got != floor {
						t.Errorf("the raise recorded revision %d, which no read answered, want the previous floor %d", got, floor)
					}
					if err := database.Pool.QueryRow(ctx, `select visibility_revision from project_visibility_states where project_key = 'PRIV'`).Scan(&raised); err != nil {
						t.Errorf("read PRIV's row after the raise's commit: %v", err)
					}
					if _, err := database.Pool.Exec(ctx, `update project_visibility_states set visibility_revision = 1 where project_key = 'PRIV'`); err != nil {
						t.Errorf("restore PRIV's row after the raise's commit: %v", err)
					}
				})
				reads := 0
				answer, err := ReadAtServedRevision(ctx, served, traced.Pool, "PRIV", time.Now(), accessRevision, func(ctx context.Context, q store.Queryer) (model.ProjectAccess, error) {
					reads++
					return readProject(ctx, q, "PRIV")
				})
				if err != nil {
					t.Fatalf("ReadAtServedRevision through the restore = %v", err)
				}
				if !tracer.Fired() || reads != 3 {
					t.Fatalf("the commit restore fired %t after %d reads, want a restore at commit and three reads", tracer.Fired(), reads)
				}
				if answer.VisibilityRevision <= raised || raised <= floor {
					t.Errorf("the answer after the second restore has revision %d, want above the first raise's %d, itself above the served floor %d", answer.VisibilityRevision, raised, floor)
				}
				if got := storetest.VisibilityStateOf(t, database, "PRIV").Revision; got != answer.VisibilityRevision {
					t.Errorf("PRIV's row holds %d after the second raise, want the answer's %d", got, answer.VisibilityRevision)
				}
				if got := served.Floor("PRIV"); got != answer.VisibilityRevision {
					t.Errorf("the answer has revision %d, but the served floor is %d", answer.VisibilityRevision, got)
				}
			})
		}
	})

	t.Run("repair restores the reread and the next write's statement timeout", func(t *testing.T) {
		database := seedAccess(t)
		recorded := storetest.RecordStatementTimeouts(t, database, "project_visibility_states", "update")
		execState(t, database, `
			alter function public.owner_lock(text, integer, text[], double precision, double precision)
			rename to visibility_repair_owner_lock
		`)
		execState(t, database, `
			create function public.owner_lock(lock_mode text, lock_namespace integer, lock_keys text[],
				legacy_window_secs double precision, mark_window_secs double precision)
			returns table (locked_key text, legacy_fleet boolean)
			language plpgsql as $$
			begin
				insert into statement_timeouts_seen (milliseconds)
				select setting::bigint from pg_settings where name = 'statement_timeout';
				return query select * from public.visibility_repair_owner_lock(
					lock_mode, lock_namespace, lock_keys, legacy_window_secs, mark_window_secs);
			end $$
		`)
		reader := storetest.Reopened(t, database, func(config *pgxpool.Config) {
			config.MaxConns = 1
			config.MinConns = 0
			config.MinIdleConns = 0
			config.ConnConfig.RuntimeParams["statement_timeout"] = "3s"
		})
		served := NewServedRevisions(time.Minute)
		floor := storetest.VisibilityStateOf(t, database, "PRIV").Revision + aheadOfTheClock
		served.Served("PRIV", floor)
		var bounds []time.Duration
		var sessions []uint32
		answer, err := ReadAtServedRevision(ctx, served, reader.Pool, "PRIV", time.Now(), accessRevision, func(ctx context.Context, q store.Queryer) (model.ProjectAccess, error) {
			bounds = append(bounds, storetest.StatementTimeoutIn(t, q, "inside the visibility read"))
			var pid uint32
			if err := q.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
				return model.ProjectAccess{}, err
			}
			sessions = append(sessions, pid)
			return readProject(ctx, q, "PRIV")
		})
		if err != nil || answer.VisibilityRevision <= floor {
			t.Fatalf("ReadAtServedRevision = %+v, %v, want an answer above %d", answer, err, floor)
		}
		if !slices.Equal(bounds, []time.Duration{3 * time.Second, 3 * time.Second}) {
			t.Errorf("the read and reread ran under %v, want the connection's ordinary 3s for both", bounds)
		}
		if len(sessions) != 2 || sessions[0] != sessions[1] {
			t.Errorf("the read and reread used sessions %v, want the single pooled connection", sessions)
		}
		if _, err := reader.Pool.Exec(ctx, `update project_visibility_states set visibility_revision = visibility_revision + 1 where project_key = 'PRIV'`); err != nil {
			t.Fatalf("write after repair: %v", err)
		}
		if got := recorded(reader.Pool); !slices.Equal(got, []time.Duration{30 * time.Second, 30 * time.Second, 3 * time.Second}) {
			t.Errorf("the owner lock, repair update and next write ran under %v, want 30s, 30s and the ordinary 3s", got)
		}
	})

	t.Run("a normal first read timeout remains a database error", func(t *testing.T) {
		database := seedAccess(t)
		pool := storetest.Traced(t, database.Pool, &storetest.StatementCounter{}, map[string]string{"statement_timeout": "100ms"})
		served := NewServedRevisions(time.Second)
		_, err := ReadAtServedRevision(ctx, served, pool, "PRIV", time.Now(), accessRevision, func(ctx context.Context, q store.Queryer) (model.ProjectAccess, error) {
			var waited any
			err := q.QueryRow(ctx, `select pg_sleep(60)`).Scan(&waited)
			return model.ProjectAccess{}, err
		})
		if !store.ReadSQLState(err).Is(pgerrcode.QueryCanceled) || errors.Is(err, ErrRaisePending) {
			t.Errorf("a normal first read timeout = %v, want its database cancellation without ErrRaisePending", err)
		}
		if got := served.Floor("PRIV"); got != 0 {
			t.Errorf("a failed first read recorded revision %d, want none", got)
		}
	})

	t.Run("a read only repair fails closed and logs its project and cause", func(t *testing.T) {
		database := seedAccess(t)
		reader := storetest.Reopened(t, database, func(config *pgxpool.Config) {
			config.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
		})
		served := NewServedRevisions(time.Minute)
		floor := storetest.VisibilityStateOf(t, database, "PRIV").Revision + aheadOfTheClock
		served.Served("PRIV", floor)
		logs := &logtest.Recorder{}
		logtest.SetDefault(t, logs)
		reads := 0
		_, err := ReadAtServedRevision(ctx, served, reader.Pool, "PRIV", time.Now(), accessRevision, func(ctx context.Context, q store.Queryer) (model.ProjectAccess, error) {
			reads++
			return readProject(ctx, q, "PRIV")
		})
		if !errors.Is(err, ErrRaisePending) || !store.ReadSQLState(err).Is(pgerrcode.ReadOnlySQLTransaction) {
			t.Errorf("a read-only repair = %v, want ErrRaisePending retaining the read-only cause", err)
		}
		if reads != 1 || served.Floor("PRIV") != floor {
			t.Errorf("the failed repair made %d reads and recorded %d, want one read and the previous floor %d", reads, served.Floor("PRIV"), floor)
		}
		requireRepairErrorLog(t, logs, pgerrcode.ReadOnlySQLTransaction)
	})

	t.Run("a repair canceled without an expired wait logs its cause", func(t *testing.T) {
		database := seedAccess(t)
		execState(t, database, `
			create function cancel_visibility_repair() returns trigger language plpgsql as $$
			begin
				raise exception using errcode = '57014', message = 'repair canceled externally';
			end $$
		`)
		execState(t, database, `
			create trigger cancel_visibility_repair before update on project_visibility_states
			for each statement execute function cancel_visibility_repair()
		`)
		served := NewServedRevisions(time.Minute)
		floor := storetest.VisibilityStateOf(t, database, "PRIV").Revision + aheadOfTheClock
		served.Served("PRIV", floor)
		logs := &logtest.Recorder{}
		logtest.SetDefault(t, logs)
		_, err := ReadAtServedRevision(ctx, served, database.Pool, "PRIV", time.Now(), accessRevision, func(ctx context.Context, q store.Queryer) (model.ProjectAccess, error) {
			return readProject(ctx, q, "PRIV")
		})
		if !errors.Is(err, ErrRaisePending) || !store.ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
			t.Errorf("an externally canceled repair = %v, want ErrRaisePending retaining query_canceled", err)
		}
		requireRepairErrorLog(t, logs, pgerrcode.QueryCanceled)
	})

	t.Run("a failed later read refuses, records no answer and keeps the committed raise", func(t *testing.T) {
		for _, reread := range []struct {
			failure string
			outrun  bool
		}{
			{failure: "database error"},
			{failure: "missing project"},
			{failure: "request canceled"},
			{failure: "database error", outrun: true},
			{failure: "missing project", outrun: true},
			{failure: "request canceled", outrun: true},
		} {
			name := reread.failure
			if reread.outrun {
				name += " with no repair, after another read outran the first"
			}
			t.Run(name, func(t *testing.T) {
				database := seedAccess(t)
				before := storetest.VisibilityStateOf(t, database, "PRIV").Revision
				served := NewServedRevisions(time.Minute)
				floor := before + aheadOfTheClock
				if !reread.outrun {
					served.Served("PRIV", floor)
				}
				logs := &logtest.Recorder{}
				logtest.SetDefault(t, logs)
				request, cancel := context.WithCancel(ctx)
				defer cancel()
				reads := 0
				_, err := ReadAtServedRevision(request, served, database.Pool, "PRIV", time.Now(), accessRevision, func(ctx context.Context, q store.Queryer) (model.ProjectAccess, error) {
					reads++
					if reads == 1 {
						served.Served("PRIV", floor)
						return readProject(ctx, q, "PRIV")
					}
					switch reread.failure {
					case "database error":
						var n int
						err := q.QueryRow(ctx, `select 1 / 0`).Scan(&n)
						return model.ProjectAccess{}, err
					case "missing project":
						return readProject(ctx, q, "NOPE")
					default:
						cancel()
						return readProject(ctx, q, "PRIV")
					}
				})
				switch reread.failure {
				case "database error":
					if !errors.Is(err, ErrRaisePending) || !store.ReadSQLState(err).Is(pgerrcode.DivisionByZero) {
						t.Errorf("a later read's failure = %v, want ErrRaisePending retaining division_by_zero", err)
					}
					requireRepairErrorLog(t, logs, pgerrcode.DivisionByZero)
				case "missing project":
					if !errors.Is(err, ErrProjectNotFound) || errors.Is(err, ErrRaisePending) {
						t.Errorf("a project missing at a later read = %v, want ErrProjectNotFound alone", err)
					}
				case "request canceled":
					if !errors.Is(err, context.Canceled) || errors.Is(err, ErrRaisePending) {
						t.Errorf("a request canceled at a later read = %v, want context.Canceled alone", err)
					}
				}
				if reads != 2 || served.Floor("PRIV") != floor {
					t.Errorf("the refused read made %d reads and recorded %d, want two reads and the previous floor %d", reads, served.Floor("PRIV"), floor)
				}
				held := storetest.VisibilityStateOf(t, database, "PRIV").Revision
				if reread.outrun && held != before {
					t.Errorf("PRIV's row holds %d after a read that needed no repair, want the previous %d", held, before)
				}
				if !reread.outrun && held <= floor {
					t.Errorf("PRIV's row holds %d after its repair committed, want above the floor %d", held, floor)
				}
			})
		}
	})

	t.Run("a raise's commit failure refuses the read and leaves the raise owed", func(t *testing.T) {
		for _, asks := range []string{belowTheFloor, firstAnswer} {
			t.Run(asks, func(t *testing.T) {
				database := seedAccess(t)
				execState(t, database, `create table repair_commit (project_key text references projects(key) deferrable initially deferred)`)
				execState(t, database, `
					create function fail_repair_commit() returns trigger language plpgsql as $$
					begin
						insert into repair_commit (project_key) values ('NOPE');
						return null;
					end $$
				`)
				execState(t, database, `
					create trigger fail_repair_commit after update on project_visibility_states
					for each statement execute function fail_repair_commit()
				`)
				before := storetest.VisibilityStateOf(t, database, "PRIV").Revision
				served := NewServedRevisions(time.Minute)
				floor := servedFloor(t, database, served, "PRIV", asks)
				logs := &logtest.Recorder{}
				logtest.SetDefault(t, logs)
				reads := 0
				_, err := ReadAtServedRevision(ctx, served, database.Pool, "PRIV", time.Now(), accessRevision, func(ctx context.Context, q store.Queryer) (model.ProjectAccess, error) {
					reads++
					if reads > 1 {
						return model.ProjectAccess{}, errors.New("a failed commit must not read again")
					}
					return readProject(ctx, q, "PRIV")
				})
				if !errors.Is(err, ErrRaisePending) || !store.ReadSQLState(err).Is(pgerrcode.ForeignKeyViolation) {
					t.Errorf("a failed raise commit = %v, want ErrRaisePending retaining foreign_key_violation", err)
				}
				if reads != 1 || served.Floor("PRIV") != floor || served.minimum("PRIV") != floor {
					t.Errorf("the failed commit made %d reads and left the served floor %d and the highest served or raised revision %d, want the first read alone and both at the previous %d", reads, served.Floor("PRIV"), served.minimum("PRIV"), floor)
				}
				if got := storetest.VisibilityStateOf(t, database, "PRIV").Revision; got != before {
					t.Errorf("the failed commit left revision %d, want the previous %d", got, before)
				}
				requireRepairErrorLog(t, logs, pgerrcode.ForeignKeyViolation)
			})
		}
	})

	t.Run("a read that its deadline ends is refused without an ERROR", func(t *testing.T) {
		const connectionHeld, rereadHeld = "while it waits for the pool's only connection", "while it rereads"
		for _, held := range []struct {
			waiting string
			wait    time.Duration
			reads   int
		}{
			{connectionHeld, time.Second, 1},
			{rereadHeld, 5 * time.Second, 2},
		} {
			waiting, wait, wantReads := held.waiting, held.wait, held.reads
			t.Run(waiting, func(t *testing.T) {
				database := seedAccess(t)
				request, end := context.WithCancel(testwait.Context(t))
				defer end()
				requireOwnDeadline := func(waiting context.Context) {
					requestEnds, _ := request.Deadline()
					if ends, bounded := waiting.Deadline(); !bounded || ends.Equal(requestEnds) {
						t.Errorf("a wait after the first read has no deadline but the request's, so only the request's end would stop it")
						end()
					}
				}
				var held *pgxpool.Conn
				reader := storetest.Reopened(t, database, func(config *pgxpool.Config) {
					config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
					config.ConnConfig.Tracer = onAcquire(func(ctx context.Context) {
						if held != nil {
							requireOwnDeadline(ctx)
						}
					})
				})
				before := storetest.VisibilityStateOf(t, database, "PRIV").Revision
				served := NewServedRevisions(wait)
				floor := before + aheadOfTheClock
				served.Served("PRIV", floor)
				logs := &logtest.Recorder{}
				logtest.SetDefault(t, logs)
				reads := 0
				_, err := ReadAtServedRevision(request, served, reader.Pool, "PRIV", time.Now(), accessRevision, func(ctx context.Context, q store.Queryer) (model.ProjectAccess, error) {
					reads++
					if reads == 2 {
						requireOwnDeadline(ctx)
						var slept any
						err := q.QueryRow(ctx, `select pg_sleep(60)`).Scan(&slept)
						return model.ProjectAccess{}, err
					}
					answer, err := readProject(ctx, q, "PRIV")
					if err != nil || waiting == rereadHeld {
						return answer, err
					}
					held, err = reader.Pool.Acquire(request)
					if err != nil {
						return answer, err
					}
					t.Cleanup(held.Release)
					return answer, nil
				})
				if !errors.Is(err, ErrRaisePending) {
					t.Errorf("a read held past its deadline = %v, want ErrRaisePending while it is still held", err)
				}
				if reads != wantReads {
					t.Errorf("the refused read made %d reads, want %d", reads, wantReads)
				}
				served.WaitRepairs()
				if causes := repairErrors(logs); len(causes) != 0 {
					t.Errorf("a read and a repair that ran out of time logged ERROR with %v, want none: an expired wait is no fault", causes)
				}
				if got := served.Floor("PRIV"); got != floor {
					t.Errorf("the refused read recorded revision %d, want the previous floor %d", got, floor)
				}
				if got := storetest.VisibilityStateOf(t, database, "PRIV").Revision; (got > floor) != (waiting == rereadHeld) {
					t.Errorf("PRIV's row holds %d, want above the floor %d only where the repair got its connection", got, floor)
				}
			})
		}
	})

	t.Run("PostgreSQL ends a repair held at the lock and then at the row, and its connection survives", func(t *testing.T) {
		const wait = 6 * time.Second
		database := seedAccess(t)
		reader := storetest.SingleConnection(t, database)
		served := NewServedRevisions(wait)
		served.Served("PRIV", storetest.VisibilityStateOf(t, database, "PRIV").Revision+aheadOfTheClock)
		logs := &logtest.Recorder{}
		logtest.SetDefault(t, logs)
		backend := func() (pid uint32) {
			if err := reader.Pool.QueryRow(testwait.Context(t), `select pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatalf("read the pool's only backend: %v", err)
			}
			return pid
		}
		before := backend()
		lock := lockstep.HoldOwner(t, database, &lockstep.Hold{Name: "PRIV's owner lock"}, store.ProjectOwner("PRIV"))
		lockstep.HoldRow(t, database, &lockstep.Hold{Name: "PRIV's state row"}, `select 1 from project_visibility_states where project_key = 'PRIV' for update`)
		answered := startServedRead(testwait.Context(t), served, reader.Pool, "PRIV", time.Now().Add(wait))
		if early, ended, _ := storetest.AwaitOwnerLockWaiter(t, database, "the repair", answered); ended {
			t.Fatalf("the read answered %+v before its repair waited on PRIV's held lock", early)
		}
		testwait.Span(t, time.Second, "the update must get a bound of its own and not what the lock wait left of a shared one, so the lock wait has to use some time up; "+
			"the waiter stays queued meanwhile, synctest does not reach a Postgres backend, and the later action, the lock's release, is what the span delays")
		lock.Release()
		got := testwait.Receive(t, "the read to be refused while PRIV's state row is held", answered)
		if !errors.Is(got.err, ErrRaisePending) || !store.ReadSQLState(got.err).Is(pgerrcode.QueryCanceled) {
			t.Errorf("a repair held at the row = %v, want ErrRaisePending retaining PostgreSQL's own cancel", got.err)
		}
		if causes := repairErrors(logs); len(causes) != 0 {
			t.Errorf("a repair that PostgreSQL's timeout ended logged ERROR with %v, want none", causes)
		}
		if after := backend(); after != before {
			t.Errorf("the pool's only connection has backend %d after the refusal, want the %d from before: a cancel from the client closes it", after, before)
		}
	})

	t.Run("PostgreSQL ends a raise's lock wait where the session's default statement_timeout equals the raise's own", func(t *testing.T) {
		const wait = 2 * time.Second
		database := seedAccess(t)
		reader := storetest.Reopened(t, database, func(config *pgxpool.Config) {
			config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
			config.ConnConfig.RuntimeParams["statement_timeout"] = "1s"
		})
		backend := func() (pid uint32) {
			if err := reader.Pool.QueryRow(testwait.Context(t), `select pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatalf("read the pool's only backend: %v", err)
			}
			return pid
		}
		before := backend()
		lockstep.HoldOwner(t, database, &lockstep.Hold{Name: "PRIV's owner lock"}, store.ProjectOwner("PRIV"))
		got := testwait.Receive(t, "the read to be refused while PRIV's lock is held",
			startServedRead(testwait.Context(t), NewServedRevisions(wait), reader.Pool, "PRIV", time.Now().Add(testwait.UntilGiveUp(t))))
		if !errors.Is(got.err, ErrRaisePending) || !store.ReadSQLState(got.err).Is(pgerrcode.LockNotAvailable) {
			t.Errorf("a raise held at the lock = %v, want ErrRaisePending retaining PostgreSQL's own lock_not_available", got.err)
		}
		if after := backend(); after != before {
			t.Errorf("the pool's only connection has backend %d after the refusal, want the %d from before: a cancel from the client closes it", after, before)
		}
	})

	t.Run("a raise past the limit waits for a slot without a connection", func(t *testing.T) {
		database := seedAccess(t)
		reader := storetest.Reopened(t, database, func(config *pgxpool.Config) {
			config.MaxConns, config.MinConns, config.MinIdleConns = 3, 0, 0
		})
		served := NewServedRevisions(time.Minute)
		served.slots = make(chan struct{}, 1)
		alreadyRaised(t, database, served, "PUB")
		hold := lockstep.HoldOwner(t, database, &lockstep.Hold{Name: "OTHER's owner lock"}, store.ProjectOwner("OTHER"))
		request := testwait.Context(t)
		locked := startServedRead(request, served, reader.Pool, "OTHER", time.Now())
		if early, ended, _ := storetest.AwaitOwnerLockWaiter(t, database, "the raise of OTHER", locked); ended {
			t.Fatalf("OTHER's read answered %+v before its raise waited on OTHER's held lock", early)
		}
		next := startServedRead(request, served, reader.Pool, "PRIV", time.Now())
		awaitReadsAtRepair(t, 2)
		testwait.Quiet(t, "PRIV's read, whose raise needs the slot that OTHER's holds", next, time.Second,
			"PRIV's lock is free, so only the wait for a slot can hold its raise, which reports nothing while it waits")
		if held := reader.Pool.Stat().AcquiredConns(); held != 1 {
			t.Errorf("OTHER's held raise and PRIV's waiting one keep %d connections, want OTHER's alone", held)
		}
		raised := testwait.Receive(t, "a project already raised to answer while the slot is held", startServedRead(request, served, reader.Pool, "PUB", time.Now()))
		if raised.err != nil || raised.reads != 1 {
			t.Errorf("PUB's read while the slot is held = %v after %d reads, want an answer after one", raised.err, raised.reads)
		}
		hold.Release()
		for key, answered := range map[string]<-chan servedRead{"OTHER": locked, "PRIV": next} {
			if got := testwait.Receive(t, key+"'s read to answer once the slot is free", answered); got.err != nil || got.reads != 2 {
				t.Errorf("%s's read once the slot is free = %v after %d reads, want an answer after two", key, got.err, got.reads)
			}
		}
	})

	t.Run("a read's raise leaves the wait for a slot while both its statements still have their time", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const wait = time.Second
			pool, connects := unreachedPool(t)
			logs := &logtest.Recorder{}
			logtest.SetDefault(t, logs)
			served := NewServedRevisions(wait)
			served.slots = make(chan struct{}, 1)
			served.slots <- struct{}{}
			began := time.Now()
			err := served.repair(pool, "PRIV")
			if left := 2*wait - time.Since(began); !errors.Is(err, errRaiseSlotWait) || left != wait {
				t.Errorf("a raise with no slot = %v with %s of its limit left, want errRaiseSlotWait with %s: two statements of %s", err, left, wait, wait/2)
			}
			if *connects != 0 {
				t.Errorf("a raise with no slot opened %d connections, want none", *connects)
			}
			if causes := repairErrors(logs); len(causes) != 0 {
				t.Errorf("an expired wait for a slot logged ERROR with %v, want none", causes)
			}
		})
	})

	t.Run("a process raises at most half as many projects at once as the shared pool has connections", func(t *testing.T) {
		slots, shared := cap(NewServedRevisions(0).slots), store.NewPool(nil).Sizes().Shared
		if slots < 1 || 2*slots > int(shared) {
			t.Errorf("a process raises %d projects at once of a shared pool of %d, want at least one and at most half", slots, shared)
		}
	})

	t.Run("a panic in a raise refuses its project's reads, and the start pass raises the others", func(t *testing.T) {
		const byRead, byPass = "a read's raise", "the start pass's raise"
		for _, raise := range []string{byRead, byPass} {
			t.Run(raise, func(t *testing.T) {
				database := seedAccess(t)
				before := revisionsOf(t, database)
				gate := storetest.NewStatementGate()
				gate.Arm(func(data pgx.TraceQueryStartData) bool {
					return strings.Contains(data.SQL, "update project_visibility_states")
				}, func(context.Context, *pgx.Conn) { panic("the raise breaks") })
				reader := storetest.Reopened(t, database, func(config *pgxpool.Config) {
					config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
					config.ConnConfig.Tracer = gate
				})
				logs := &logtest.Recorder{}
				logtest.SetDefault(t, logs)
				served := NewServedRevisions(time.Minute)
				served.slots = make(chan struct{}, 1)
				request := testwait.Context(t)
				broken := "PRIV"
				if raise == byRead {
					if got := testwait.Receive(t, "the read whose raise panicked", startServedRead(request, served, reader.Pool, broken, time.Now())); !errors.Is(got.err, ErrRaisePending) || got.reads != 1 {
						t.Errorf("a read whose raise panicked = %v after %d reads, want ErrRaisePending after one", got.err, got.reads)
					}
				} else {
					broken = "OTHER"
					if err := testwait.Receive(t, "the start pass to go on past the panic", startPass(request, served, reader.Pool)); err != nil {
						t.Errorf("the start pass whose first raise panicked = %v, want nil: it raises that project again after the others", err)
					}
				}
				panics := 0
				for _, record := range logs.Records() {
					record.Attrs(func(attr slog.Attr) bool {
						if attr.Key == "project" && attr.Value.String() == broken && record.Level == slog.LevelError {
							panics++
						}
						return true
					})
				}
				if panics != 1 {
					t.Errorf("%d ERROR records name %s, want the panic's one", panics, broken)
				}
				for _, key := range []string{"OTHER", "PRIV", "PUB"} {
					got := testwait.Receive(t, key+"'s read after the panic", startServedRead(request, served, reader.Pool, key, time.Now()))
					if got.err != nil || got.answer.VisibilityRevision <= before[key] {
						t.Errorf("%s's read after the panic = revision %d, %v, want above %d: the panic keeps no slot and no connection", key, got.answer.VisibilityRevision, got.err, before[key])
					}
				}
			})
		}
	})

	t.Run("a later read's deadline counts from the request's arrival", func(t *testing.T) {
		const wait = time.Minute
		database := seedAccess(t)
		served := NewServedRevisions(wait)
		served.Served("PRIV", storetest.VisibilityStateOf(t, database, "PRIV").Revision+aheadOfTheClock)
		started := time.Now().Add(-wait / 2)
		var rereadBy time.Time
		reads := 0
		_, err := ReadAtServedRevision(ctx, served, database.Pool, "PRIV", started, accessRevision, func(ctx context.Context, q store.Queryer) (model.ProjectAccess, error) {
			reads++
			deadline, bounded := ctx.Deadline()
			if reads == 1 && bounded {
				t.Errorf("the first read has the deadline %s, want the request's own context, which has none", deadline)
			}
			rereadBy = deadline
			return readProject(ctx, q, "PRIV")
		})
		if err != nil || reads != 2 {
			t.Fatalf("ReadAtServedRevision below the floor = %v after %d reads, want an answer after two", err, reads)
		}
		if !rereadBy.Equal(started.Add(wait)) {
			t.Errorf("the reread's deadline is %s, want %s after the request's arrival: %s", rereadBy, wait, started.Add(wait))
		}
	})

	t.Run("a read leaves at its own deadline, and the raise it waited for at the raise's own", func(t *testing.T) {
		const wait, late = time.Second, 250 * time.Millisecond
		const awaitingRepair, awaitingFirstRaise, awaitingThePass = "while it waits for the repair", "while it waits for the project's first raise", "while it waits for the start pass's raise"
		const readingAgain, answeredLate = "while it reads again", "while it reads again, though that read then answers"
		for _, held := range []struct {
			waiting         string
			floor           int64
			reads, connects int
			raiseEnds       time.Duration
		}{
			{awaitingRepair, 2, 1, 1, late + 2*wait},
			{awaitingFirstRaise, 0, 1, 1, late + 2*wait},
			{awaitingThePass, 0, 1, 1, 5 * wait},
			{readingAgain, 2, 2, 0, wait},
			{answeredLate, 2, 2, 0, wait},
		} {
			t.Run(held.waiting, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					pool, connects := unreachedPool(t)
					logs := &logtest.Recorder{}
					logtest.SetDefault(t, logs)
					served := NewServedRevisions(wait)
					if held.waiting == awaitingRepair {
						served.Served("PRIV", held.floor)
					}
					started := time.Now()
					if held.waiting == awaitingThePass {
						pass, end := context.WithTimeout(ctx, held.raiseEnds)
						defer end()
						go func() { _ = served.raiseInPass(pass, pool, "PRIV", wait) }()
						synctest.Wait()
					}
					<-time.After(late)
					reads := 0
					_, err := ReadAtServedRevision(ctx, served, pool, "PRIV", started, accessRevision, func(ctx context.Context, _ store.Queryer) (model.ProjectAccess, error) {
						reads++
						if reads > 1 {
							if by, bounded := ctx.Deadline(); !bounded || !by.Equal(started.Add(wait)) {
								return model.ProjectAccess{}, fmt.Errorf("the reread's deadline is %s, want %s after the request's arrival", by, wait)
							}
							<-ctx.Done()
							if held.waiting == answeredLate {
								return model.ProjectAccess{Project: "PRIV", VisibilityRevision: held.floor + 1}, nil
							}
							return model.ProjectAccess{}, ctx.Err()
						}
						if held.reads > 1 {
							served.Served("PRIV", held.floor)
						}
						return model.ProjectAccess{Project: "PRIV", VisibilityRevision: 1}, nil
					})
					if !errors.Is(err, ErrRaisePending) || !errors.Is(err, context.DeadlineExceeded) {
						t.Errorf("a read held past its deadline = %v, want ErrRaisePending by that deadline", err)
					}
					if elapsed := time.Since(started); elapsed != wait {
						t.Errorf("the read was refused %s after the request's arrival, want %s", elapsed, wait)
					}
					if got := served.Floor("PRIV"); got != held.floor {
						t.Errorf("the refused read left the served floor %d, want %d", got, held.floor)
					}
					served.WaitRepairs()
					if elapsed := time.Since(started); elapsed != held.raiseEnds {
						t.Errorf("the last raise ended %s after the request's arrival, want %s", elapsed, held.raiseEnds)
					}
					synctest.Wait()
					if reads != held.reads || *connects != held.connects {
						t.Errorf("the refused read made %d reads and its raise opened %d connections, want %d and %d", reads, *connects, held.reads, held.connects)
					}
					if causes := repairErrors(logs); len(causes) != 0 {
						t.Errorf("the refused read and its raise logged ERROR with %v, want none", causes)
					}
				})
			})
		}
	})

	t.Run("WaitRepairs joins a repair whose request ended, and none starts after it", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const wait = time.Second
			pool, connects := unreachedPool(t)
			logs := &logtest.Recorder{}
			logtest.SetDefault(t, logs)
			served := NewServedRevisions(wait)
			served.Served("PRIV", 2)
			belowTheFloor := func(context.Context, store.Queryer) (model.ProjectAccess, error) {
				return model.ProjectAccess{Project: "PRIV", VisibilityRevision: 1}, nil
			}
			request, cancel := context.WithCancel(ctx)
			defer cancel()
			time.AfterFunc(wait/4, cancel)
			started := time.Now()
			if _, err := ReadAtServedRevision(request, served, pool, "PRIV", started, accessRevision, belowTheFloor); !errors.Is(err, context.Canceled) || errors.Is(err, ErrRaisePending) {
				t.Errorf("the canceled request's read = %v, want context.Canceled alone", err)
			}
			if elapsed := time.Since(started); elapsed != wait/4 {
				t.Errorf("the canceled request's read answered after %s, want at its cancel after %s", elapsed, wait/4)
			}
			served.WaitRepairs()
			if elapsed := time.Since(started); elapsed != 2*wait {
				t.Errorf("WaitRepairs returned %s after the repair began, want the %s at which that repair ends", elapsed, 2*wait)
			}
			if _, err := ReadAtServedRevision(ctx, served, pool, "PRIV", time.Now(), accessRevision, belowTheFloor); !errors.Is(err, ErrRaisePending) {
				t.Errorf("a read below the floor after WaitRepairs = %v, want ErrRaisePending", err)
			}
			if elapsed := time.Since(started); elapsed != 2*wait {
				t.Errorf("the read after WaitRepairs waited %s, want it refused at once", elapsed-2*wait)
			}
			if err := served.raiseInPass(ctx, pool, "PRIV", wait); !errors.Is(err, errRepairsStopped) {
				t.Errorf("a raise of the start pass after WaitRepairs = %v, want it refused", err)
			}
			synctest.Wait()
			if *connects != 1 {
				t.Errorf("the reads' repairs opened %d connections, want the first repair's alone", *connects)
			}
			if causes := repairErrors(logs); len(causes) != 0 {
				t.Errorf("a repair that ran out of time and one refused at the stop logged ERROR with %v, want none", causes)
			}
		})
	})

	t.Run("a raise with no time left is refused before it takes a connection", func(t *testing.T) {
		const slowRead, slowFirstAnswer, requestCanceled, requestEarlier = "the first read outlasts the wait", "a first answer's read outlasts the wait", "the request was canceled", "the request arrived before the call"
		for _, state := range []string{slowRead, slowFirstAnswer, requestCanceled, requestEarlier} {
			t.Run(state, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					pool, connects := unreachedPool(t)
					logs := &logtest.Recorder{}
					logtest.SetDefault(t, logs)
					request, cancel := context.WithCancel(ctx)
					defer cancel()
					served := NewServedRevisions(time.Second)
					floor := int64(0)
					if state != slowFirstAnswer {
						floor = 2
						served.Served("PRIV", floor)
					}
					started := time.Now()
					firstRead := 1250 * time.Millisecond
					if state == requestEarlier {
						<-time.After(500 * time.Millisecond)
						firstRead = 750 * time.Millisecond
					}
					reads := 0
					_, err := ReadAtServedRevision(request, served, pool, "PRIV", started, accessRevision, func(context.Context, store.Queryer) (model.ProjectAccess, error) {
						reads++
						<-time.After(firstRead)
						if state == requestCanceled {
							cancel()
						}
						return model.ProjectAccess{Project: "PRIV", VisibilityRevision: 1}, nil
					})
					switch state {
					case slowRead, slowFirstAnswer, requestEarlier:
						if !errors.Is(err, ErrRaisePending) {
							t.Errorf("a raise due 1.25s after the arrival of a request with 1s = %v, want ErrRaisePending", err)
						}
					case requestCanceled:
						if !errors.Is(err, context.Canceled) || errors.Is(err, ErrRaisePending) {
							t.Errorf("a canceled request whose repair has no time left = %v, want context.Canceled alone", err)
						}
					}
					synctest.Wait()
					if reads != 1 || *connects != 0 {
						t.Errorf("the refused read made %d reads and opened %d connections, want the first read alone and none", reads, *connects)
					}
					if causes := repairErrors(logs); len(causes) != 0 {
						t.Errorf("the refused repair logged ERROR with %v, want none", causes)
					}
					if got := served.Floor("PRIV"); got != floor {
						t.Errorf("the refused raise recorded revision %d, want the previous floor %d", got, floor)
					}
				})
			})
		}
	})

	t.Run("WrittenAnswerAtServedRevision raises only below the floor in the caller's transaction", func(t *testing.T) {
		database := seedAccess(t)
		answer, err := readProject(ctx, database.Pool, "PUB")
		if err != nil {
			t.Fatalf("read PUB's access: %v", err)
		}
		before := storetest.VisibilityStateOf(t, database, "PUB")
		served := NewServedRevisions(time.Minute)
		served.Served("PUB", answer.VisibilityRevision)
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the access write: %v", err)
		}
		defer tx.Rollback(ctx)
		unchanged, err := WrittenAnswerAtServedRevision(ctx, served, tx, answer)
		if err != nil || unchanged.VisibilityRevision != answer.VisibilityRevision {
			t.Fatalf("an answer at the floor = %+v, %v, want revision %d unchanged", unchanged, err, answer.VisibilityRevision)
		}
		floor := answer.VisibilityRevision + aheadOfTheClock
		served.Served("PUB", floor)
		execState(t, database, `update project_visibility_states set closing = true where project_key = 'PUB'`)
		raised, err := WrittenAnswerAtServedRevision(ctx, served, tx, answer)
		if err != nil || raised.VisibilityRevision <= floor || !raised.Closing {
			t.Fatalf("an answer below the floor = %+v, %v, want above %d with the closing mark committed after its read", raised, err, floor)
		}
		if got := served.Floor("PUB"); got != floor {
			t.Errorf("the uncommitted answer moved the served floor to %d, want %d", got, floor)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatalf("roll back the access write: %v", err)
		}
		if held := storetest.VisibilityStateOf(t, database, "PUB"); held.Revision == raised.VisibilityRevision || held.Revision <= before.Revision || !held.Closing {
			t.Errorf("PUB after rollback = %+v, want the committed closing mark without raised revision %d", held, raised.VisibilityRevision)
		}
		if got := served.Floor("PUB"); got != floor {
			t.Errorf("the rolled-back answer moved the served floor to %d, want %d", got, floor)
		}
	})

	t.Run("a project's first written answer raises in the caller's transaction and counts once it is served", func(t *testing.T) {
		for _, committed := range []bool{false, true} {
			t.Run(fmt.Sprintf("committed %t", committed), func(t *testing.T) {
				database := seedAccess(t)
				before := storetest.VisibilityStateOf(t, database, "PUB").Revision
				served := NewServedRevisions(time.Minute)
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the access write: %v", err)
				}
				defer tx.Rollback(ctx)
				if _, err := LockForAccessWrite(ctx, tx, "PUB", "", ""); err != nil {
					t.Fatalf("lock PUB for the access write: %v", err)
				}
				answer, err := readProject(ctx, tx, "PUB")
				if err != nil {
					t.Fatalf("read PUB's access: %v", err)
				}
				raised, err := WrittenAnswerAtServedRevision(ctx, served, tx, answer)
				if err != nil || raised.VisibilityRevision <= before {
					t.Fatalf("PUB's first written answer = %+v, %v, want above its row's %d", raised, err, before)
				}
				wantRow, wantFloor, wantReads := before, int64(0), 2
				if committed {
					if err := tx.Commit(ctx); err != nil {
						t.Fatalf("commit the access write: %v", err)
					}
					served.Served("PUB", raised.VisibilityRevision)
					wantRow, wantFloor, wantReads = raised.VisibilityRevision, raised.VisibilityRevision, 1
				} else if err := tx.Rollback(ctx); err != nil {
					t.Fatalf("roll back the access write: %v", err)
				}
				if row, floor := storetest.VisibilityStateOf(t, database, "PUB").Revision, served.Floor("PUB"); row != wantRow || floor != wantFloor {
					t.Errorf("after the write PUB's row holds %d and its served floor is %d, want %d and %d", row, floor, wantRow, wantFloor)
				}
				got := testwait.Receive(t, "a read after the write to answer", startServedRead(testwait.Context(t), served, database.Pool, "PUB", time.Now()))
				if got.err != nil || got.reads != wantReads || got.answer.VisibilityRevision <= before {
					t.Errorf("a read after the write = revision %d, %v after %d reads, want above %d after %d", got.answer.VisibilityRevision, got.err, got.reads, before, wantReads)
				}
			})
		}
	})

	t.Run("a written answer whose raise fails is refused and leaves the raise owed", func(t *testing.T) {
		const updateFails, waitExpires, projectGone, requestEnded = "its update fails", "its lock wait expires", "the project is gone", "the request ended"
		for _, failure := range []string{updateFails, waitExpires, projectGone, requestEnded} {
			t.Run(failure, func(t *testing.T) {
				database := seedAccess(t)
				answer, err := readProject(ctx, database.Pool, "PRIV")
				if err != nil {
					t.Fatalf("read PRIV's access: %v", err)
				}
				served := NewServedRevisions(time.Minute)
				logs := &logtest.Recorder{}
				logtest.SetDefault(t, logs)
				request, cancel := context.WithCancel(ctx)
				defer cancel()
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the access write: %v", err)
				}
				defer tx.Rollback(ctx)
				switch failure {
				case updateFails:
					failEveryRaise(t, database)
				case waitExpires:
					lockstep.HoldOwner(t, database, &lockstep.Hold{Name: "PRIV's owner lock"}, store.ProjectOwner("PRIV"))
					if _, err := tx.Exec(ctx, `set local lock_timeout = '10ms'`); err != nil {
						t.Fatalf("bound the write's lock waits: %v", err)
					}
				case projectGone:
					answer.Project = "NOPE"
				case requestEnded:
					cancel()
				}
				_, err = WrittenAnswerAtServedRevision(request, served, tx, answer)
				switch failure {
				case updateFails:
					if !errors.Is(err, ErrRaisePending) || !store.ReadSQLState(err).Is(pgerrcode.RaiseException) {
						t.Errorf("a written answer whose raise failed = %v, want ErrRaisePending retaining raise_exception", err)
					}
					requireRepairErrorLog(t, logs, pgerrcode.RaiseException)
				case waitExpires:
					if !errors.Is(err, ErrRaisePending) || !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
						t.Errorf("a written answer whose raise waited too long = %v, want ErrRaisePending retaining lock_not_available", err)
					}
				case projectGone:
					if !errors.Is(err, ErrProjectNotFound) || errors.Is(err, ErrRaisePending) {
						t.Errorf("a written answer of a missing project = %v, want ErrProjectNotFound alone", err)
					}
				case requestEnded:
					if !errors.Is(err, context.Canceled) || errors.Is(err, ErrRaisePending) {
						t.Errorf("a written answer of an ended request = %v, want context.Canceled alone", err)
					}
				}
				if causes := repairErrors(logs); failure != updateFails && len(causes) != 0 {
					t.Errorf("the refused write logged ERROR with %v, want none", causes)
				}
				if raised := served.minimum(answer.Project); raised != 0 {
					t.Errorf("the refused write recorded revision %d, want none: its raise did not commit", raised)
				}
			})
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

func readBelowTheFloor[T any](t *testing.T, database *store.Store, served *ServedRevisions, key string, read func(context.Context, store.Queryer) (T, error), revision func(T) int64, closing func(T) bool, wantClosing bool) {
	t.Helper()
	floor := storetest.VisibilityStateOf(t, database, key).Revision + aheadOfTheClock
	served.Served(key, floor)
	reads := 0
	answer, err := ReadAtServedRevision(context.Background(), served, database.Pool, key, time.Now(), revision, func(ctx context.Context, q store.Queryer) (T, error) {
		reads++
		return read(ctx, q)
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
	if held := storetest.VisibilityStateOf(t, database, key).Revision; held != got {
		t.Errorf("%s's row holds %d after ReadAtServedRevision answered %d", key, held, got)
	}
	if recorded := served.Floor(key); recorded != got {
		t.Errorf("Floor(%s) after ReadAtServedRevision answered %d = %d", key, got, recorded)
	}
}

type servedRead struct {
	answer model.ProjectAccess
	reads  int
	err    error
}

func startServedRead(ctx context.Context, served *ServedRevisions, pool *store.Pool, key string, started time.Time) <-chan servedRead {
	answered := make(chan servedRead, 1)
	go func() {
		var got servedRead
		got.answer, got.err = ReadAtServedRevision(ctx, served, pool, key, started, accessRevision, func(ctx context.Context, q store.Queryer) (model.ProjectAccess, error) {
			got.reads++
			return readProject(ctx, q, key)
		})
		answered <- got
	}()
	return answered
}

func startPass(ctx context.Context, served *ServedRevisions, pool *store.Pool) <-chan error {
	passed := make(chan error, 1)
	go func() { passed <- served.RaiseEveryVisibilityRevision(ctx, pool, time.Minute) }()
	return passed
}

func alreadyRaised(t *testing.T, database *store.Store, served *ServedRevisions, key string) {
	t.Helper()
	served.raised(key, storetest.VisibilityStateOf(t, database, key).Revision)
}

func servedFloor(t *testing.T, database *store.Store, served *ServedRevisions, key, asks string) int64 {
	t.Helper()
	if asks == firstAnswer {
		return 0
	}
	floor := storetest.VisibilityStateOf(t, database, key).Revision + aheadOfTheClock
	served.Served(key, floor)
	return floor
}

func failEveryRaise(t *testing.T, database *store.Store) {
	t.Helper()
	execState(t, database, `
		create function fail_visibility_repair() returns trigger language plpgsql as $$
		begin
			raise exception 'the repair fails';
		end $$
	`)
	execState(t, database, `
		create trigger fail_visibility_repair before update on project_visibility_states
		for each statement execute function fail_visibility_repair()
	`)
}

func awaitReadsAtRepair(t *testing.T, reads int) {
	t.Helper()
	awaitAtSharedRaise(t, "awaitRepair", reads)
}

func awaitPassAtSharedRaise(t *testing.T) {
	t.Helper()
	awaitAtSharedRaise(t, "raiseInPass", 1)
}

func awaitAtSharedRaise(t *testing.T, caller string, count int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d callers to wait for a shared raise in %s", count, caller), func() (int, bool) {
		waiting := 0
		for _, trace := range goroutinetest.Traces() {
			header, stack, _ := strings.Cut(trace, "\n")
			if strings.Contains(header, "[select") && strings.Contains(stack, "access.(*ServedRevisions)."+caller+"(") {
				waiting++
			}
		}
		return waiting, waiting >= count
	})
}

func unreachedPool(t *testing.T) (*store.Pool, *int) {
	t.Helper()
	config, err := pgxpool.ParseConfig("postgres://unreached@localhost/unreached")
	if err != nil {
		t.Fatalf("parse the pool's settings: %v", err)
	}
	connects := new(int)
	config.BeforeConnect = func(ctx context.Context, _ *pgx.ConnConfig) error {
		*connects++
		<-ctx.Done()
		return ctx.Err()
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("make the pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return store.NewPool(pool), connects
}

func accessRevision(answer model.ProjectAccess) int64 { return answer.VisibilityRevision }

func raiseIn(ctx context.Context, database *store.Store, key string, above int64) (int64, error) {
	var raised int64
	err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		var err error
		raised, err = raiseVisibilityRevision(ctx, tx, key, above)
		return err
	})
	return raised, err
}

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

func refusedAsClosingPublic(t *testing.T, what string, err error) {
	t.Helper()
	state := store.ReadSQLState(err)
	if !state.Is(pgerrcode.CheckViolation) || state.PgError().ConstraintName != "project_visibility_states_closing_public" {
		t.Errorf("%s = %v, want check_violation (%s) naming project_visibility_states_closing_public", what, err, pgerrcode.CheckViolation)
	}
}

type onAcquire func(context.Context)

func (onAcquire) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (onAcquire) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (watch onAcquire) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	watch(ctx)
	return ctx
}

func (onAcquire) TraceAcquireEnd(context.Context, *pgxpool.Pool, pgxpool.TraceAcquireEndData) {}

func repairErrors(logs *logtest.Recorder) []error {
	var causes []error
	for _, record := range logs.Records() {
		if record.Level != slog.LevelError {
			continue
		}
		var project string
		var cause error
		record.Attrs(func(attr slog.Attr) bool {
			switch attr.Key {
			case "project":
				project = attr.Value.String()
			case "error":
				cause, _ = attr.Value.Any().(error)
			}
			return true
		})
		if project == "PRIV" {
			causes = append(causes, cause)
		}
	}
	return causes
}

func requireRepairErrorLog(t *testing.T, logs *logtest.Recorder, code string) {
	t.Helper()
	if causes := repairErrors(logs); len(causes) != 1 || !store.ReadSQLState(causes[0]).Is(code) {
		t.Errorf("the ERROR records that name PRIV carry %v, want one with SQLSTATE %s", causes, code)
	}
}
