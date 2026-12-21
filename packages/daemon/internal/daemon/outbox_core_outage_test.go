package daemon

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// outageRouteStandIn is Dispatch's outage route as the daemon's own client (dispatch.HTTPClient)
// meets it: it answers every request with status and body, names the request's key back where
// Dispatch's keyed layer answered (echo), as it does on each of its answers, and keeps each request's
// path and key.
type outageRouteStandIn struct {
	status int
	body   string
	echo   bool
	mu     sync.Mutex
	sent   []string
}

func (s *outageRouteStandIn) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	key := r.Header.Get(dispatch.IdempotencyKeyHeader)
	s.mu.Lock()
	s.sent = append(s.sent, r.Method+" "+r.URL.Path+" "+key)
	s.mu.Unlock()
	if s.echo {
		w.Header().Set(dispatch.IdempotencyKeyHeader, key)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(s.status)
	_, _ = io.WriteString(w, s.body)
}

func (s *outageRouteStandIn) requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.sent...)
}

// A core_outage row ends on a refusal Dispatch makes the same way however often the write is sent
// (dispatch.PermanentRefusal), with one ERROR line that names the refusal, since a retry of it
// would never end and tell nobody: 422 KEY_REUSED, an effect's key sent with another body. The
// router's 404 of a Dispatch that serves no outage route, under /api/v1's code or /api/v2's, is a
// wait (waitsForTheRoute), so the daemon and Dispatch deploy in either order. The controls are the
// answers a retry rides out, each retried on the row's first backoff and logged as a failure: a
// credential answer (403), and the route's own 503 OUTAGE_NOT_READY. Each row is queued on Postgres,
// claimed as a lane claims it (claimDueOutboxRow), and run as runRow runs it: execute, then settle
// with execute's answer.
func TestCoreOutageRowWaitsForTheRouteAndEndsOnARefusalForGood(t *testing.T) {
	t.Parallel()
	const path = "/api/v2/projects/LEGION/legion-outages"
	for _, tc := range []struct {
		name   string
		status int
		code   string
		body   string
		echo   bool
		// want is what the run comes to: "waits", "retries" or "ends".
		want string
	}{
		{"the router's 404 of a Dispatch older than /api/v2", http.StatusNotFound, "NOT_FOUND",
			`{"code":"NOT_FOUND","error":"no route for POST ` + path + `","hint":"GET /api/v1 lists every route"}`, false, "waits"},
		{"the router's 404 of a Dispatch with no outage route", http.StatusNotFound, "NO_ROUTE",
			`{"code":"NO_ROUTE","error":"no route for POST ` + path + `","hint":"GET /api/v2 lists every route"}`, false, "waits"},
		{"422 KEY_REUSED", http.StatusUnprocessableEntity, "KEY_REUSED",
			`{"code":"KEY_REUSED","error":"outage effect LEGION/3/41 was already used with different content"}`, true, "ends"},
		{"control: 403 ROLE_HOLDER_FORBIDDEN", http.StatusForbidden, "ROLE_HOLDER_FORBIDDEN",
			`{"code":"ROLE_HOLDER_FORBIDDEN","error":"only the proven daemon of this project can write its outage"}`, true, "retries"},
		{"control: 503 OUTAGE_NOT_READY", http.StatusServiceUnavailable, "OUTAGE_NOT_READY",
			`{"code":"OUTAGE_NOT_READY","error":"project LEGION already has open outage item 2; this join lands once it ends"}`, true, "retries"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			stand := &outageRouteStandIn{status: tc.status, body: tc.body, echo: tc.echo}
			server := httptest.NewServer(stand)
			t.Cleanup(server.Close)
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			now := time.Now().UTC().Truncate(time.Microsecond)
			enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-208", record.CoreOutage{Project: "LEGION", Action: "join", Item: 3, Effect: 41,
				Obligation: &record.ObligationRef{Kind: "step", Subject: "LEGION-208/default/1/implementer/1", Episode: 7}, LastError: "launch refused"}, now))
			logs := &syncBuffer{}
			runner := &outbox{
				project: "legion", dispatchProject: "LEGION", log: slog.New(slog.NewJSONHandler(logs, nil)),
				pool: pool, records: records, dispatch: dispatch.New(server.URL, dispatch.BearerTransport("dispatch-test-token", nil)),
				now:           func() time.Time { return now },
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now },
			}
			row := claimDueOutboxRow(t, pool, records, now)

			err := runner.execute(ctx, row)
			waits, permanent := errors.Is(err, wait.ErrWaiting), permanentRefusal(row, err)
			runner.settle(ctx, row, err)

			if sent := stand.requests(); len(sent) != 1 || sent[0] != "POST "+path+" core-outage:LEGION:3:41" {
				t.Fatalf("UNKNOWN: requests = %q, want the row's one join on the outage route under its effect's key, so Dispatch's answer was met", sent)
			}
			var attempts int
			var nextAt time.Time
			var lastError string
			kept := true
			if err := pool.QueryRow(ctx, `select attempts, next_at, last_error from outbox where id = $1`, row.ID).Scan(&attempts, &nextAt, &lastError); errors.Is(err, pgx.ErrNoRows) {
				kept = false
			} else if err != nil {
				t.Fatalf("read outbox row %d: %v", row.ID, err)
			}
			failed := loggedMessages(t, logs.String(), "outbox row failed")
			waited := loggedMessages(t, logs.String(), "outbox row waits")
			var refusal *dispatch.Error
			switch tc.want {
			case "waits":
				if !waits || permanent || errors.As(err, &refusal) || !strings.Contains(err.Error(), "no route for POST "+path) {
					t.Fatalf("the run = %v (a wait: %t, refused for good: %t); want a wait naming the router's answer and wrapping none of it", err, waits, permanent)
				}
				if !kept || attempts != 1 || !nextAt.Equal(now.Add(fault.Backoff(0))) || len(waited) != 1 || len(failed) != 0 {
					t.Fatalf("row kept %t on attempt %d due at %s, %d wait lines and %d failure lines; want the row kept on attempt 1 due at %s, logged once as a wait",
						kept, attempts, nextAt, len(waited), len(failed), now.Add(fault.Backoff(0)))
				}
			case "retries":
				if waits || permanent || !errors.As(err, &refusal) || refusal.Status != tc.status || refusal.Code != tc.code {
					t.Fatalf("the run = %v (a wait: %t, refused for good: %t); want Dispatch's %d %s, retried", err, waits, permanent, tc.status, tc.code)
				}
				if !kept || attempts != 1 || !nextAt.Equal(now.Add(fault.Backoff(0))) || !strings.Contains(lastError, tc.code) || len(failed) != 1 || len(waited) != 0 {
					t.Fatalf("row kept %t on attempt %d due at %s with error %q, %d failure lines and %d wait lines; want the row kept on attempt 1 due at %s, keeping %s, logged once as a failure",
						kept, attempts, nextAt, lastError, len(failed), len(waited), now.Add(fault.Backoff(0)), tc.code)
				}
			case "ends":
				if waits || !permanent || !errors.As(err, &refusal) || refusal.Status != tc.status || refusal.Code != tc.code {
					t.Fatalf("the run = %v (a wait: %t, refused for good: %t); want Dispatch's %d %s, refused for good", err, waits, permanent, tc.status, tc.code)
				}
				reasons := loggedLines(t, logs.String(), `"code":"`+tc.code+`"`)
				if kept || len(failed) != 0 || len(reasons) != 1 || reasons[0]["level"] != "ERROR" || reasons[0]["row"] != float64(row.ID) ||
					reasons[0]["status"] != float64(tc.status) || !strings.Contains(reasons[0]["error"].(string), "already used with different content") {
					t.Fatalf("row kept %t, %d failure lines, lines naming %s %+v; want the row ended at this run with one ERROR line naming the row and Dispatch's refusal",
						kept, len(failed), tc.code, reasons)
				}
			}
		})
	}
}

