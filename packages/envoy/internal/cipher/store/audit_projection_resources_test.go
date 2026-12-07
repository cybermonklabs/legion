//go:build multiprocess

package store

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAuditProjectionResumedFetchCleanupBeforeStoreClose complements the broker SIGTERM case.
// It cancels the actual caller context during a resumed fill's first span FETCH, not its header.
// The Store stays open while the test observes confirmed-rollback reuse or uncertain-ack discard.
// The resource driver compiles this tagged test from the tested/control source and runs that
// static test binary under the same read-only, non-root 1GiB container limit.
func TestAuditProjectionResumedFetchCleanupBeforeStoreClose(t *testing.T) {
	address := os.Getenv("AUDIT_RESOURCE_PG_ADDR")
	if address == "" {
		t.Fatal("native cancellation prerequisite: AUDIT_RESOURCE_PG_ADDR is required")
	}
	completed := 0
	for _, uncertain := range []bool{false, true} {
		name := "confirmed-rollback"
		if uncertain {
			name = "uncertain-rollback-ack"
		}
		t.Run(name, func(t *testing.T) {
			ctx := testwait.Context(t)
			dsn := testDatabaseURL(t)
			admin, err := Open(ctx, dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer admin.Close()
			if err := admin.MigrateAll(ctx); err != nil {
				t.Fatal(err)
			}
			u, err := url.Parse(dsn)
			if err != nil {
				t.Fatal("scenario URL does not parse")
			}
			relay := pgrelay.Start(t, u.Host)
			if err := relay.RouteDirect(address); err != nil {
				t.Fatal(err)
			}
			through, err := relay.URL(dsn)
			if err != nil {
				t.Fatal(err)
			}
			u, err = url.Parse(through)
			if err != nil {
				t.Fatal("relay URL does not parse")
			}
			q := u.Query()
			q.Set("idle_in_transaction_session_timeout", "0")
			u.RawQuery = q.Encode()
			st, err := Open(ctx, u.String())
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			// Direct fixture INSERT: a decoded scalar32MiB wide, impossible under the writers' own caps.
			// The value is prepared by the unmeasured database, not accumulated by the projection.
			var identity audit.ProjectionIdentity
			if err := admin.Pool.QueryRow(ctx, `insert into audit(kind,actor,detail) values('audit.resource.fixture','fixture',jsonb_build_object('huge',repeat('c',32*1024*1024))) returning source_generation,id,at`).Scan(&identity.SourceGeneration, &identity.AuditID, &identity.At); err != nil {
				t.Fatal("prepare resumed scalar fixture")
			}
			p, err := NewAuditProjection(st, audit.ProjectionVersion1, identity, audit.Redactor{})
			if err != nil {
				t.Fatal(err)
			}
			buf := make([]byte, 1<<20)
			if n, done, err := p.Window(ctx, buf); err != nil || done || n != len(buf) {
				t.Fatal("first caller fill did not establish a resumed scalar")
			}
			var target atomic.Uint32
			release := make(chan struct{})
			var once sync.Once
			defer once.Do(func() { close(release) })
			var ackFault atomic.Bool
			stop := relay.Steer(func(s pgrelay.StatementStart) pgrelay.Steering {
				if s.SQL == "fetch forward 16 from audit_projection_v1" && target.CompareAndSwap(0, s.PID) {
					return pgrelay.Steering{HoldAnswer: release}
				}
				if uncertain && target.Load() == s.PID && s.SQL == "rollback" {
					ackFault.Store(true)
					return pgrelay.Steering{Fail: &pgrelay.Fault{Code: pgrelay.FaultCode, Message: "audit resource rollback acknowledgement fault"}}
				}
				return pgrelay.Steering{}
			})
			defer stop()
			fillCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			type answer struct {
				n    int
				done bool
				err  error
				at   time.Time
			}
			returned := make(chan answer, 1)
			go func() { n, done, err := p.Window(fillCtx, buf); returned <- answer{n, done, err, time.Now()} }()
			var queryStart time.Time
			consecutive := 0
			// Normal fill scheduling reaches the hold; the two-second ClientWrite window starts only once a
			// streamed full DataRow is actually held.
			entered := testwait.Holds(30*time.Second, 20*time.Millisecond, func() bool {
				pid := target.Load()
				if pid == 0 {
					return false
				}
				for _, h := range relay.HeldAnswers() {
					if h.PID == pid {
						return true
					}
				}
				return false
			})
			active := entered && testwait.Holds(2*time.Second, 100*time.Millisecond, func() bool {
				pid := target.Load()
				if pid == 0 {
					return false
				}
				var state, wait, query string
				var started time.Time
				err := admin.Pool.QueryRow(ctx, `select state,coalesce(wait_event,''),query,query_start from pg_stat_activity where pid=$1`, int32(pid)).Scan(&state, &wait, &query, &started)
				if err != nil {
					return false
				}
				if state != "active" || wait != "ClientWrite" || query != "fetch forward 16 from audit_projection_v1" {
					consecutive = 0
					return false
				}
				if started.Equal(queryStart) {
					consecutive++
				} else {
					queryStart = started
					consecutive = 1
				}
				return consecutive >= 2
			})
			if !active {
				cancel()
				once.Do(func() { close(release) })
				_ = testwait.Receive(t, "failed native barrier cleanup", returned)
				t.Fatal("native cancellation barrier: actual stable ClientWrite was not observed")
			}
			var hold pgrelay.AnswerHold
			for _, h := range relay.HeldAnswers() {
				if h.PID == target.Load() {
					hold = h
				}
			}
			if hold.RowBytes != 262322 || hold.RowsBefore >= 15 || hold.SocketError || hold.Socket.ReceiveBuffer > 64<<10 || hold.Socket.MSS > 1400 {
				cancel()
				once.Do(func() { close(release) })
				_ = testwait.Receive(t, "invalid socket barrier cleanup", returned)
				t.Fatal("native cancellation barrier: bounded pre-connect socket or non-final full DataRow was not established")
			}
			cancelled := time.Now()
			cancel()
			delivered := testwait.Holds(time.Second, 10*time.Millisecond, func() bool {
				for _, c := range relay.Cancels() {
					if c.PID == target.Load() && !c.Forwarded.Before(cancelled) && !c.Closed.IsZero() {
						return true
					}
				}
				return false
			})
			var state, wait string
			var afterStart time.Time
			deferred := admin.Pool.QueryRow(ctx, `select state,coalesce(wait_event,''),query_start from pg_stat_activity where pid=$1`, int32(target.Load())).Scan(&state, &wait, &afterStart) == nil && state == "active" && wait == "ClientWrite" && afterStart.Equal(queryStart)
			once.Do(func() { close(release) })
			got := testwait.Receive(t, "actual resumed FETCH cancellation and cleanup", returned)
			// PostgreSQL's cancel is best effort: the held FETCH may complete, or end in 57014. Either is
			// valid. The fill must still report the context cancellation and no output, and its cancel
			// must reach the server while that first span FETCH is active.
			// The fill's error joins the query's outcome with its cleanup's. The query may carry 57014;
			// only the uncertain case may also carry the relay's own rollback fault, and only when the
			// relay armed and fired it and recorded it on the wire for this backend. Any other SQLSTATE
			// fails.
			querySQLState, cleanupFault, otherSQLState := "", "", ""
			for _, code := range resourcePgErrorCodes(got.err) {
				switch {
				case code == "57014":
					querySQLState = code
				case code == pgrelay.FaultCode && uncertain:
					cleanupFault = code
				default:
					otherSQLState = code
				}
			}
			faultOnWire := false
			for _, s := range relay.Statements() {
				faultOnWire = faultOnWire || s.PID == target.Load() && s.SQL == "rollback" && s.Steered == pgrelay.ActionFail && s.Code == pgrelay.FaultCode
			}
			cleanupOK := cleanupFault == "" || ackFault.Load() && faultOnWire
			fetchOutcome := ""
			for _, s := range relay.Statements() {
				if s.PID == target.Load() && s.SQL == "fetch forward 16 from audit_projection_v1" && s.Start.Before(cancelled) && !s.End.IsZero() {
					fetchOutcome = s.Code
					if s.Code == "" && strings.HasPrefix(s.Tag, "FETCH") {
						fetchOutcome = "completed"
					}
				}
			}
			if !delivered || !deferred || !errors.Is(got.err, context.Canceled) || got.n != 0 || got.done || otherSQLState != "" || !cleanupOK || (fetchOutcome != "completed" && fetchOutcome != "57014") {
				t.Fatalf("native cancellation: delivered=%t deferred_client_write=%t context_canceled=%t n=%d done=%t query_sqlstate=%q cleanup_fault=%q fault_on_wire=%t other_sqlstate=%q fetch_outcome=%q; want the cancel delivered during the active FETCH, the context's cancellation, no output, a completed or 57014 FETCH, and no SQLSTATE but 57014 or the uncertain case's observed rollback fault", delivered, deferred, errors.Is(got.err, context.Canceled), got.n, got.done, querySQLState, cleanupFault, faultOnWire, otherSQLState, fetchOutcome)
			}
			work, err := st.WorkPool(ctx)
			if err != nil {
				t.Fatal(err)
			}
			pid := target.Load()
			rollback := false
			for _, s := range relay.Statements() {
				if s.PID == pid && s.SQL == "rollback" && s.Tag == "ROLLBACK" && s.Code == "" && s.Status == 'I' && s.Ready.After(cancelled) && s.Ready.Sub(cancelled) <= pgmigrate.LockTimeout {
					rollback = true
				}
			}
			var present, temp int
			clean := testwait.Holds(max(time.Duration(0), pgmigrate.LockTimeout+100*time.Millisecond-time.Since(cancelled)), 100*time.Millisecond, func() bool {
				if err := admin.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity where pid=$1`, int32(pid)).Scan(&present); err != nil {
					t.Fatal(err)
				}
				if err := admin.Pool.QueryRow(ctx, `select count(*) from pg_ls_tmpdir() where name like $1`, "pgsql_tmp"+strconvResourcePID(pid)+".%").Scan(&temp); err != nil {
					t.Fatal(err)
				}
				if uncertain {
					return present == 0 && temp == 0
				}
				var idle bool
				if err := admin.Pool.QueryRow(ctx, `select exists(select from pg_stat_activity where pid=$1 and state='idle' and xact_start is null)`, int32(pid)).Scan(&idle); err != nil {
					t.Fatal(err)
				}
				return idle && temp == 0
			})
			stat := work.Stat()
			safe := clean && got.at.Sub(cancelled) <= pgmigrate.LockTimeout
			if uncertain {
				safe = safe && ackFault.Load() && present == 0 && stat.TotalConns() == 0
			} else {
				safe = safe && rollback && present == 1 && stat.TotalConns() == 1 && stat.IdleConns() == 1
			}
			if !safe {
				t.Errorf("uncertain-connection-discarded: mode=%s confirmed_rollback=%t backend_present=%t pool_total=%d idle=%d clean=%t elapsed_ms=%d ack_fault=%t BEFORE Store.Close", name, rollback, present != 0, stat.TotalConns(), stat.IdleConns(), clean, got.at.Sub(cancelled).Milliseconds(), ackFault.Load())
			}
			conn, err := work.Acquire(ctx)
			if err != nil {
				t.Fatal("probe work connection after completed cleanup")
			}
			nextPID := conn.Conn().PgConn().PID()
			conn.Release()
			if (!uncertain && nextPID != pid) || (uncertain && nextPID == pid) {
				t.Errorf("uncertain-connection-discarded: post-cleanup work acquisition reused wrong backend BEFORE Store.Close")
			}
			fresh, err := NewAuditProjection(st, audit.ProjectionVersion1, identity, audit.Redactor{})
			if err != nil {
				t.Fatal(err)
			}
			if n, _, err := fresh.Window(ctx, buf); err != nil || n != len(buf) {
				t.Errorf("uncertain-connection-discarded: next actual projection failed after cleanup BEFORE Store.Close")
			}
			observation := map[string]any{"case": name, "pid": pid, "next_pid": nextPID, "query_sqlstate": querySQLState, "cleanup_fault_sqlstate": cleanupFault, "cleanup_fault_on_wire": faultOnWire, "fetch_outcome": fetchOutcome, "cancel_delivered": delivered, "deferred_client_write": deferred, "rollback_confirmed": rollback, "ack_fault": ackFault.Load(), "backend_present": present != 0, "pool_total": stat.TotalConns(), "cleanup_ms": got.at.Sub(cancelled).Milliseconds(), "temp_files": temp, "socket": hold.Socket, "held_row_bytes": hold.RowBytes, "held_rows_before": hold.RowsBefore, "before_store_close": true}
			data, _ := json.Marshal(observation)
			t.Log("RESOURCE_CLEANUP " + string(data))
			completed++
		})
	}
	if completed == 2 {
		t.Log("RESOURCE_SCENARIO_COMPLETE")
	}
}
func strconvResourcePID(pid uint32) string { return strconv.FormatUint(uint64(pid), 10) }

// resourcePgErrorCodes answers the SQLSTATE of every PostgreSQL error in err's tree, joined errors
// included, in tree order.
func resourcePgErrorCodes(err error) []string {
	var codes []string
	var walk func(error)
	walk = func(err error) {
		if err == nil {
			return
		}
		if p, ok := err.(*pgconn.PgError); ok {
			codes = append(codes, p.Code)
			return
		}
		switch u := err.(type) {
		case interface{ Unwrap() []error }:
			for _, e := range u.Unwrap() {
				walk(e)
			}
		case interface{ Unwrap() error }:
			walk(u.Unwrap())
		}
	}
	walk(err)
	return codes
}
