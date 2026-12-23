package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const daemonStatusRoute = "PATCH /api/v1/issues/{key}"

// The same file runs at the base: the request must fail there at the HTTP status assertion,
// after PostgreSQL has counted the deadlock. No conflict is armed on either build.
func TestADaemonStatusPatchThatPostgresStopsForADeadlockRunsAgain(t *testing.T) {
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{})
	process.waitHealthy(t)
	beforeMetrics := process.call(t, http.MethodGet, "/metrics", "", http.StatusOK)
	beforeDeadlocks := dispatchDeadlocks(t, database)
	key, _ := process.createIssue(t)
	path := "/api/v1/issues/" + key

	var sequence int64
	var createdAt time.Time
	readAttemptSQL(t, database.Pool, `select last_seq, created_at from issues where key = $1`, []any{key}, &sequence, &createdAt)
	var timeoutMillis int64
	var canSetTimeout bool
	readAttemptSQL(t, database.Pool, `select setting::bigint, has_parameter_privilege(name, 'SET')
		from pg_settings where name = 'deadlock_timeout' and unit = 'ms'`, nil, &timeoutMillis, &canSetTimeout)
	serverTimeout := time.Duration(timeoutMillis) * time.Millisecond

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	// The request must be the first backend to check the completed cycle: PostgreSQL aborts
	// the detector, not necessarily the oldest waiter. Where allowed, give our transaction a
	// longer deadlock timeout. With the same timeout, its check is due later because its wait
	// starts once the request's has lasted 200 ms (pg_locks.waitstart). In either case, leave
	// time to send the second lock request before the server's first check, even if the test's
	// poll woke late.
	if canSetTimeout {
		if _, err := holder.Exec(ctx, `select set_config('deadlock_timeout', $1, true)`, (serverTimeout + 10*time.Second).String()); err != nil {
			t.Fatalf("extend the row holder's deadlock timeout: %v", err)
		}
	}
	var afterSequence int64
	var holderPID int32
	readAttemptSQL(t, holder, `update issues set created_at = created_at - interval '1 second'
		where key = $1 returning last_seq, pg_backend_pid()`, []any{key}, &afterSequence, &holderPID)
	if afterSequence != sequence {
		t.Fatalf("the SQL update moved %s's sequence from %d to %d", key, sequence, afterSequence)
	}

	body := daemonStatusBody(t, key, sequence)
	type patchResult struct {
		answer httpAnswer
		err    error
	}
	answered := make(chan patchResult, 1)
	go func() {
		answer, err := process.trySend(http.MethodPatch, path, body, daemonStatusHeaders())
		answered <- patchResult{answer, err}
	}()

	// waitMillis is how long the backend has waited for the row lock (pg_locks.waitstart), and
	// ageMillis how long its statement has run (query_start), which bounds that wait from above.
	type rowWait struct {
		pid        int32
		waitMillis int64
		ageMillis  int64
		observed   time.Time
	}
	waiting := testwait.UntilPolling(t, 5*time.Millisecond, "the PATCH backend to have waited 200 ms for the test transaction's issue row", func() (rowWait, bool) {
		seen := rowWait{observed: time.Now()}
		err := database.Pool.QueryRow(ctx, `select a.pid, (extract(epoch from clock_timestamp() - l.waitstart) * 1000)::bigint,
				(extract(epoch from clock_timestamp() - a.query_start) * 1000)::bigint
			from pg_stat_activity a
			join pg_locks l on l.pid = a.pid and not l.granted and l.locktype = 'transactionid' and l.waitstart is not null
			where a.datname = current_database() and $1::integer = any(pg_blocking_pids(a.pid))`, holderPID).Scan(&seen.pid, &seen.waitMillis, &seen.ageMillis)
		if err != nil && err != pgx.ErrNoRows {
			t.Fatalf("read the PATCH's lock wait: %v", err)
		}
		return seen, err == nil && seen.waitMillis >= 200
	})
	if age := time.Duration(waiting.ageMillis)*time.Millisecond + time.Since(waiting.observed); age >= serverTimeout-100*time.Millisecond {
		t.Fatalf("the PATCH backend %d has waited up to %s, too near its first deadlock check at %s to complete the cycle", waiting.pid, age, serverTimeout)
	}
	lockErr := store.LockOwner(ctx, holder, store.IssueOwner(key))
	commitErr := holder.Commit(ctx)
	deadlocks := testwait.Until(t, "PostgreSQL to report the deadlock", func() (int64, bool) {
		count := dispatchDeadlocks(t, database)
		return count, count > beforeDeadlocks
	})
	t.Logf("pg_stat_database.deadlocks: %d -> %d", beforeDeadlocks, deadlocks)
	if deadlocks != beforeDeadlocks+1 {
		t.Fatalf("PostgreSQL counted %d deadlocks, want one", deadlocks-beforeDeadlocks)
	}
	if lockErr != nil || commitErr != nil {
		t.Fatalf("the test transaction did not commit: owner lock: %v; commit: %v", lockErr, commitErr)
	}
	result := testwait.Receive(t, "the daemon status PATCH's answer", answered)
	if result.err != nil || result.answer.status != http.StatusOK {
		t.Fatalf("the daemon status PATCH answered %s (%v), want 200 after the deadlock", result.answer, result.err)
	}
	var storedStatus string
	var storedCreatedAt time.Time
	readAttemptSQL(t, database.Pool, `select status, created_at from issues where key = $1`, []any{key}, &storedStatus, &storedCreatedAt)
	if storedStatus != "in_progress" || !storedCreatedAt.Equal(createdAt.Add(-time.Second)) {
		t.Fatalf("the issue holds status %q and created_at %v, want in_progress and %v from one SQL update",
			storedStatus, storedCreatedAt, createdAt.Add(-time.Second))
	}
	requireAttemptEvents(t, database, key, "issue.updated", 1)

	attempts := readBinaryWriteAttempts(t, process, http.MethodPatch, path)
	requireBinaryAttemptRequest(t, attempts, "", 2)
	attempts[0].requireConflict(t, "40P01", "statement", "")
	attempts[1].requireSuccess(t, http.StatusOK)
	afterMetrics := process.call(t, http.MethodGet, "/metrics", "", http.StatusOK)
	requireWriteCounterDeltas(t, beforeMetrics, afterMetrics, daemonStatusRoute, 1, 0)
}

