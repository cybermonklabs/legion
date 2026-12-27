package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testwait"
)

const idleBoundSetting = "idle_in_transaction_session_timeout"

func withShortIdleBound(t *testing.T, database *store.Store, tracer pgx.QueryTracer) *store.Store {
	t.Helper()
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		if tracer != nil {
			config.ConnConfig.Tracer = tracer
		}
		if _, bounded := config.ConnConfig.RuntimeParams[idleBoundSetting]; bounded {
			config.ConnConfig.RuntimeParams[idleBoundSetting] = "500"
		}
	})
}

func TestAWriteGoesOnOnceTheIdleHolderOfItsLockIsEnded(t *testing.T) {
	t.Parallel()
	database := withShortIdleBound(t, storetest.Open(t), nil)
	handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database})
	issue := createTestIssue(t, handler, "IDLE", "An issue whose lock an idle session holds")
	hold := lockstep.HoldOwner(t, database, &lockstep.Hold{Name: issue + "'s owner lock"}, store.IssueOwner(issue))
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "Goes on."}, "alice")
	}()
	answer := testwait.Receive(t, "the comment to be stored once the session that holds its issue's lock was ended", answered)
	if answer.Code != http.StatusCreated {
		t.Fatalf("the comment behind an idle holder: status=%d body=%s, want 201", answer.Code, answer.Body.String())
	}
	if _, err := hold.Tx.Exec(context.Background(), `select 1`); !store.ReadSQLState(err).Is(pgerrcode.IdleInTransactionSessionTimeout) {
		t.Fatalf("the idle holder's next statement = %v, want its session ended with %s", err, pgerrcode.IdleInTransactionSessionTimeout)
	}
}

func TestAWriteWhoseIdleSessionWasEndedAnswersAsALostConnection(t *testing.T) {
	t.Parallel()
	for _, atCommit := range []bool{false, true} {
		name := "before its last statement"
		if atCommit {
			name = "before its commit"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			answers := make(map[string]string)
			for _, end := range []string{"idle", "terminated"} {
				answers[end] = answerOfAnEndedSession(t, end == "terminated", atCommit)
			}
			if answers["idle"] != answers["terminated"] {
				t.Errorf("a write whose session was ended for being idle answered %s, want the answer of a lost connection, %s", answers["idle"], answers["terminated"])
			}
		})
	}
}

func answerOfAnEndedSession(t *testing.T, terminate, atCommit bool) string {
	t.Helper()
	const key = "ended-session"
	plain := storetest.Open(t)
	gate := storetest.NewStatementGate()
	database := withShortIdleBound(t, plain, gate)
	handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database})
	issue := createTestIssue(t, handler, "IDLE", "An issue whose writer stalls")
	send := func() *httptest.ResponseRecorder {
		return keyedRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "Stored once."}, "alice", key)
	}
	reached := false
	stall := func(_ context.Context, conn *pgx.Conn) {
		reached = true
		pid := conn.PgConn().PID()
		if opened := storetest.ReadBackend(plain, pid); !opened.IdleInTransaction() {
			t.Errorf("the write stalls with its backend %+v, want it idle in its transaction", opened)
		}
		if terminate {
			if _, err := plain.Pool.Exec(context.Background(), `select pg_terminate_backend($1)`, int64(pid)); err != nil {
				t.Errorf("terminate the write's session: %v", err)
			}
		}
		testwait.Until(t, "the stalled write's session to be ended", func() (storetest.Backend, bool) {
			backend := storetest.ReadBackend(plain, pid)
			return backend, backend.Err == nil && !backend.There
		})
	}
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "update request_keys set committed_at")
	}, func(ctx context.Context, conn *pgx.Conn) {
		if !atCommit {
			stall(ctx, conn)
			return
		}
		isCommit := func(data pgx.TraceQueryStartData) bool { return data.SQL == "commit" }
		var ofTheWrite func(context.Context, *pgx.Conn)
		ofTheWrite = func(ctx context.Context, committing *pgx.Conn) {
			if committing == conn {
				stall(ctx, conn)
				return
			}
			gate.Arm(isCommit, ofTheWrite)
		}
		gate.Arm(isCommit, ofTheWrite)
	})
	stalled := send()
	if !reached {
		t.Fatalf("the write answered %d %s without reaching the stall", stalled.Code, stalled.Body.String())
	}
	if stalled.Code < 500 || replayed(stalled) {
		t.Fatalf("the write whose session was ended: status=%d body=%s, want a 5xx", stalled.Code, stalled.Body.String())
	}
	var comments int
	if err := plain.Pool.QueryRow(context.Background(), `select count(*) from comments where issue_key = $1`, issue).Scan(&comments); err != nil {
		t.Fatal(err)
	}
	if keys := countRequestKeys(t, plain); comments != 0 || keys != 0 {
		t.Fatalf("the write whose session was ended left %d comments and %d request keys, want none of either", comments, keys)
	}
	if again := send(); again.Code != http.StatusCreated || replayed(again) {
		t.Fatalf("the same request again: status=%d body=%s replayed=%t, want it stored as a first one", again.Code, again.Body.String(), replayed(again))
	}
	return stalled.Result().Status + " " + stalled.Body.String()
}
