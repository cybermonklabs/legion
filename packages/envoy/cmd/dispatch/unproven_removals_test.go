package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// unprovenRemovalsMember is native_removal.unproven_session_removals of one /healthz answer.
type unprovenRemovalsMember struct {
	State         string                `json:"state"`
	StartedAt     *time.Time            `json:"started_at"`
	SpanStartedAt *time.Time            `json:"span_started_at"`
	Kinds         map[string]*time.Time `json:"kinds"`
}

// unprovenRemovals reads the member from a.
func (a nativeRemovalAnswer) unprovenRemovals(t *testing.T) unprovenRemovalsMember {
	t.Helper()
	var member unprovenRemovalsMember
	if err := json.Unmarshal(a.NativeRemoval["unproven_session_removals"], &member); err != nil {
		t.Fatalf("decode native_removal.unproven_session_removals of %s: %v", a.body, err)
	}
	return member
}

// tickLatch runs one pass of the process's native removal latch's minute tick now, through its
// test hook, and fails the test unless the hook answers 200.
func (p *dispatchProcess) tickLatch(t *testing.T) {
	t.Helper()
	if answer := p.send(t, http.MethodPost, "/api/v1/native-removal/_test/tick", "", asUser(dispatchTestLogin)); answer.status != http.StatusOK {
		t.Fatalf("POST the latch's tick hook: %s, want 200", answer)
	}
}

