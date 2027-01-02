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

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

type outageRouteStandIn struct {
	status      int
	body        string
	disposition string
	echo        bool
	mu          sync.Mutex
	sent        []string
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
	if s.disposition != "" {
		w.Header().Set("Dispatch-Outage-Effect-Disposition", s.disposition)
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

func TestCoreOutageRowWaitsForTheRouteAndEndsOnARefusalForGood(t *testing.T) {
	t.Parallel()
	const path = "/api/internal/projects/LEGION/outages"
	for _, tc := range []struct {
		name   string
		status int
		code   string
		body   string
		echo   bool
		want   string
	}{
		{"the router's 404 of a Dispatch with no outage route", http.StatusNotFound, "NO_ROUTE",
			`{"code":"NO_ROUTE","error":"no route for POST ` + path + `","hint":"GET /api/v2 lists every route"}`, false, "waits"},
		{"422 KEY_REUSED", http.StatusUnprocessableEntity, "KEY_REUSED",
			`{"code":"KEY_REUSED","error":"outage effect LEGION/3/41 was already used with different content"}`, true, "ends"},
		{"control: 403 ROLE_HOLDER_FORBIDDEN", http.StatusForbidden, "ROLE_HOLDER_FORBIDDEN",
			`{"code":"ROLE_HOLDER_FORBIDDEN","error":"only the proven daemon of this project can write its outage"}`, true, "retries"},
		{"403 ISSUE_CREATE_SCOPE_REQUIRED: the project's outage grant is off", http.StatusForbidden, "ISSUE_CREATE_SCOPE_REQUIRED",
			`{"code":"ISSUE_CREATE_SCOPE_REQUIRED","error":"the Legion daemon's credential holds no issue-create scope, so it opens project LEGION's outage issue only where DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS names LEGION, and it does not"}`, true, "retries"},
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
				pool: pool, records: records, dispatch: dispatch.New(server.URL, api.DaemonAPIVersion(), dispatch.BearerTransport("dispatch-test-token", nil)),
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

func TestCoreOutageUsesTheDecisionOfOneDispatchWrite(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, action, body, disposition string
		status                          int
		dropped                         bool
	}{
		{name: "open join", action: "join", body: `{"issue":"LEGION-77","ended":false}`, disposition: "applied", status: http.StatusOK},
		{name: "older join after end", action: "join", body: `{"issue":"LEGION-77","ended":true}`, status: http.StatusOK},
		{name: "late join still records a receipt", action: "join", body: `{"issue":"LEGION-77","ended":true}`, disposition: "receipt_only", status: http.StatusOK, dropped: true},
		{name: "duplicate join of an open outage", action: "join", body: `{"issue":"LEGION-77","ended":false}`, disposition: "already_recorded", status: http.StatusOK, dropped: true},
		{name: "fresh end", action: "end", body: `{"issue":"LEGION-77","ended":true}`, disposition: "applied", status: http.StatusOK},
		{name: "older end", action: "end", body: `{"issue":"LEGION-77","ended":true}`, status: http.StatusOK},
		{name: "older empty end", action: "end", status: http.StatusNoContent},
		{name: "late end still records a receipt", action: "end", body: `{"issue":"LEGION-77","ended":true}`, disposition: "receipt_only", status: http.StatusOK, dropped: true},
		{name: "duplicate end", action: "end", body: `{"issue":"LEGION-77","ended":true}`, disposition: "already_recorded", status: http.StatusOK, dropped: true},
		{name: "old response body supplies no disposition", action: "end", body: `{"issue":"LEGION-77","ended":true,"effect_disposition":"already_recorded"}`, status: http.StatusOK},
		{name: "end before join", action: "end", body: `{"code":"OUTAGE_NOT_READY","error":"join has not opened"}`, status: http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stand := &outageRouteStandIn{status: tc.status, body: tc.body, disposition: tc.disposition, echo: true}
			server := httptest.NewServer(stand)
			t.Cleanup(server.Close)
			runner := &outbox{dispatch: dispatch.New(server.URL, api.DaemonAPIVersion(), dispatch.BearerTransport("dispatch-test-token", nil))}
			outage := record.CoreOutage{Project: "LEGION", Action: tc.action, Item: 3, Effect: 41}
			if tc.action == "join" {
				outage.Obligation = &record.ObligationRef{Kind: "step", Subject: "LEGION-208/default/1/implementer/1", Episode: 7}
				outage.LastError = "launch refused"
			}
			row := mustOutboxRow(t, "LEGION-208", outage, time.Now())
			drop, err := runner.effects().Run(t.Context(), row)
			if (err == nil) != (tc.status/100 == 2) || (drop != "") != tc.dropped || runner.effects().Permanent(row, err) {
				t.Fatalf("status %d yielded drop %q and error %v; want dropped=%t, with any refusal retryable", tc.status, drop, err, tc.dropped)
			}
			if sent := stand.requests(); len(sent) != 1 || sent[0] != "POST /api/internal/projects/LEGION/outages core-outage:LEGION:3:41" {
				t.Fatalf("requests = %q; want exactly the original keyed write", sent)
			}
		})
	}
}
