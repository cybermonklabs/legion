package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestPerUserAgentStateRoundTripsAndIsIsolated(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	cutoff := databaseNow(t, database.Pool).UTC().Add(-time.Minute).Truncate(time.Millisecond)
	saved := dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/planner-session/state", map[string]any{
		"cleared_before": cutoff.Format(time.RFC3339Nano),
	}, "alice")
	if saved.Code != http.StatusOK {
		t.Fatalf("save Alice agent state: status=%d body=%s", saved.Code, saved.Body.String())
	}
	if got := decodeBody[userAgentState](t, saved); !parseTimestamp(t, *got.ClearedBefore).Equal(cutoff) {
		t.Fatalf("saved cleared_before = %v, want %s", got.ClearedBefore, cutoff.Format(time.RFC3339Nano))
	}

	alice := dispatchRequest(t, handler, http.MethodGet, "/api/v1/me/agents/state", nil, "alice")
	if alice.Code != http.StatusOK {
		t.Fatalf("Alice agent state: status=%d body=%s", alice.Code, alice.Body.String())
	}
	state := decodeBody[map[string]userAgentState](t, alice)
	if entry, ok := state["planner-session"]; !ok || !parseTimestamp(t, *entry.ClearedBefore).Equal(cutoff) {
		t.Fatalf("Alice agent state = %#v, want planner-session cleared before %s", state, cutoff.Format(time.RFC3339Nano))
	}

	later := cutoff.Add(30 * time.Second)
	moved := dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/planner-session/state", map[string]any{
		"cleared_before": later.Format(time.RFC3339Nano),
	}, "alice")
	if moved.Code != http.StatusOK {
		t.Fatalf("move Alice cutoff: status=%d body=%s", moved.Code, moved.Body.String())
	}
	state = decodeBody[map[string]userAgentState](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/me/agents/state", nil, "alice"))
	if len(state) != 1 || !parseTimestamp(t, *state["planner-session"].ClearedBefore).Equal(later) {
		t.Fatalf("Alice agent state after second clear = %#v, want one entry at %s", state, later.Format(time.RFC3339Nano))
	}

	bob := dispatchRequest(t, handler, http.MethodGet, "/api/v1/me/agents/state", nil, "bob")
	if bob.Code != http.StatusOK || strings.Contains(bob.Body.String(), "planner-session") {
		t.Fatalf("Bob agent state leaked Alice's clear: status=%d body=%s", bob.Code, bob.Body.String())
	}
	if bob.Body.String() != "{}\n" && bob.Body.String() != "{}" {
		t.Fatalf("Bob agent state = %q, want an empty object (not null)", bob.Body.String())
	}

	for _, probe := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/api/v1/me/agents/state", nil},
		{http.MethodPut, "/api/v1/me/agents/planner-session/state", map[string]any{
			"actor": map[string]string{"kind": "session", "id": "planner-session"}, "cleared_before": cutoff.Format(time.RFC3339Nano),
		}},
	} {
		session := agentRequest(t, handler, probe.method, probe.path, probe.body, "agent-token")
		if session.Code != http.StatusForbidden || !strings.Contains(session.Body.String(), `"code":"`+apicode.OAuthScopeRequired.V1Name()+`"`) ||
			!strings.Contains(session.Body.String(), model.ScopePerson) {
			t.Fatalf("%s %s as the shared token: status=%d body=%s, want 403 %s naming the %s scope",
				probe.method, probe.path, session.Code, session.Body.String(), apicode.OAuthScopeRequired.V1Name(), model.ScopePerson)
		}
	}
	own := agentRequest(t, handler, http.MethodGet, "/api/v1/me/agents/state", nil,
		personalTokenHolding(t, database, model.ScopePerson))
	if own.Code != http.StatusOK {
		t.Fatalf("Alice's own token reading her agent state: status=%d body=%s", own.Code, own.Body.String())
	}
	if read := decodeBody[map[string]userAgentState](t, own); len(read) != 1 ||
		!parseTimestamp(t, *read["planner-session"].ClearedBefore).Equal(later) {
		t.Fatalf("Alice's own token read %#v, want her one entry at %s", read, later.Format(time.RFC3339Nano))
	}
}

