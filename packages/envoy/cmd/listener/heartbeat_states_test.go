package main

// What a session sees of itself and of its role claims while its heartbeats take the unchanged
// path: its live, unresponsive and gone states, and the role claim route's answers.

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
)

// registryState is what GET /v1/registry/<session_id> answers of a session, whichever body it
// answers with: its status, the state it names and the last registration it names.
type registryState struct {
	status   int
	State    string `json:"state"`
	LastSeen int64  `json:"last_seen"`
}

func readRegistryState(t *testing.T, rig *causeRig, sessionID, query string) registryState {
	t.Helper()
	recorder := rig.send(http.MethodGet, "/v1/registry/"+sessionID+query, "", nil)
	state := registryState{status: recorder.Code}
	if err := json.Unmarshal(recorder.Body.Bytes(), &state); err != nil {
		t.Fatalf("decode GET /v1/registry/%s%s: %v: %s", sessionID, query, err, recorder.Body.String())
	}
	return state
}

// requireRegistryState fails the row unless GET /v1/registry/<session_id> with query answers
// status, state and lastSeen of s on rig, and the listener's copy reads s in state.
func requireRegistryState(t *testing.T, rig *causeRig, s *causeSession, query string, status int, state session.State, lastSeen int64, what string) {
	t.Helper()
	got := readRegistryState(t, rig, s.id, query)
	if got.status != status || got.State != string(state) || got.LastSeen != lastSeen {
		t.Errorf("%s: GET /v1/registry/%s%s answered %d, state %q, last_seen %d; want %d, state %q, last_seen %d",
			what, s.id, query, got.status, got.State, got.LastSeen, status, state, lastSeen)
	}
	if _, read := rig.harness.sessions.Lookup(s.id); read != state {
		t.Errorf("%s: the listener's copy reads %s %s, want %s", what, s.id, read, state)
	}
}

// TestASessionOnTheUnchangedPathIsLiveThenUnresponsiveThenGoneAsBefore sends a kept session's
// heartbeats a contracts.SessionHeartbeat apart on the session registry's fake clock, each taking
// the unchanged path, and then stops them. The session reads live while it heartbeats and still
// after three heartbeats it missed, unresponsive once the live window has passed its last
// heartbeat, and gone once the gone horizon has too, each read through GET /v1/registry/<id> with
// and without include=unresponsive and through the listener's copy, every answer naming its last
// heartbeat, as a session whose registrations all take the full path reads.
func TestASessionOnTheUnchangedPathIsLiveThenUnresponsiveThenGoneAsBefore(t *testing.T) {
	t.Parallel()
	c := newHeartbeatCase(t, causeRigConfig{})
	clock := c.a.harness.sessionClock
	s := newCauseSession(t, "states", "notifications.team.states")
	c.keep(t, s)
	live, horizon := c.a.harness.sessions.Windows()
	if missed := 3 * contracts.SessionHeartbeat; missed >= live {
		t.Fatalf("three missed heartbeats (%s) reach the live window (%s); the row needs them inside it", missed, live)
	}
	var last time.Time
	for heartbeat := range 3 {
		clock.Advance(contracts.SessionHeartbeat)
		c.register(t, s, fmt.Sprintf("heartbeat %d, a heartbeat after the last", heartbeat+1), wantUnchangedPath)
		last = clock.Now()
		requireRegistryState(t, c.a, s, "", http.StatusOK, session.Live, last.UnixMilli(), fmt.Sprintf("after heartbeat %d", heartbeat+1))
	}
	if entry, err := c.a.harness.sessions.Get(s.id); err != nil || entry.UpdatedAt != last.UnixMilli() {
		t.Fatalf("the last heartbeat stored %+v (%v), want its registration time %d", entry, err, last.UnixMilli())
	}

	clock.Set(last.Add(3 * contracts.SessionHeartbeat))
	requireRegistryState(t, c.a, s, "", http.StatusOK, session.Live, last.UnixMilli(), "after three heartbeats the session missed")
	clock.Set(last.Add(live - time.Millisecond))
	requireRegistryState(t, c.a, s, "", http.StatusOK, session.Live, last.UnixMilli(), "a moment before the live window ends")
	clock.Set(last.Add(live + time.Millisecond))
	requireRegistryState(t, c.a, s, "", http.StatusNotFound, session.Unresponsive, last.UnixMilli(), "past the live window")
	requireRegistryState(t, c.a, s, "?include=unresponsive", http.StatusOK, session.Unresponsive, last.UnixMilli(), "past the live window, asked for the unresponsive")
	clock.Set(last.Add(live + horizon + time.Millisecond))
	requireRegistryState(t, c.a, s, "?include=unresponsive", http.StatusNotFound, session.Gone, last.UnixMilli(), "past the gone horizon")
}