func dispatchDeadlocks(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var count int64
	readAttemptSQL(t, database.Pool, `select deadlocks from pg_stat_database where datname = current_database()`, nil, &count)
	return count
}

// daemonStatusBody is the unkeyed SetStatusAt request from the daemon's Dispatch client.
func daemonStatusBody(t *testing.T, key string, sequence int64) string {
	t.Helper()
	project, _, _ := strings.Cut(key, "-")
	return encodedBody(t, map[string]any{
		"status": "in_progress", "expected_sequence": sequence,
		"actor": map[string]string{"kind": "session", "id": "legion-daemon:" + project},
	})
}

func daemonStatusHeaders() http.Header {
	return http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}}
}

func readAttemptSQL(t *testing.T, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, sql string, args []any, dest ...any) {
	t.Helper()
	if err := q.QueryRow(t.Context(), sql, args...).Scan(dest...); err != nil {
		t.Fatalf("%s %v: %v", strings.TrimSpace(sql), args, err)
	}
}

func requireAttemptEvents(t *testing.T, database *store.Store, key, event string, want int) {
	t.Helper()
	var count int
	readAttemptSQL(t, database.Pool, `select count(*) from events where issue_key = $1 and type = $2`, []any{key, event}, &count)
	if count != want {
		t.Fatalf("%s has %d %s events, want %d", key, count, event, want)
	}
}

