package api

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// turnOffApproval is the approval these tests hand the turn-off command.
var turnOffApproval = TurnOffApproval{By: "a person", Link: "https://dispatch.example/INFRA-1/comment/answer"}

// insertProcessAt writes, through db, a server_processes row at the native removal step's protocol,
// which the floor trigger admits beside the turn-on record, reporting setting, an SQL literal
// ('on', 'off' or null), whose heartbeat is age before the database's now(), and answers the row's
// instance. No heartbeat refreshes the row.
func insertProcessAt(t *testing.T, db execer, setting string, age time.Duration) string {
	t.Helper()
	instance := uuid.NewString()
	if _, err := db.Exec(t.Context(), `
		insert into server_processes (instance, commit, dashboard_build, signing_keys, owner_lock_protocol, native_removal_protocol,
			native_removal_setting, heartbeat_at)
		values ($1, $2, '', '{a-key}', $4, 1, `+setting+`, now() - make_interval(secs => $3))`,
		instance, "commit-"+instance[:8], age.Seconds(), store.OwnerLockProtocol); err != nil {
		t.Fatalf("register a process reporting %s: %v", setting, err)
	}
	return instance
}

// insertLiveProcess is insertProcessAt of a row whose heartbeat is a day after the database's
// now(), so it stays live for the whole test.
func insertLiveProcess(t *testing.T, database *store.Store, setting string) string {
	t.Helper()
	return insertProcessAt(t, database.Pool, setting, -24*time.Hour)
}

// writeTurnOffRecordAtStart starts a latch whose setting is off on served, as a process of the
// value off starts, which writes the turn-off record where the turn-on record exists.
func writeTurnOffRecordAtStart(t *testing.T, served *store.Store, logger *slog.Logger) {
	t.Helper()
	latch := NewLatch(served.Pool, false, false, turnOnRecordCommit, clock.Real(), nil)
	latch.logger = logger
	if _, err := latch.Start(t.Context()); err != nil {
		t.Fatalf("start a latch whose setting is off: %v", err)
	}
}

// turnOffRecorded reads whether the turn-off record exists.
func turnOffRecorded(t *testing.T, database *store.Store) bool {
	t.Helper()
	var recorded bool
	if err := database.Pool.QueryRow(t.Context(), `select exists (select from native_removal_turn_off)`).Scan(&recorded); err != nil {
		t.Fatalf("read the turn-off record: %v", err)
	}
	return recorded
}

// turnOffRow is a row of native_removal_turn_offs.
type turnOffRow struct {
	ID               int64
	ApprovedBy       string
	Approval         string
	TurnedOffAt      time.Time
	RecordTurnedOnAt time.Time
	RecordCommit     string
}