// roleExchange is one call of the role claim routes a row made and what it was answered.
type roleExchange struct {
	call   string
	status int
	retry  string
	body   map[string]any
}

// roleExchangeStep is how far a run of roleClaimExchanges moves its fake clock before each
// registration and each role claim call, so each moment an answer names is a moment of its own.
const roleExchangeStep = time.Second

// roleClaimExchanges registers a session holding a role on a listener of a server account of its
// own, sends it heartbeats - which take the unchanged path where the listener holds its machine's
// durable binding (owns), and the full path where it does not - and makes the role claim routes'
// calls between them: the claim of the role, its read, the holder's claim of it again, another
// session's soft claim of it, and its read once more. It answers each call and its answer.
//
// The listener's interest and role registry, its session registry, its known-session store and its
// routes all read one fake clock that stands at start and moves roleExchangeStep before each
// registration and each call. So two runs given the same start name the same moments, and a moment
// an answer reads from any other clock differs between them. The routes' bounds hold on a clock of
// their own, which reads the wall clock (holdRouteBounds): start lies ahead of the wall clock, so
// no bound armed from the fake's moment is in the past of the clock holding it.
func roleClaimExchanges(t *testing.T, owns bool, start time.Time) []roleExchange {
	t.Helper()
	const role = "role-answers-role"
	url := testnats.URL(t)
	clock := clocktest.New(start)
	c := &causeCase{url: url, a: newCauseRig(t, url, owns, causeRigConfig{
		storeOptions:   []store.OpenOption{store.WithClock(clock.Now), store.WithEpochClock(clock.Now)},
		sessionOptions: []session.SessionRegistryOption{session.WithSessionClock(clock.Now)},
		knownOptions:   []session.KnownSessionsOption{session.WithKnownSessionClock(clock.Now)},
	}), wire: watchCauseWire(t, url, "$JS.API.CONSUMER.INFO.>")}
	holdRouteBounds(c.a.deps)
	c.a.deps.clock = clocktest.WithNow(c.a.deps.clock, clock.Now)
	heartbeat := wantFullPath
	if owns {
		heartbeat = wantUnchangedPath
	}
	register := func(s *causeSession, what string, want causeWant) {
		t.Helper()
		clock.Advance(roleExchangeStep)
		c.register(t, s, what, want)
	}
	named := func(sessionID string) *causeSession {
		consumer, ok := bus.SessionConsumerName(sessionID)
		if !ok {
			t.Fatalf("session id %s names no consumer", sessionID)
		}
		s := &causeSession{id: sessionID, consumer: consumer, body: causeBody{
			"session_id":         sessionID,
			"self_subscribed":    true,
			"title":              "a session whose role claims are answered",
			"dir":                "/work/role-answers",
			"topics":             []string{"notifications.team.role-answers"},
			"client_instance_id": holdingProcess,
			"delivery":           map[string]any{"consumer": true, "epoch": "epoch-1"},
		}}
		return s
	}
	holder, other := named("ses_role_answers_holder"), named("ses_role_answers_other")
	register(holder, "the holder's first registration", wantFullPath)
	if owns {
		awaitPulled(t, c.a.consumers, []string{holder.id})
	}
	register(holder, "the holder's heartbeat before its claim", heartbeat)

	var exchanges []roleExchange
	call := func(what, method, path, body string, wantStatus int) {
		t.Helper()
		clock.Advance(roleExchangeStep)
		recorder := c.a.send(method, path, body, nil)
		exchange := roleExchange{call: what, status: recorder.Code, retry: recorder.Header().Get("Retry-After")}
		if err := json.Unmarshal(recorder.Body.Bytes(), &exchange.body); err != nil {
			t.Fatalf("decode the answer to %s: %v: %s", what, err, recorder.Body.String())
		}
		if recorder.Code != wantStatus || exchange.retry != "" {
			t.Errorf("%s answered %d with Retry-After %q, want %d with no Retry-After", what, recorder.Code, exchange.retry, wantStatus)
		}
		if method == http.MethodGet || wantStatus == http.StatusConflict {
			if exchange.body["holder"] != holder.id || exchange.body["role"] != role {
				t.Errorf("%s did not identify role %s and its holder %s: %v", what, role, holder.id, exchange.body)
			}
		}
		exchanges = append(exchanges, exchange)
	}
	claim := fmt.Sprintf(`{"session_id":%q,"role":%q,"client_instance_id":%q}`, holder.id, role, holdingProcess)
	call("the holder's claim of the role", http.MethodPost, "/v1/roles/set", claim, http.StatusOK)
	register(holder, "the holder's registration after its claim wrote its entry and moved its interest row", wantFullPath)
	for beat := range 2 {
		register(holder, fmt.Sprintf("the holder's heartbeat %d after its claim", beat+1), heartbeat)
	}
	call("the read of the role", http.MethodGet, "/v1/roles/"+role, "", http.StatusOK)
	call("the holder's claim of the role again", http.MethodPost, "/v1/roles/set", claim, http.StatusOK)
	register(holder, "the holder's registration after its claim again wrote its entry", wantFullPath)
	register(holder, "the holder's heartbeat after its claim again", heartbeat)
	register(other, "the other session's first registration", wantFullPath)
	call("the other session's soft claim of the role", http.MethodPost, "/v1/roles/set",
		fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":true,"client_instance_id":%q}`, other.id, role, secondProcess), http.StatusConflict)
	register(holder, "the holder's heartbeat after the other session's claim", heartbeat)
	call("the read of the role after the other session's claim", http.MethodGet, "/v1/roles/"+role, "", http.StatusOK)
	return exchanges
}

// TestARoleClaimAnswersTheSameAfterUnchangedHeartbeats makes the same role claim calls - the claim
// of a role by POST /v1/roles/set, its read by GET /v1/roles/<role>, the holder's claim of it
// again, another session's soft claim of it and the read after - around the heartbeats of the
// session that holds it, on two listeners of two server accounts: one whose heartbeats take the
// unchanged path, and one that holds no durable binding, whose registrations all take the full
// path. Both runs read fake clocks that start at the same moment and move the same steps. Each call
// is answered the same on both: the same status and Retry-After, the same fields, and the same value
// in each, the moments included.
// If this test fails because it is brittle, delete it.
func TestARoleClaimAnswersTheSameAfterUnchangedHeartbeats(t *testing.T) {
	t.Parallel()
	start := time.Now().Add(10 * time.Minute).Truncate(time.Millisecond)
	var unchanged, full []roleExchange
	t.Run("OnAListenerWhoseHeartbeatsTakeTheUnchangedPath", func(t *testing.T) { unchanged = roleClaimExchanges(t, true, start) })
	t.Run("OnAListenerWhoseRegistrationsAllTakeTheFullPath", func(t *testing.T) { full = roleClaimExchanges(t, false, start) })
	if len(unchanged) != len(full) {
		t.Fatalf("the two listeners answered %d and %d role claim calls, want the same calls answered on both", len(unchanged), len(full))
	}
	for i := range unchanged {
		u, f := unchanged[i], full[i]
		t.Logf("%s: answered %d %v after unchanged heartbeats, %d %v after full registrations", u.call, u.status, u.body, f.status, f.body)
		if u.status != f.status || u.retry != f.retry {
			t.Errorf("%s was answered %d (Retry-After %q) after unchanged heartbeats and %d (Retry-After %q) after full registrations, want the same",
				u.call, u.status, u.retry, f.status, f.retry)
		}
		if !maps.EqualFunc(u.body, f.body, func(a, b any) bool { return true }) {
			t.Errorf("%s was answered with the fields %v after unchanged heartbeats and %v after full registrations, want the same fields", u.call, u.body, f.body)
		}
		if !reflect.DeepEqual(u.body, f.body) {
			t.Errorf("%s was answered %v after unchanged heartbeats and %v after full registrations, want the same answer", u.call, u.body, f.body)
		}
	}
}