// These are wire types, so the same deadlock test compiles at the base without the new server code.
type binaryWriteAttempt struct {
	RequestID           string    `json:"request_id"`
	Number              int       `json:"attempt"`
	StartedAt           time.Time `json:"started_at"`
	EndedAt             time.Time `json:"ended_at"`
	Status              int       `json:"status"`
	SQLState            string    `json:"sqlstate"`
	Place               string    `json:"place"`
	CaseID              string    `json:"case_id"`
	WritingTransactions int       `json:"writing_transactions"`
	DurableReasons      []string  `json:"durable_reasons"`
	Rooms               []struct {
		ArtifactID  string    `json:"artifact_id"`
		Generation  uint64    `json:"generation"`
		FailedAt    time.Time `json:"failed_at"`
		RecoveredAt time.Time `json:"recovered_at"`
	} `json:"rooms"`
}

func readBinaryWriteAttempts(t *testing.T, process *dispatchProcess, method, path string) []binaryWriteAttempt {
	t.Helper()
	query := url.Values{"method": {method}, "path": {path}}
	var answer struct {
		Attempts []binaryWriteAttempt `json:"attempts"`
	}
	body := process.call(t, http.MethodGet, "/api/v1/writes/_test/attempts?"+query.Encode(), "", http.StatusOK)
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode attempts for %s %s: %v: %s", method, path, err, body)
	}
	return answer.Attempts
}

func requireBinaryAttemptRequest(t *testing.T, attempts []binaryWriteAttempt, previousID string, want int) {
	t.Helper()
	if len(attempts) != want {
		t.Fatalf("got %d attempts, want %d: %+v", len(attempts), want, attempts)
	}
	id := attempts[0].RequestID
	if id == "" || id == previousID {
		t.Fatalf("attempts share request id %q, want a new, nonempty request id", id)
	}
	for i, attempt := range attempts {
		if attempt.RequestID != id || attempt.Number != i+1 || attempt.StartedAt.IsZero() ||
			attempt.EndedAt.Before(attempt.StartedAt) || (i > 0 && attempt.StartedAt.Before(attempts[i-1].EndedAt)) {
			t.Fatalf("attempt %d did not start a new run of request %s after the previous one ended: %+v", i+1, id, attempts)
		}
	}
}

func (a binaryWriteAttempt) requireConflict(t *testing.T, state, place, caseID string) {
	t.Helper()
	if a.Status != http.StatusInternalServerError || a.SQLState != state || a.CaseID != caseID || a.Place == "" || (place != "" && a.Place != place) {
		t.Fatalf("failed attempt %+v, want 500 with SQLSTATE %s at %q, case %q", a, state, place, caseID)
	}
}

func (a binaryWriteAttempt) requireSuccess(t *testing.T, status int) {
	t.Helper()
	if a.Status != status || a.SQLState != "" || a.Place != "" || a.CaseID != "" {
		t.Fatalf("final attempt %+v, want %d without a conflict", a, status)
	}
}

func requireWriteCounterDeltas(t *testing.T, before, after []byte, route string, retried, conflicts int64) {
	t.Helper()
	for _, counter := range []struct {
		name string
		want int64
	}{
		{"envoy_dispatch_write_attempts_retried_total", retried},
		{"envoy_dispatch_write_conflicts_total", conflicts},
	} {
		sample := fmt.Sprintf(`%s{route=%q} `, counter.name, route)
		start, end := writeCounter(t, before, sample), writeCounter(t, after, sample)
		if delta := end - start; delta != counter.want {
			t.Errorf("%s changed from %d to %d (delta %d), want delta %d", sample, start, end, delta, counter.want)
		}
	}
}

func writeCounter(t *testing.T, scrape []byte, sample string) int64 {
	t.Helper()
	for line := range strings.Lines(string(scrape)) {
		if value, ok := strings.CutPrefix(line, sample); ok {
			count, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
			if err != nil {
				t.Fatalf("/metrics has an invalid counter %q: %v", line, err)
			}
			return count
		}
	}
	t.Fatalf("/metrics is missing %s", sample)
	return 0
}