// startTimeRows counts the rows of unproven_session_removals_since.
func startTimeRows(t *testing.T, database *store.Store) int {
	t.Helper()
	var rows int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from unproven_session_removals_since`).Scan(&rows); err != nil {
		t.Fatalf("count the rows of unproven_session_removals_since: %v", err)
	}
	return rows
}

// /healthz reports the record of unproven session removals from the copy the latch's minute tick
// refreshes, and nothing of it decides ok, db or the status.
func TestHealthzReportsTheUnprovenSessionRemovals(t *testing.T) {
	t.Parallel()

	// A process whose database user may not read the kinds' times refreshes nothing: after its
	// tick the member reads unread, with no time, and the log holds the failed read.
	t.Run("refresh_failed", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		databaseURL, role := latchTestRole(t, database)
		revokeFromLatchTestRole(t, database, "select on unproven_session_removals", role)
		process := startLatchProcess(t, databaseURL, "off", "", false, nil)
		process.waitHealthy(t)
		process.tickLatch(t)
		answer := process.readNativeRemoval(t)
		if answer.status != http.StatusOK || !answer.OK || !answer.DB {
			t.Fatalf("/healthz after a failed refresh: %d %s, want 200 with ok and db true", answer.status, answer.body)
		}
		member := answer.unprovenRemovals(t)
		if member.State != "unread" || member.StartedAt != nil || member.SpanStartedAt != nil ||
			member.Kinds["transition"] != nil || member.Kinds["tmux"] != nil || member.Kinds["other"] != nil {
			t.Fatalf("/healthz unproven_session_removals after a failed refresh = %+v, want unread with no time:\n%s", member, answer.body)
		}
		process.WaitForOutput(t, "permission denied for table unproven_session_removals")
	})

	// A process whose start-time insert fails, as for a database user without insert on the start
	// row's table, starts and serves all the same: /healthz answers 200 with ok and db true, the
	// log holds the failed insert, the table holds no row, and after its tick the member reads
	// read, with no start time and no span start.
	t.Run("start_time_insert_failed", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		databaseURL, role := latchTestRole(t, database)
		revokeFromLatchTestRole(t, database, "insert on unproven_session_removals_since", role)
		process := startLatchProcess(t, databaseURL, "off", "", false, nil)
		process.waitHealthy(t)
		process.WaitForOutput(t, "permission denied for table unproven_session_removals_since")
		if rows := startTimeRows(t, database); rows != 0 {
			t.Fatalf("after the failed insert unproven_session_removals_since holds %d rows, want none", rows)
		}
		process.tickLatch(t)
		answer := process.readNativeRemoval(t)
		if answer.status != http.StatusOK || !answer.OK || !answer.DB {
			t.Fatalf("/healthz after a failed start-time insert: %d %s, want 200 with ok and db true", answer.status, answer.body)
		}
		if member := answer.unprovenRemovals(t); member.State != "read" || member.StartedAt != nil || member.SpanStartedAt != nil {
			t.Fatalf("/healthz unproven_session_removals after a failed start-time insert = %+v, want read with no start time and no span start:\n%s",
				member, answer.body)
		}
	})
}

// A process that the registry of live server processes refuses writes no start time: it waits for
// admission behind a live peer whose signing keys differ, serves nothing and exits 1, and for the
// whole wait and after the exit unproven_session_removals_since holds no row.
func TestAProcessTheRegistryRefusesWritesNoStartTime(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	// The peer's heartbeat is an hour ahead of the database's clock, so it stays live for the whole
	// test with no heartbeat of its own, and it has this build's owner lock protocol, so the
	// process does not find an earlier build in the fleet.
	if _, err := database.Pool.Exec(context.Background(), `
		insert into server_processes (instance, commit, signing_keys, heartbeat_at, owner_lock_protocol)
		values (gen_random_uuid(), 'peer0commit', '{a-fingerprint-this-process-does-not-hold}', now() + interval '1 hour', $1)`,
		store.OwnerLockProtocol); err != nil {
		t.Fatalf("add a live peer that does not share the keys of the process: %v", err)
	}

	process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{
		SigningKey: "a-key-the-peer-does-not-share",
		Env:        map[string]string{"DISPATCH_TEST_PROCESS_HEARTBEAT": quickProcessHeartbeat.String()},
	})
	process.waitForLog(t, 30*time.Second, registryRefusalLine)
	testwait.UntilPolling(t, 250*time.Millisecond, "the refused process to exit after its first refusal", func() (withOutput[int], bool) {
		if rows := startTimeRows(t, database); rows != 0 {
			t.Fatalf("while the process waits for admission unproven_session_removals_since holds %d rows, want none", rows)
		}
		exited := false
		select {
		case <-process.Exited:
			exited = true
		default:
		}
		return readWith(0, process.Output), exited
	})
	if code := process.Cmd.ProcessState.ExitCode(); code != 1 || !process.logged(`msg="dispatch: register this server process"`) {
		t.Fatalf("the refused process exited %d; want 1, with the refusal of the registry logged:\n%s", code, process.Output.String())
	}
	if rows := startTimeRows(t, database); rows != 0 {
		t.Fatalf("after the refused process exited unproven_session_removals_since holds %d rows, want none", rows)
	}
}

// The start-time insert has a bound of its own, so an insert that waits on the start row's lock
// holds back no start: with the record's start row there, a transaction of the test's own that has updated it and
// stays open holds the process's insert, whose on conflict do nothing waits for that transaction,
// and the process still serves while the transaction is open, its log holding the insert's failure
// at the bound's deadline.
func TestAStartTimeInsertThatWaitsEndsAtItsBound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into unproven_session_removals_since (started_at, span_started_at, heartbeat_at) values (now(), now(), now())`); err != nil {
		t.Fatalf("seed R7's row: %v", err)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds R7's row: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	var holderPID int32
	if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holderPID); err != nil {
		t.Fatalf("read the holder's backend: %v", err)
	}
	if _, err := holder.Exec(ctx, `update unproven_session_removals_since set heartbeat_at = heartbeat_at`); err != nil {
		t.Fatalf("hold R7's row: %v", err)
	}

	process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{})
	testwait.Until(t, "the process's start-time insert to wait on the transaction that holds R7's row", func() (withOutput[bool], bool) {
		select {
		case <-process.Exited:
			t.Fatalf("the process exited while its start-time insert should wait:\n%s", process.Output.String())
		default:
		}
		var waiting bool
		if err := database.Pool.QueryRow(ctx, `
			select exists (
				select 1 from pg_locks
				where locktype = 'transactionid' and mode = 'ShareLock' and not granted
				  and $1 = any(pg_blocking_pids(pid)))`, holderPID).Scan(&waiting); err != nil {
			t.Fatalf("read the insert's lock wait: %v", err)
		}
		return readWith(waiting, process.Output), waiting
	})
	process.waitHealthy(t)
	answer := process.readNativeRemoval(t)
	if answer.status != http.StatusOK || !answer.OK || !answer.DB {
		t.Fatalf("/healthz while R7's row is held: %d %s, want 200 with ok and db true", answer.status, answer.body)
	}
	if !process.logged("dispatch: record the start time of unproven session removals", "context deadline exceeded") {
		t.Fatalf("the process logged no start-time insert that failed at its bound's deadline:\n%s", process.Output.String())
	}
}