func TestNoticeIssueCarrierOutageSurvivesUnavailableDispatch(t *testing.T) {
	t.Parallel()
	r := newCoreRig(t, false, false)
	r.runner.dispatch = nil
	const issue = "LEGION-1"
	id := r.queue(issue, phaseFinished)
	r.run() // The unavailable issue post contributes to the project's outage.
	r.run() // The valid outage join is now due, but cannot call Dispatch yet.

	var attempts int
	var lastError string
	if err := r.pool.QueryRow(t.Context(), `select attempts, last_error from outbox
		where issue = $1 and kind = 'core_outage' and payload->>'action' = 'join'`, issue).Scan(&attempts, &lastError); err != nil {
		t.Fatalf("read the owed outage join: %v", err)
	}
	if attempts != 1 || !strings.Contains(lastError, "has no Dispatch client") {
		t.Fatalf("outage join made %d attempts with error %q, want one retried attempt naming the missing Dispatch client", attempts, lastError)
	}

	board := &refusingNoticeBoard{postingDispatch: postingDispatch{t: t}}
	r.runner.dispatch = board
	r.after(time.Minute)
	r.run()
	if len(board.joins) != 1 || board.joins[0].Kind != "notice-issue" || board.joins[0].Subject != issue || board.joins[0].Episode != id {
		t.Fatalf("outage joins = %+v; want one contribution for the original issue carrier of row %d", board.joins, id)
	}
	if len(board.ends) != 1 || board.ends[0] != board.joins[0].Item || board.postsTo(issue) != 1 || alertsKeyed(r.alerts, id) != 1 {
		t.Fatalf("outage ends %v, %d issue posts, %d alerts; want one end for the joined item, one post, and one alert",
			board.ends, board.postsTo(issue), alertsKeyed(r.alerts, id))
	}
	if left := outboxRows(t, r.pool); left != 0 {
		t.Fatalf("after Dispatch recovered %d outbox rows remain, want none", left)
	}
}

func TestANoticeStartCanJoinAnotherOutageAfterItRecovers(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	var writes []record.CoreOutage
	queue := func(_ context.Context, _ pgx.Tx, _ string, payload record.OutboxPayload) error {
		writes = append(writes, payload.(record.CoreOutage))
		return nil
	}
	for _, failed := range []bool{true, true, false, true, false} {
		if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
			return corerun.CarryNoticeOutage(ctx, tx, "LEGION", "LEGION-1", 43, "start", "cannot start", failed, queue)
		}); err != nil {
			t.Fatal(err)
		}
	}
	if len(writes) != 4 || writes[0].Action != "join" || writes[1].Action != "end" ||
		writes[2].Action != "join" || writes[3].Action != "end" ||
		writes[0].Item != writes[1].Item || writes[2].Item != writes[3].Item || writes[0].Item == writes[2].Item {
		t.Fatalf("writes %+v, want two distinct start outage items, each joined and ended once", writes)
	}
	for i := 1; i < len(writes); i++ {
		if writes[i].Effect <= writes[i-1].Effect {
			t.Fatalf("writes %+v, want a new Dispatch effect identity on every write", writes)
		}
	}
}