func TestPerUserAgentStateRejectsMalformedAndFutureCutoffs(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, time.January, 1, 12, 0, 0, 0, time.UTC))
	handler, _, _ := newTestServer(t, testServerOptions{clock: fake})
	for name, body := range map[string]map[string]any{
		"missing":    {},
		"not a time": {"cleared_before": "yesterday"},
		"future":     {"cleared_before": fake.Now().Add(agentStateCutoffSkew + time.Microsecond).Format(time.RFC3339Nano)},
	} {
		response := dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/planner-session/state", body, "alice")
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_STATE"`) {
			t.Fatalf("%s cutoff: status=%d body=%s, want 400 INVALID_STATE", name, response.Code, response.Body.String())
		}
	}
	state := decodeBody[map[string]userAgentState](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/me/agents/state", nil, "alice"))
	if len(state) != 0 {
		t.Fatalf("a rejected cutoff was stored: %#v", state)
	}
	ahead := dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/planner-session/state", map[string]any{
		"cleared_before": fake.Now().Add(5 * time.Second).Format(time.RFC3339Nano),
	}, "alice")
	if ahead.Code != http.StatusOK {
		t.Fatalf("cutoff seconds ahead of the server clock: status=%d body=%s", ahead.Code, ahead.Body.String())
	}
}

func parseTimestamp(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		t.Fatalf("parse timestamp %q: %v", value, err)
	}
	return parsed
}

func requireAgentStateJSON(t *testing.T, answer *httptest.ResponseRecorder, want any) {
	t.Helper()
	got := decodeBody[any](t, answer)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("agent state = %#v, want %#v; body=%s", got, want, answer.Body)
	}
}

func requireAgentMarksRefused(t *testing.T, rig *privateProjectRig, login, session string) {
	t.Helper()
	const at = "2026-01-01T10:00:00Z"
	for index, body := range []map[string]any{{"pinned": true}, {"cleared_before": at}, {"read_through": at}} {
		for version, refused := range map[string]*httptest.ResponseRecorder{
			"v1": dispatchRequest(t, rig.handler, http.MethodPut, "/api/v1/me/agents/"+session+"/state", body, login),
			"v2": keyedRequest(t, rig.handler, http.MethodPatch, "/api/v2/me/marks/agent/"+session, body, login, fmt.Sprintf("refused-%s-%d", session, index)),
		} {
			expectRefusal(t, fmt.Sprintf("%s mark %v on %s", version, body, session), refused, http.StatusBadRequest, "INVALID_STATE", "this id cannot be marked")
		}
	}
	if kept := countRows(t, rig.database, `select count(*) from request_keys where login = $1 and idempotency_key like 'refused-%'`, login); kept != 0 {
		t.Errorf("the refused marks on %s keep %d request keys, want none", session, kept)
	}
	requireAgentStateJSON(t, dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/me/marks/agent/"+session, nil, login), map[string]any{
		"kind": "agent", "id": session, "pinned": false, "unread_replies": float64(0),
	})
}

