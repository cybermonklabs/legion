//go:build testhooks

package rest_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/agentstream"
	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/conversations"
	"github.com/cybermonklabs/legion/internal/contracts"
)

// TestAStopsCredentialIsAskedBeforeItAndBeforeItsRecord ends the sign-in of a stop at two moments.
// A step of an invocation stores a recovery point before its session is asked to stop, and the
// credential is asked about there: a sign-in that ended by then stops nothing and keeps no key. Once
// the session stopped, the key of every stop keeps what the session withdrew, with or without an
// invocation. That is a record of the key and not the request's first store, so a message is
// withdrawn only while the credential lives, however long a busy issue holds that write. A stop
// refused there keeps its key, and the same stop sent with a new sign-in withdraws the message
// without asking the session again.
//
// Controls: a point that takes no question lets an ended sign-in stop the session, and one that
// counts as the first store lets the step of an ended sign-in record the withdrawal.
func TestAStopsCredentialIsAskedBeforeItAndBeforeItsRecord(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		step    bool
		early   bool
		ended   bool
		status  int
		stops   int
		records int64
		kept    int64
	}{
		{name: "a step whose sign-in ended before the stop", step: true, early: true, ended: true, status: http.StatusUnauthorized},
		{name: "a step whose sign-in ended behind a busy issue", step: true, ended: true, status: http.StatusUnauthorized, stops: 1, kept: 1},
		{name: "a stop without an invocation whose sign-in ended behind a busy issue", ended: true, status: http.StatusUnauthorized, stops: 1, kept: 1},
		{name: "a step whose sign-in lives behind a busy issue", step: true, status: http.StatusOK, stops: 1, records: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pair := testserver.NewCheckPair(t, 0)
			pair.CreateSpec(t)
			message := uuid.NewString()
			apitest.SeedExec(t, pair.Database, "a message that waits for the session", `
				with sent as (
					insert into messages (id, issue_key, author, body, target)
					values ($1::uuid, 'TEST-1', jsonb_build_object('kind', 'user', 'id', $2::text), 'Wait for this.', 'session:' || $3::text)
					returning id
				)
				insert into message_deliveries (message_id, attempt, delivery, session_id, state)
				select id, 1, 'steer', $3::text, 'queued' from sent
			`, message, apitest.CheckPerson, apitest.InterruptTestSession)
			stream := agentstream.NewMemory()
			apitest.SetStopped(t, stream, apitest.InterruptTestSession, message)
			api.ServerDepsForTest(pair.B.Served).AgentStream = stream

			stop := func(signIn http.Header) *http.Request {
				request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v2"+apitest.InterruptTestPath, conversations.AgentInterruptInputForTest{TurnID: "turn"}, "")
				request.Header = signIn.Clone()
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set(contracts.IdempotencyKeyHeader, "stop")
				if row.step {
					request.Header.Set(contracts.DispatchInvocationIDHeader, "late-stop")
					request.Header.Set(contracts.DispatchInvocationDigestHeader, strings.Repeat("a", 64))
				}
				return request
			}
			var response *httptest.ResponseRecorder
			if row.early {
				response = apitest.ServedBy(stopThatStartsLate(pair, func() {
					pair.B.SignOut(t)
					pair.B.Clock.Advance(apitest.RevokedWithin)
				}), stop(pair.Cookie))
			} else {
				response = answeredBehindAnotherProcess(t, pair, stop(pair.Cookie), func(t *testing.T) {
					if row.ended {
						pair.B.SignOut(t)
					}
				})
			}
			if response.Code != row.status {
				t.Fatalf("the stop: %d %s, want %d", response.Code, response.Body, row.status)
			}
			if asked := stream.Interrupts(apitest.InterruptTestSession); len(asked) != row.stops {
				t.Errorf("the session was asked to stop %q, want %d requests", asked, row.stops)
			}
			for what, count := range map[string]struct {
				statement string
				want      int64
			}{
				"withdrawals": {`select count(*) from message_deliveries where withdrawn_at is not null`, row.records},
				"keys that keep what the session withdrew": {
					`select count(*) from request_keys where jsonb_array_length(recovery->'withdrawn') = 1 and status is null and committed_at is null and leased_at is null`, row.kept,
				},
				"keys": {`select count(*) from request_keys`, row.records + row.kept},
			} {
				if found := apitest.CountRows(t, pair.Database, count.statement); found != count.want {
					t.Errorf("%d %s are stored, want %d", found, what, count.want)
				}
			}
			if !row.ended {
				return
			}
			again := apitest.ServedBy(pair.B.Handler, stop(apitest.SeedCheckCookie(t, pair.Database)))
			if again.Code != http.StatusOK {
				t.Fatalf("the stop sent again with a new sign-in: %d %s, want 200", again.Code, again.Body)
			}
			if records := apitest.CountRows(t, pair.Database, `select count(*) from message_deliveries where withdrawn_at is not null`); records != 1 {
				t.Errorf("%d withdrawals are stored after the repeat, want 1", records)
			}
			if asked := stream.Interrupts(apitest.InterruptTestSession); len(asked) != 1 {
				t.Errorf("the session was asked to stop %q after the repeat, want one request", asked)
			}
		})
	}
}

func stopThatStartsLate(pair *testserver.CheckPair, meanwhile func()) http.Handler {
	mux := http.NewServeMux()
	for _, route := range api.ServerRoutesForTest(pair.B.Served) {
		if route.Method+" "+route.Pattern != "POST /api/v2/agents/{session_id}/interrupts" {
			continue
		}
		stop := route.Handler
		route.Handler = func(w http.ResponseWriter, r *http.Request) {
			meanwhile()
			stop(w, r)
		}
		mux.Handle(route.Method+" "+route.Pattern, api.ServerRouteHandlerForTest(pair.B.Served, route))
	}
	return mux
}
