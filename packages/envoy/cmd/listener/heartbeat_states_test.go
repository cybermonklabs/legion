//go:build testhooks

package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
)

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

type roleExchange struct {
	call   string
	status int
	retry  string
	body   map[string]any
}

const roleExchangeStep = time.Second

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

// TestAHolderWhoseInterestRecordIsDamagedKeepsItsRole: a listener starts beside the interest record of a
// role's holder, which the server cannot read. It refuses each registration of the holder with 503, for
// longer than it takes a silent session to count as gone. The holder's session entry is renewed all the same,
// so no other session gets the role. A registration by another caller renews nothing. Nor does one that is
// refused because another writer stores the session's healthy interest record under it, or because the bucket
// of the interest records is gone.
func TestAHolderWhoseInterestRecordIsDamagedKeepsItsRole(t *testing.T) {
	t.Parallel()
	for _, private := range []bool{true, false} {
		t.Run(fmt.Sprintf("a listener with a list of private projects: %t", private), func(t *testing.T) {
			t.Parallel()
			const role = "damaged-interest-role"
			url, moment := testnats.URL(t), clocktest.New(time.Now().Add(10*time.Minute).Truncate(time.Millisecond))
			server, interests := testnats.Start(t)
			listen := func() *causeRig {
				rig := newCauseRig(t, url, false, causeRigConfig{
					interestURL:    interests,
					storeOptions:   []store.OpenOption{store.WithClock(moment.Now), store.WithEpochClock(moment.Now)},
					sessionOptions: []session.SessionRegistryOption{session.WithSessionClock(moment.Now)},
					knownOptions:   []session.KnownSessionsOption{session.WithKnownSessionClock(moment.Now)},
				})
				holdRouteBounds(rig.deps)
				rig.deps.clock = clocktest.WithNow(rig.deps.clock, moment.Now)
				if private {
					rig.deps.privateProjects = newPrivateProjects(rig.harness.client.Connection, rig.harness.config.logger)
					rig.deps.privateProjects.refresh(t.Context())
				}
				return rig
			}
			withKey := func(sessionID, key string) *ciphertoken.Caller {
				return &ciphertoken.Caller{Session: sessionID, Person: key + "@example.com", KeyThumbprint: key,
					ProjectScope: ciphertoken.ProjectScopePerson, Projects: []string{"INFRA"}}
			}
			register := func(rig *causeRig, s *causeSession) *httptest.ResponseRecorder {
				return rig.send(http.MethodPost, "/v1/interests/subscribe", s.encoded(t, s.body), s.caller)
			}
			claim := func(rig *causeRig, s *causeSession) *httptest.ResponseRecorder {
				return rig.send(http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":true}`, s.id, role), s.caller)
			}
			holder, other := newCauseSession(t, "damaged_holder", "notifications.team.damaged"), newCauseSession(t, "damaged_other", "notifications.team.damaged")
			holder.caller, other.caller = withKey(holder.id, "holder"), withKey(other.id, "other")
			first := listen()
			requireStatus(t, register(first, holder), http.StatusOK, "the holder's registration")
			requireStatus(t, claim(first, holder), http.StatusOK, "the holder's claim")

			bucket := func() (natsgo.JetStreamContext, natsgo.KeyValue) {
				js, err := testnats.Connect(t, server.URL()).JetStream(testnats.MaxWait(t))
				if err != nil {
					t.Fatalf("jetstream: %v", err)
				}
				rows, err := js.KeyValue(bus.InterestBucket)
				if err != nil {
					t.Fatalf("open the interest bucket: %v", err)
				}
				return js, rows
			}
			_, rows := bucket()
			row, err := rows.Get(holder.id)
			if err != nil {
				t.Fatalf("read the holder's interest record: %v", err)
			}
			server.FlipStored(t, "KV_"+bus.InterestBucket, row.Value())
			rig := listen()
			for gone := moment.Now().Add(contracts.SessionLiveWindow + session.GoneHorizon); moment.Now().Before(gone); {
				moment.Advance(3 * contracts.SessionHeartbeat)
				requireStatus(t, register(rig, holder), http.StatusServiceUnavailable, "the holder's registration beside its damaged interest record")
			}
			requireStatus(t, register(rig, other), http.StatusOK, "the other session's registration")
			if answer := claim(rig, other); answer.Code != http.StatusConflict {
				t.Errorf("the other session's claim of the role is answered %d %s, want %d: the holder registers all the time", answer.Code, answer.Body.String(), http.StatusConflict)
			}
			if held, err := rig.deps.registry.RoleClaim(testwait.Context(t), role); err != nil || held.HolderSessionID != holder.id {
				t.Errorf("the role is held by %q (%v), want %s", held.HolderSessionID, err, holder.id)
			}

			renewed := func() (times [2]int64) {
				for i, s := range []*causeSession{holder, other} {
					entry, found, err := rig.deps.sessions.StoredByWriter(testwait.Context(t), s.id)
					if err != nil || !found {
						t.Fatalf("read the session entry of %s: found %t, %v", s.id, found, err)
					}
					times[i] = entry.UpdatedAt
				}
				return times
			}
			before := renewed()
			moment.Advance(contracts.SessionHeartbeat)
			stranger := *holder
			stranger.caller = withKey(holder.id, "stranger")
			requireStatus(t, register(rig, &stranger), http.StatusForbidden, "a registration of the holder's session by another caller")
			passes := 0
			rig.deps.consumers.beforeRegister = func() {
				passes++
				if _, err := rig.harness.registry.Upsert(store.Interest{SessionID: other.id, MachineID: "test-machine"}, []string{fmt.Sprintf("notifications.team.outrun-%d", passes)}); err != nil {
					t.Errorf("store the other session's interest record under its registration: %v", err)
				}
			}
			requireStatus(t, register(rig, other), http.StatusServiceUnavailable, "the other session's registration while another writer stores its interest record")
			rig.deps.consumers.beforeRegister = nil
			js, _ := bucket()
			if err := js.DeleteKeyValue(bus.InterestBucket); err != nil {
				t.Fatalf("delete the interest bucket: %v", err)
			}
			requireStatus(t, register(rig, holder), http.StatusServiceUnavailable, "the holder's registration without the interest bucket")
			if after := renewed(); after != before {
				t.Errorf("registrations refused for other causes moved the times of the session entries of the holder and the other session from %v to %v", before, after)
			}
		})
	}
}