func TestPerUserAgentStateWritesTakeOnlyAVisibleAgent(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	const full = "mark-write-full@example.com"
	const limited = "mark-write-limited@example.com"
	const cleared = "2026-01-01T10:00:00Z"
	const read = "2026-01-01T11:00:00Z"
	const earlier = "2026-01-01T09:00:00Z"
	seedMember(t, rig.database, rig.deps, full, "full", "")
	seedMember(t, rig.database, rig.deps, limited, "restricted", brokerTestProject)
	seedExec(t, rig.database, "the hidden and visible write targets", `
		insert into agent_sessions (id, project_key, placed_by_broker, person) values
			('owned-write-hidden', $1, true, 'alice'),
			('owned-write-visible', $2, true, 'alice')`, privateTestProject, brokerTestProject)
	rig.makePrivate(t)
	for _, login := range []string{full, limited} {
		for _, session := range []string{"owned-write-hidden", "owned-write-missing", "owned-write-visible"} {
			t.Run(login+"/"+session, func(t *testing.T) {
				if session != "owned-write-visible" {
					requireAgentMarksRefused(t, rig, login, session)
					return
				}
				put := func(body any) map[string]any {
					t.Helper()
					answer := dispatchRequest(t, rig.handler, http.MethodPut, "/api/v1/me/agents/"+session+"/state", body, login)
					requireTaken(t, "write caller-owned v1 agent state", answer, http.StatusOK)
					written := decodeBody[map[string]any](t, answer)
					recipients, ok := written["write_recipients"].(map[string]any)
					if !ok || recipients["items"] == nil {
						t.Fatalf("v1 write omitted its recipient answer: %s", answer.Body)
					}
					delete(written, "write_recipients")
					return written
				}
				pinned := put(map[string]any{"pinned": true})
				at, ok := pinned["pinned_at"].(string)
				if !ok || parseTimestamp(t, at).IsZero() {
					t.Fatalf("pin write = %#v, want its stored timestamp", pinned)
				}
				wantPin := map[string]any{"pinned_at": at, "unread_replies": float64(0)}
				if !reflect.DeepEqual(pinned, wantPin) {
					t.Errorf("pin write = %#v, want %#v", pinned, wantPin)
				}
				clearedState := put(map[string]any{"cleared_before": cleared})
				wantState := map[string]any{"cleared_before": cleared, "pinned_at": at, "unread_replies": float64(0)}
				if !reflect.DeepEqual(clearedState, wantState) {
					t.Errorf("clear write = %#v, want %#v", clearedState, wantState)
				}
				body := map[string]any{"read_through": read}
				request := newDispatchRequest(t, http.MethodPatch, "/api/v2/me/marks/agent/"+session, body, login)
				request.Header.Set(contracts.IdempotencyKeyHeader, "owned-read-"+session)
				written := rig.serve(request)
				requireTaken(t, "write caller-owned v2 agent state", written, http.StatusOK)
				readBack := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/me/marks/agent/"+session, nil, login)
				requireTaken(t, "read the v2 agent write", readBack, http.StatusOK)
				wantMark := map[string]any{
					"kind": "agent", "id": session, "pinned": true, "pinned_at": at,
					"cleared_before": cleared, "read_through": read, "unread_replies": float64(0),
				}
				requireAgentStateJSON(t, readBack, wantMark)
				answer := decodeBody[map[string]any](t, written)
				recipients, ok := answer["write_recipients"].(map[string]any)
				if !ok || recipients["items"] == nil {
					t.Fatalf("v2 write omitted its recipient answer: %s", written.Body)
				}
				delete(answer, "write_recipients")
				if !reflect.DeepEqual(answer, wantMark) {
					t.Errorf("v2 write = %#v, want readback %#v", answer, wantMark)
				}
				replayRequest := newDispatchRequest(t, http.MethodPatch, "/api/v2/me/marks/agent/"+session, body, login)
				replayRequest.Header.Set(contracts.IdempotencyKeyHeader, "owned-read-"+session)
				replayedWrite := rig.serve(replayRequest)
				requireTaken(t, "replay the caller's v2 mark write", replayedWrite, http.StatusOK)
				if !replayed(replayedWrite) || !reflect.DeepEqual(decodeBody[any](t, replayedWrite), decodeBody[any](t, written)) {
					t.Errorf("keyed replay = %d %s, want the original %s", replayedWrite.Code, replayedWrite.Body, written.Body)
				}
				if replayedWrite.Header().Get("Content-Type") != written.Header().Get("Content-Type") ||
					replayedWrite.Header().Get(contracts.IdempotencyKeyHeader) != "owned-read-"+session {
					t.Errorf("keyed replay headers = %v, want the original content type and request key", replayedWrite.Header())
				}
				if strings.Contains(replayedWrite.Body.String(), "agent_mark_version") ||
					strings.Contains(replayedWrite.Body.String(), "dependencies") {
					t.Errorf("keyed replay exposed private evidence: %s", replayedWrite.Body)
				}
				for _, route := range []struct{ method, path string }{
					{http.MethodPut, "/api/v1/me/agents/" + session + "/state"},
					{http.MethodPatch, "/api/v2/me/marks/agent/" + session},
				} {
					for _, invalid := range []struct {
						name string
						body string
					}{
						{"malformed", "{"},
						{"wrong-type", `{"pinned":"yes"}`},
						{"invalid-time", `{"read_through":"not-a-time"}`},
					} {
						badKey := "owned-invalid-" + route.method + "-" + session + "-" + invalid.name
						request := rawJSONRequest(route.method, route.path, invalid.body)
						request.Header.Set("X-Dispatch-User", login)
						request.Header.Set(contracts.IdempotencyKeyHeader, badKey)
						refused := rig.serve(request)
						requireTaken(t, "refuse an invalid caller-owned state write", refused, http.StatusBadRequest)
						wantKeys := int64(0)
						if route.method == http.MethodPatch && invalid.name == "invalid-time" {
							wantKeys = 1
							request := rawJSONRequest(route.method, route.path, invalid.body)
							request.Header.Set("X-Dispatch-User", login)
							request.Header.Set(contracts.IdempotencyKeyHeader, badKey)
							again := rig.serve(request)
							requireTaken(t, "replay an invalid timestamp verdict", again, http.StatusBadRequest)
							if !replayed(again) || !reflect.DeepEqual(decodeBody[any](t, refused), decodeBody[any](t, again)) {
								t.Errorf("invalid timestamp replay = %s, want %s", again.Body, refused.Body)
							}
						}
						if got := countRows(t, rig.database, `select count(*) from request_keys where login = $1 and idempotency_key = $2`, login, badKey); got != wantKeys {
							t.Errorf("invalid %s body %s kept %d request keys, want %d", route.method, invalid.body, got, wantKeys)
						}
					}
				}
				stale := put(map[string]any{"read_through": earlier})
				wantState["read_through"] = read
				if !reflect.DeepEqual(stale, wantState) {
					t.Errorf("stale read = %#v, want retained pin and read %#v", stale, wantState)
				}
				unpinned := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v2/me/marks/agent/"+session,
					map[string]any{"pinned": false}, login)
				requireTaken(t, "unpin caller-owned state", unpinned, http.StatusOK)
				wantMark["pinned"] = false
				delete(wantMark, "pinned_at")
				requireAgentStateJSON(t, dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/me/marks/agent/"+session, nil, login), wantMark)
				retained := newDispatchRequest(t, http.MethodPatch, "/api/v2/me/marks/agent/"+session, body, login)
				retained.Header.Set(contracts.IdempotencyKeyHeader, "owned-read-"+session)
				afterUnpin := rig.serve(retained)
				requireTaken(t, "retain the original mark after a later unpin", afterUnpin, http.StatusOK)
				if !replayed(afterUnpin) || !reflect.DeepEqual(decodeBody[any](t, afterUnpin), decodeBody[any](t, written)) {
					t.Errorf("replay after unpin = %s, want original %s", afterUnpin.Body, written.Body)
				}
			})
		}
	}
	if got := countRows(t, rig.database, `select count(*) from agent_sessions where id = 'owned-write-missing'`); got != 0 {
		t.Errorf("unknown-ID writes created %d session identities", got)
	}
}