// turnOffRows reads every row of native_removal_turn_offs, in order.
func turnOffRows(t *testing.T, database *store.Store) []turnOffRow {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select id, approved_by, approval, turned_off_at, record_turned_on_at, record_commit from native_removal_turn_offs order by id`)
	if err != nil {
		t.Fatalf("read the turn-offs: %v", err)
	}
	defer rows.Close()
	var read []turnOffRow
	for rows.Next() {
		var row turnOffRow
		if err := rows.Scan(&row.ID, &row.ApprovedBy, &row.Approval, &row.TurnedOffAt, &row.RecordTurnedOnAt, &row.RecordCommit); err != nil {
			t.Fatalf("read the turn-offs: %v", err)
		}
		read = append(read, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the turn-offs: %v", err)
	}
	return read
}

// turnOffHealthz is latch's /healthz object as a request reads it: Latch.Healthz given that
// request's reads of the turn-on record and of the turn-off record.
func turnOffHealthz(t *testing.T, latch *Latch, database *store.Store) NativeRemovalState {
	t.Helper()
	state, err := ReadTurnOnRecord(t.Context(), database.Pool)
	if err != nil {
		t.Fatalf("read the turn-on record for /healthz: %v", err)
	}
	turnOff, err := ReadTurnOffRecord(t.Context(), database.Pool)
	if err != nil {
		t.Fatalf("read the turn-off record for /healthz: %v", err)
	}
	return latch.Healthz(RecordRead{State: state, Read: true, TurnOff: turnOff, TurnOffRead: true})
}

// requireTurnOffRefused requires err, the turn-off command's answer, to be its own refusal naming
// exactly want's facts, each process by its id, commit and value, and the turn-on record to read
// as recorded, with no turn-off appended.
func requireTurnOffRefused(t *testing.T, database *store.Store, recorded TurnOnRecord, err error, want TurnOffRefusal) {
	t.Helper()
	var refusal *TurnOffRefusal
	if !errors.As(err, &refusal) {
		t.Fatalf("the turn-off command answered %v, want its refusal %+v", err, want)
	}
	sameProcess := func(a, b processes.ProcessSetting) bool {
		return a.ID == b.ID && a.Commit == b.Commit && (a.NativeRemovalSetting == nil) == (b.NativeRemovalSetting == nil) &&
			(a.NativeRemovalSetting == nil || *a.NativeRemovalSetting == *b.NativeRemovalSetting)
	}
	if !slices.Equal(refusal.EmptyApproval, want.EmptyApproval) || refusal.NoTurnOnRecord != want.NoTurnOnRecord ||
		refusal.NoTurnOffRecord != want.NoTurnOffRecord || !slices.EqualFunc(refusal.NotOff, want.NotOff, sameProcess) {
		t.Fatalf("the turn-off command refused %+v, want %+v", *refusal, want)
	}
	if want.NoTurnOnRecord {
		return
	}
	state, err := ReadTurnOnRecord(t.Context(), database.Pool)
	if record, found := state.Record(); err != nil || !found || !record.TurnedOnAt.Equal(recorded.TurnedOnAt) || record.Commit != recorded.Commit {
		t.Fatalf("after the refusal the turn-on record reads %+v (%v), want %+v", state, err, recorded)
	}
	if rows := turnOffRows(t, database); len(rows) != 0 {
		t.Fatalf("after the refusal the turn-offs hold %+v, want none", rows)
	}
}

// settingOf is the value of a live process's row as ProcessSetting holds it.
func settingOf(instance string, value *string) processes.ProcessSetting {
	return processes.ProcessSetting{ID: instance, Commit: "commit-" + instance[:8], NativeRemovalSetting: value}
}

// The turn-off command, with a person's approval as its input, deletes the turn-on record only once
// every live server process reports the value off and the turn-off record exists, reading both
// again under the registry's lock and the step's gate, and the record's trigger holds the same two
// facts. Each row runs on a database of its own that holds the turn-on record, whose
// server_processes rows the test writes at the step's protocol, as no heartbeat refreshes them.
// Each refusal is the command's own, names each unmet fact and every process that fails one, and
// leaves the record as it was.
func TestTheTurnOffCommandChecksEveryProcessAndTheTurnOffRecord(t *testing.T) {
	t.Parallel()
	on := "on"

	// One live process reports on and the turn-off record is present: refused, naming it.
	t.Run("on_process", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		recorded := writeTurnOnRecord(t, database)
		writeTurnOffRecordAtStart(t, database, nil)
		insertLiveProcess(t, database, "'off'")
		reportsOn := insertLiveProcess(t, database, "'on'")
		_, err := TurnOffNativeRemoval(t.Context(), database.Pool, turnOffApproval)
		requireTurnOffRefused(t, database, recorded, err, TurnOffRefusal{NotOff: []processes.ProcessSetting{settingOf(reportsOn, &on)}})
	})

	// Every live process reports off, and the turn-off record's write failed, for a database user
	// without insert on its table, so no turn-off record exists: refused for it.
	t.Run("no_turn_off_record", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		recorded := writeTurnOnRecord(t, database)
		logged, logger := serverLog()
		writeTurnOffRecordAtStart(t, storeOfRoleWithout(t, database, "insert on native_removal_turn_off"), logger)
		if turnOffRecorded(t, database) || !strings.Contains(logged.String(), "permission denied for table native_removal_turn_off") {
			t.Fatalf("the turn-off record's write was not refused, or its failure is not logged:\n%s", logged.String())
		}
		insertLiveProcess(t, database, "'off'")
		_, err := TurnOffNativeRemoval(t.Context(), database.Pool, turnOffApproval)
		requireTurnOffRefused(t, database, recorded, err, TurnOffRefusal{NoTurnOffRecord: true})
	})

	// No turn-on record exists: refused for it, and nothing is appended.
	t.Run("no_turn_on_record", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		if _, err := database.Pool.Exec(t.Context(), `insert into native_removal_turn_off (build_commit) values ($1)`, turnOnRecordCommit); err != nil {
			t.Fatalf("write the turn-off record: %v", err)
		}
		insertLiveProcess(t, database, "'off'")
		_, err := TurnOffNativeRemoval(t.Context(), database.Pool, turnOffApproval)
		requireTurnOffRefused(t, database, TurnOnRecord{}, err, TurnOffRefusal{NoTurnOnRecord: true})
		if rows := turnOffRows(t, database); len(rows) != 0 {
			t.Fatalf("after the refusal the turn-offs hold %+v, want none", rows)
		}
	})

	// Every live process reports off and the turn-off record is present: the command deletes the
	// turn-on record with the record's trigger in place, appends the approval with the deleted
	// record's time and commit, and /healthz then reports the step off.
	t.Run("deletes", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		recorded := writeTurnOnRecord(t, database)
		writeTurnOffRecordAtStart(t, database, nil)
		insertLiveProcess(t, database, "'off'")
		insertLiveProcess(t, database, "'off'")
		turnedOff, err := TurnOffNativeRemoval(t.Context(), database.Pool, turnOffApproval)
		if err != nil {
			t.Fatalf("the turn-off command: %v, want the record deleted", err)
		}
		requireTurnOnRecord(t, database, false, "after the turn-off command")
		var kept bool
		if err := database.Pool.QueryRow(t.Context(), `select exists (select from pg_trigger
			where tgrelid = 'native_removal_latch'::regclass and tgname = 'native_removal_latch_kept')`).Scan(&kept); err != nil || !kept {
			t.Fatalf("native_removal_latch_kept is in pg_trigger %t (%v), want it kept", kept, err)
		}
		rows := turnOffRows(t, database)
		if len(rows) != 1 || rows[0].ApprovedBy != turnOffApproval.By || rows[0].Approval != turnOffApproval.Link ||
			!rows[0].RecordTurnedOnAt.Equal(recorded.TurnedOnAt) || rows[0].RecordCommit != recorded.Commit {
			t.Fatalf("the turn-offs hold %+v, want one naming %+v and the record %+v", rows, turnOffApproval, recorded)
		}
		if turnedOff.ID != rows[0].ID || turnedOff.ApprovedBy != rows[0].ApprovedBy || turnedOff.Approval != rows[0].Approval ||
			!turnedOff.TurnedOffAt.Equal(rows[0].TurnedOffAt) || !turnedOff.RecordTurnedOnAt.Equal(rows[0].RecordTurnedOnAt) ||
			turnedOff.RecordCommit != rows[0].RecordCommit {
			t.Fatalf("the turn-off command answered %+v, want the turn-offs' new row %+v", turnedOff, rows[0])
		}
		got := turnOffHealthz(t, NewLatch(database.Pool, false, false, turnOnRecordCommit, clock.Real(), nil), database)
		if got.Step || got.Record != turnOnRecordAbsent {
			t.Fatalf("/healthz native_removal after the turn-off = %+v, want the step off and the record absent", got)
		}
	})

	// The same state with an empty giver, and with an empty link: refused, naming the field, before
	// any statement, so a pool that answers none refuses the same.
	for _, row := range []struct {
		name     string
		approval TurnOffApproval
		field    string
	}{
		{"empty_giver", TurnOffApproval{By: " \t", Link: turnOffApproval.Link}, "by"},
		{"empty_link", TurnOffApproval{By: turnOffApproval.By}, "link"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			recorded := writeTurnOnRecord(t, database)
			writeTurnOffRecordAtStart(t, database, nil)
			insertLiveProcess(t, database, "'off'")
			_, err := TurnOffNativeRemoval(t.Context(), database.Pool, row.approval)
			requireTurnOffRefused(t, database, recorded, err, TurnOffRefusal{EmptyApproval: []string{row.field}})
			_, err = TurnOffNativeRemoval(t.Context(), closedPool(t), row.approval)
			var refusal *TurnOffRefusal
			if !errors.As(err, &refusal) || !slices.Equal(refusal.EmptyApproval, []string{row.field}) {
				t.Fatalf("on a pool that answers no statement the command answered %v, want its refusal naming %s", err, row.field)
			}
		})
	}

	// One live process of a build at the step's protocol from before the value report reports no
	// value, which counts as not off: refused, naming it.
	t.Run("no_value", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		recorded := writeTurnOnRecord(t, database)
		writeTurnOffRecordAtStart(t, database, nil)
		insertLiveProcess(t, database, "'off'")
		noValue := insertLiveProcess(t, database, "null")
		_, err := TurnOffNativeRemoval(t.Context(), database.Pool, turnOffApproval)
		requireTurnOffRefused(t, database, recorded, err, TurnOffRefusal{NotOff: []processes.ProcessSetting{settingOf(noValue, nil)}})
	})

	// The trigger's live window is the command's, processes.LiveWindow: in one transaction, so both
	// read one now(), a row reporting on whose heartbeat is a second inside the window refuses a
	// marked delete with every other fact holding.
	t.Run("window_live", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		writeTurnOnRecord(t, database)
		writeTurnOffRecordAtStart(t, database, nil)
		ctx := t.Context()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the delete: %v", err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		insertProcessAt(t, tx, "'on'", processes.LiveWindow-time.Second)
		if _, err := tx.Exec(ctx, `select pg_catalog.set_config('dispatch.native_removal_turn_off', 'on', true)`); err != nil {
			t.Fatalf("set the mark: %v", err)
		}
		_, err = tx.Exec(ctx, `delete from native_removal_latch`)
		if state := store.ReadSQLState(err); !state.Is(pgerrcode.CheckViolation) || !strings.Contains(state.PgError().Message, "native_removal_latch") {
			t.Fatalf("a marked delete beside a row reporting on a second inside the live window: %v, want check_violation naming native_removal_latch", err)
		}
		_ = tx.Rollback(ctx)
		requireTurnOnRecord(t, database, true, "after the refused delete")
	})

	// A row reporting on whose heartbeat is a second past the live window lives for neither the
	// command nor the trigger: the command deletes the record.
	t.Run("window_lapsed", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		writeTurnOnRecord(t, database)
		writeTurnOffRecordAtStart(t, database, nil)
		insertProcessAt(t, database.Pool, "'on'", processes.LiveWindow+time.Second)
		if _, err := TurnOffNativeRemoval(t.Context(), database.Pool, turnOffApproval); err != nil {
			t.Fatalf("the turn-off command beside a row a second past the live window: %v, want the record deleted", err)
		}
		requireTurnOnRecord(t, database, false, "after the turn-off command")
	})
}

// closedPool is a pool that answers no statement: each fails at once, with no connection.
func closedPool(t *testing.T) *store.Pool {
	t.Helper()
	config, err := pgxpool.ParseConfig("postgres://latch@127.0.0.1:1/latch")
	if err != nil {
		t.Fatalf("parse the closed pool's configuration: %v", err)
	}
	closed, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatalf("make the closed pool: %v", err)
	}
	closed.Close()
	return store.NewPool(closed)
}

// A process whose value is off writes the turn-off record at its start and on each minute tick,
// only in a transaction that finds the turn-on record; a process whose value is on writes none;
// and the write of a new turn-on record deletes it, while a repeat of that write, which finds the
// record, leaves it. /healthz reports whether the turn-off record exists.
func TestTheTurnOffRecordFollowsTheTurnOnRecord(t *testing.T) {
	t.Parallel()

	// A latch whose value is off writes the record at Start where the turn-on record exists, and,
	// once the test deletes it, at the next tick; with no turn-on record it writes it at neither.
	t.Run("turn_off_write", func(t *testing.T) {
		t.Parallel()
		recordedDatabase := storetest.Open(t)
		writeTurnOnRecord(t, recordedDatabase)
		recorded := startLatchWith(t, recordedDatabase, latchOptions{})
		if _, err := recorded.latch.Start(t.Context()); err != nil {
			t.Fatalf("start the latch: %v", err)
		}
		requireTurnOffRecord(t, recordedDatabase, recorded.latch, true, "after the start beside the turn-on record")
		if _, err := recordedDatabase.Pool.Exec(t.Context(), `delete from native_removal_turn_off`); err != nil {
			t.Fatalf("delete the turn-off record: %v", err)
		}
		requireTurnOffRecord(t, recordedDatabase, recorded.latch, false, "once the test deleted it")
		recorded.tick(t)
		requireTurnOffRecord(t, recordedDatabase, recorded.latch, true, "after the tick beside the turn-on record")

		unrecordedDatabase := storetest.Open(t)
		unrecorded := startLatchWith(t, unrecordedDatabase, latchOptions{})
		if _, err := unrecorded.latch.Start(t.Context()); err != nil {
			t.Fatalf("start the latch: %v", err)
		}
		requireTurnOffRecord(t, unrecordedDatabase, unrecorded.latch, false, "after the start with no turn-on record")
		unrecorded.tick(t)
		requireTurnOffRecord(t, unrecordedDatabase, unrecorded.latch, false, "after the tick with no turn-on record")
	})

	// A latch whose value is on writes it at neither, with the turn-on record present.
	t.Run("turn_off_value_on", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		writeTurnOnRecord(t, database)
		serving := startLatchWith(t, database, latchOptions{setting: true})
		if _, err := serving.latch.Start(t.Context()); err != nil {
			t.Fatalf("start the latch: %v", err)
		}
		requireTurnOffRecord(t, database, serving.latch, false, "after the start of a latch whose value is on")
		serving.tick(t)
		requireTurnOffRecord(t, database, serving.latch, false, "after the tick of a latch whose value is on")
	})

	// A new turn-on record's write deletes the turn-off record in its transaction, and a repeat
	// of the write, which finds the turn-on record, leaves the turn-off record that a process of the
	// value off wrote since.
	t.Run("turn_on_deletes_turn_off", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		if _, err := database.Pool.Exec(t.Context(), `insert into native_removal_turn_off (build_commit) values ($1)`, turnOnRecordCommit); err != nil {
			t.Fatalf("write the turn-off record a turn-off left: %v", err)
		}
		writeTurnOnRecord(t, database)
		if turnOffRecorded(t, database) {
			t.Fatal("the turn-off record stays after a new turn-on record's write")
		}
		writeTurnOffRecordAtStart(t, database, nil)
		if !turnOffRecorded(t, database) {
			t.Fatal("a process of the value off wrote no turn-off record beside the turn-on record")
		}
		writeTurnOnRecord(t, database)
		if !turnOffRecorded(t, database) {
			t.Fatal("a repeat of the turn-on record's write, which found the record, deleted the turn-off record")
		}
	})
}

// requireTurnOffRecord requires the turn-off record to exist exactly where want says, and latch's
// /healthz object to report it so.
func requireTurnOffRecord(t *testing.T, database *store.Store, latch *Latch, want bool, when string) {
	t.Helper()
	if got := turnOffRecorded(t, database); got != want {
		t.Fatalf("%s the turn-off record exists %t, want %t", when, got, want)
	}
	member := turnOnRecordAbsent
	if want {
		member = turnOnRecordPresent
	}
	if got := healthzObject(t, turnOffHealthz(t, latch, database))["turn_off_record"]; got != member {
		t.Fatalf("%s /healthz turn_off_record = %v, want %s", when, got, member)
	}
}

// Two of the latch's ticks start at most a minute apart: Run sleeps its draw, more than 54 s and at
// most 60 s, less the time the tick before took on the latch's clock. The first tick's hook moves
// the fake clock 30 s inside the tick, so the next wait is armed 24 s to 30 s ahead, and a move of
// 30 s more starts the next tick. Its pool is closed, so each statement of a tick fails at once.
func TestTheLatchsTicksStartAtMostAMinuteApart(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, time.December, 21, 9, 0, 0, 0, time.UTC))
	latch := NewLatch(closedPool(t), false, false, "", fake, nil)
	latch.logger = slog.New(slog.DiscardHandler)
	var ticks atomic.Int32
	begun := make(chan int32, 8)
	latch.hooks.tickBegun = func() {
		tick := ticks.Add(1)
		if tick == 1 {
			fake.Advance(30 * time.Second)
		}
		select {
		case begun <- tick:
		default:
		}
	}
	serving := make(chan struct{})
	close(serving)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		latch.Run(ctx, serving)
	}()
	defer func() {
		cancel()
		<-stopped
	}()

	first := fake.AwaitArmedWhere(t, "the latch's first wait", func(armed []time.Time) bool { return len(armed) == 1 })
	arms := fake.Arms()
	fake.Advance(first[0].Sub(fake.Now()))
	fake.AwaitArmedWhere(t, "the latch's wait after its first tick", func(armed []time.Time) bool {
		return len(armed) == 1 && fake.Arms() > arms
	})
	if tick, came := testwait.Within(begun, 10*time.Second); !came || tick != 1 {
		t.Fatalf("the first tick's hook reported %d (came %t), want the first tick", tick, came)
	}
	fake.Advance(30 * time.Second)
	if tick, came := testwait.Within(begun, 10*time.Second); !came || tick != 2 {
		t.Fatalf("30 s after the first tick's 30 s the next tick had not begun within 10 s (the clock holds %v at %s), want it begun at most a minute after the first",
			fake.Armed(), fake.Now().Format(time.RFC3339Nano))
	}
}
