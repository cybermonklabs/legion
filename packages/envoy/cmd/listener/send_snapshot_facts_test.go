package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type snapshotReadGate struct {
	at      time.Time
	armed   atomic.Bool
	reads   atomic.Int32
	held    chan struct{}
	release chan struct{}
	once    sync.Once
}

func (g *snapshotReadGate) now() time.Time {
	if g.armed.Load() && g.reads.Add(1) == 2 {
		close(g.held)
		<-g.release
	}
	return g.at
}

func (g *snapshotReadGate) unblock() { g.once.Do(func() { close(g.release) }) }

func putSnapshotRecord(t *testing.T, rig *privateRig, record session.KnownSession) {
	t.Helper()
	kv, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kv.Put(record.SessionID, encoded); err != nil {
		t.Fatalf("write the record: %v", err)
	}
	testwait.Eventually(t, "the known-session copy to receive the snapshot", func() bool {
		got, found := rig.deps.known.Get(record.SessionID)
		return found && got.Title == record.Title && got.LastSeen == record.LastSeen &&
			got.ScopeRecorded() && slices.Equal(got.ScopeProjects(), record.ScopeProjects())
	})
}

func putSnapshotEntry(t *testing.T, rig *privateRig, target string, entry session.SessionEntry) {
	t.Helper()
	encoded, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	kv, err := rig.harness.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	if _, err := kv.Put(target, encoded); err != nil {
		t.Fatalf("write the entry of %s: %v", target, err)
	}
	testwait.Eventually(t, "the session copy to hold the entry of "+target, func() bool {
		held, _ := rig.deps.sessions.Lookup(target)
		return held.Title == entry.Title && held.MachineID == entry.MachineID && held.UpdatedAt == entry.UpdatedAt
	})
}

func legacySnapshotEntry(heartbeat int64, projects []string) session.SessionEntry {
	legacy := session.SessionEntry{SelfSubscribed: true, Title: "legacy registration", UpdatedAt: heartbeat, Projects: projects}
	if projects != nil {
		legacy.BrokerToken, legacy.CredentialAt = true, heartbeat
	}
	return legacy
}

func newSnapshotRig(t *testing.T, namesPRIV bool) (*privateRig, string) {
	t.Helper()
	rig := newPrivateRig(t)
	token := rig.namedToken(privIntruder, "INFRA")
	if namesPRIV {
		token = rig.personToken(privIntruder, "INFRA", "PRIV")
	}
	requireStatus(t, rig.subscribe(t, token, privIntruder), http.StatusOK, "the sender's registration")
	rig.makePrivate(t, "PRIV")
	return rig, token
}

func publicSnapshot(target string, lastSeen int64) session.KnownSession {
	return session.KnownSession{
		SessionID: target, Title: "public snapshot", Capabilities: []string{"btw"},
		Topics: []string{"notifications.team.snapshot"}, LastSeen: lastSeen,
		Principal: "named:PUB:owner@example.com", PrincipalRecorded: true,
		Scope: session.NewKnownScope("named:PUB:owner@example.com", session.TokenProjects{Named: []string{"PUB"}}),
	}
}

func holdSnapshotProbe(t *testing.T, rig *privateRig) (probing <-chan struct{}, release func()) {
	t.Helper()
	return holdSnapshotProbeFor(t, rig, rig.harness.client.RequestCore)
}

func holdSnapshotProbeFor(t *testing.T, rig *privateRig, probe func(ctx context.Context, subject, reply string, header natsgo.Header) (*natsgo.Msg, error)) (probing <-chan struct{}, release func()) {
	t.Helper()
	held, answer := make(chan struct{}), make(chan struct{})
	probed, release := sync.OnceFunc(func() { close(held) }), sync.OnceFunc(func() { close(answer) })
	t.Cleanup(release)
	rig.deps.probeRequest = func(ctx context.Context, subject, reply string, header natsgo.Header) (*natsgo.Msg, error) {
		probed()
		select {
		case <-answer:
		case <-ctx.Done():
		}
		return probe(ctx, subject, reply, header)
	}
	return held, release
}

func stopUnderPRIV(t *testing.T, rig *privateRig, target string) session.KnownSession {
	t.Helper()
	return stopUnderPRIVWith(t, rig, rig.namedToken(target, "PRIV"), target)
}

// stopUnderPRIVWith registers target under PRIV, stops it cleanly and answers its known-session
// record once the stop recorded the scope [PRIV] there and the registry answers the record's
// last_seen: the one time a lapsed session is reported by.
func stopUnderPRIVWith(t *testing.T, rig *privateRig, privToken, target string) session.KnownSession {
	t.Helper()
	requireStatus(t, rig.subscribe(t, privToken, target), http.StatusOK, "the registration of "+target+" under PRIV")
	entry, err := rig.deps.sessions.Get(target)
	if err != nil {
		t.Fatalf("read the registration of %s under PRIV: %v", target, err)
	}
	requireStatus(t, rig.call(t, http.MethodDelete, privToken, "/v1/sessions/"+target, ""), http.StatusOK, "the clean stop of "+target)
	var record session.KnownSession
	testwait.Until(t, "the known-session copy to hold the scope the clean stop recorded and the registry to answer its last_seen", func() (string, bool) {
		var found bool
		record, found = rig.deps.known.Get(target)
		seen := rig.deps.sessions.LastSeenEntry(context.Background(), rig.deps.known, target).UpdatedAt
		return fmt.Sprintf("record found %t, scope %v, last_seen %d, registration %d, registry answers %d", found, record.ScopeProjects(), record.LastSeen, entry.UpdatedAt, seen),
			found && slices.Equal(record.ScopeProjects(), []string{"PRIV"}) && seen == record.LastSeen
	})
	return record
}

func TestRecordViewsAuthorizeTheSnapshotTheyExpose(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"list", "registry", "send"} {
		t.Run(route, func(t *testing.T) {
			t.Parallel()
			rows := []string{"private_to_public", "private_unchanged_control", "public_unchanged_control"}
			if route == "registry" {
				rows = append(rows, "public_to_private", "absent_to_private")
			}
			for _, order := range rows {
				t.Run(order, func(t *testing.T) {
					t.Parallel()
					const target = "ses_record_snapshot"
					rig, token := newSnapshotRig(t, false)
					startSessionStandIn(t, rig.url, target, answerDone)
					gate := &snapshotReadGate{at: time.Now(), held: make(chan struct{}), release: make(chan struct{})}
					t.Cleanup(gate.unblock)
					rig.deps.known = openKnownSessionsOn(t, rig.harness.client.Connection(), gate.now,
						session.WithKnownSessionTimers(clocktest.New(gate.at)),
						session.WithKnownSessionTouches(session.KnownSessionTouches{Ready: func(ctx context.Context) error {
							<-ctx.Done()
							return ctx.Err()
						}}))
					rig.rebuildRoutes()
					private := session.KnownSession{
						SessionID: target, Title: "private snapshot", Capabilities: []string{"aside"},
						Topics: []string{"notifications.team.snapshot"}, LastSeen: gate.at.UnixMilli(),
						Principal: "named:PRIV:owner@example.com", PrincipalRecorded: true,
						Scope: session.NewKnownScope("named:PRIV:owner@example.com", session.TokenProjects{Named: []string{"PRIV"}}),
					}
					public := publicSnapshot(target, gate.at.Add(time.Minute).UnixMilli())
					initial, replacement := &private, (*session.KnownSession)(nil)
					switch order {
					case "private_to_public":
						replacement = &public
					case "public_to_private":
						initial, replacement = &public, &private
					case "absent_to_private":
						initial, replacement = nil, &private
					case "public_unchanged_control":
						initial = &public
					}
					if initial != nil {
						putSnapshotRecord(t, rig, *initial)
					}
					method, path, body := http.MethodGet, "/v1/sessions?include=unresponsive&ids="+target, ""
					switch route {
					case "registry":
						path = "/v1/registry/" + target + "?include=unresponsive"
					case "send":
						method, path = http.MethodPost, sendRoute
						body = fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"check this snapshot"}`, target, privIntruder)
					}
					request := brokerTokenRequest(t, rig.caller, method, path, token, body)
					gate.armed.Store(true)
					answers := serveInBackground(rig.handler, request)
					var answer *httptest.ResponseRecorder
					select {
					case <-gate.held:
						if replacement != nil {
							putSnapshotRecord(t, rig, *replacement)
						}
						gate.unblock()
						answer = testwait.Receive(t, "the snapshot route to answer", answers)
					case answer = <-answers:
					case <-testwait.Context(t).Done():
						t.Fatal("the route neither answered nor reached the second record read")
					}
					if route == "list" {
						listed := listed(t, answer)
						info, shown := listed[target]
						if order == "private_unchanged_control" && shown {
							t.Fatalf("the unchanged private snapshot was listed: %+v", info)
						}
						if order == "public_unchanged_control" && !shown {
							t.Fatal("the unchanged public snapshot was omitted")
						}
						if shown && (info.Title != "public snapshot" || !slices.Equal(info.Capabilities, []string{"btw"}) || info.LastSeen != public.LastSeen || !info.FromRecord || info.State != session.Unresponsive) {
							t.Fatalf("the list exposed a snapshot the caller cannot read: %+v", info)
						}
						return
					}
					if answer.Code == http.StatusNotFound {
						var refusal listenerwire.NoLiveSessionRefusal
						if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil {
							t.Fatal(err)
						}
						if refusal.LastSeen != 0 || refusal.State != session.Gone || order == "public_unchanged_control" {
							t.Fatalf("the refusal disclosed a hidden record or refused a public one: %s", answer.Body.String())
						}
						return
					}
					requireStatus(t, answer, http.StatusOK, method+" "+path)
					if order == "private_unchanged_control" {
						t.Fatalf("the unchanged private snapshot was exposed: %s", answer.Body.String())
					}
					if route == "send" {
						info := readSendAnswer(t, answer)
						if info.LastSeen != public.LastSeen || info.State != sessionStateConnected || info.RecipientState != string(session.Unresponsive) {
							t.Fatalf("the send used a snapshot the caller cannot read: %s", answer.Body.String())
						}
						return
					}
					var info listenerwire.StoppedSessionInfo
					if err := json.Unmarshal(answer.Body.Bytes(), &info); err != nil {
						t.Fatal(err)
					}
					if info.Title != "public snapshot" || !slices.Equal(info.Capabilities, []string{"btw"}) || info.LastSeen != public.LastSeen || !info.FromRecord || info.State != string(session.Unresponsive) {
						t.Fatalf("the registry exposed a snapshot the caller cannot read: %+v", info)
					}
				})
			}
		})
	}
}

func TestRecordViewsAnswerTheLastSeenOfTheSnapshotTheyAuthorized(t *testing.T) {
	t.Parallel()
	const target = "ses_snapshot_last_seen"
	send := fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"when was this session last seen?"}`, target, privIntruder)
	for _, view := range []struct{ name, method, path, body, state string }{
		{name: "list", method: http.MethodGet, path: "/v1/sessions?include=unresponsive&ids=" + target, state: string(session.Unresponsive)},
		{name: "registry_unresponsive", method: http.MethodGet, path: "/v1/registry/" + target + "?include=unresponsive", state: string(session.Unresponsive)},
		{name: "registry_stopped", method: http.MethodGet, path: "/v1/registry/" + target + "?include=stopped", state: sessionStateStopped},
		{name: "send_unresponsive", method: http.MethodPost, path: sendRoute, body: send, state: sessionStateConnected},
		{name: "send_stopped", method: http.MethodPost, path: sendRoute, body: send, state: sessionStateStopped},
	} {
		for _, interleaved := range []bool{true, false} {
			order := "private_registration_stops_while_probed"
			if !interleaved {
				order = "unchanged_control"
			}
			t.Run(view.name+"/"+order, func(t *testing.T) {
				t.Parallel()
				rig, token := newSnapshotRig(t, false)
				if view.state != sessionStateStopped {
					startSessionStandIn(t, rig.url, target, answerDone)
				}
				probing, release := holdSnapshotProbe(t, rig)
				public := publicSnapshot(target, rig.harness.sessionClock.Now().Add(-10*time.Minute).UnixMilli())
				putSnapshotRecord(t, rig, public)
				answers := serveInBackground(rig.handler, brokerTokenRequest(t, rig.caller, view.method, view.path, token, view.body))
				testwait.Receive(t, "the route to probe "+target+" once it authorized the public record", probing)
				if interleaved {
					if stopped := stopUnderPRIV(t, rig, target); stopped.LastSeen <= public.LastSeen {
						t.Fatalf("the stop under PRIV left last_seen %d on the known record, want it later than the public record's last_seen %d", stopped.LastSeen, public.LastSeen)
					}
				}
				release()
				got := testwait.Receive(t, "the route to answer once its probe did", answers)
				var lastSeen int64
				var state string
				switch view.method {
				case http.MethodPost:
					requireStatus(t, got, http.StatusOK, "the send to "+target)
					sent := readSendAnswer(t, got)
					lastSeen, state = sent.LastSeen, sent.State
				default:
					if view.name == "list" {
						info, shown := listed(t, got)[target]
						if shown == interleaved {
							t.Fatalf("GET %s shows %s %t, want %t, where a registration under PRIV that stopped meanwhile hides it: %s", view.path, target, shown, !interleaved, got.Body.String())
						}
						if interleaved {
							return
						}
						lastSeen, state = info.LastSeen, string(info.State)
						break
					}
					requireStatus(t, got, http.StatusOK, "GET "+view.path)
					var info listenerwire.StoppedSessionInfo
					if err := json.Unmarshal(got.Body.Bytes(), &info); err != nil {
						t.Fatal(err)
					}
					lastSeen, state = info.LastSeen, info.State
				}
				if state != view.state || lastSeen != public.LastSeen {
					t.Errorf("%s %s answered state %q, last_seen %d; want state %q and the authorized public record's last_seen %d (private registration's heartbeat: %d): %s",
						view.method, view.path, state, lastSeen, view.state, public.LastSeen, rig.deps.sessions.LastSeenEntry(context.Background(), rig.deps.known, target).UpdatedAt, got.Body.String())
				}
			})
		}
	}
}

func TestANotFoundAnswerShowsARememberedHeartbeatOnlyWhereThePrivateRuleShowsItsRegistration(t *testing.T) {
	t.Parallel()
	const target = "ses_snapshot_heartbeat"
	for _, view := range []struct {
		name, query string
		probed      bool
	}{
		{name: "registration_view", query: "?view=registration"},
		{name: "unresponsive_after_silent_probe", query: "?include=unresponsive", probed: true},
	} {
		for _, namesPRIV := range []bool{false, true} {
			reader := "token_without_PRIV"
			if namesPRIV {
				reader = "control_token_names_PRIV"
			}
			t.Run(view.name+"/"+reader, func(t *testing.T) {
				t.Parallel()
				rig, token := newSnapshotRig(t, namesPRIV)
				path := "/v1/registry/" + target + view.query
				var stopped session.KnownSession
				var got *httptest.ResponseRecorder
				if view.probed {
					probing, release := holdSnapshotProbe(t, rig)
					putSnapshotRecord(t, rig, publicSnapshot(target, rig.harness.sessionClock.Now().Add(-10*time.Minute).UnixMilli()))
					answers := serveInBackground(rig.handler, brokerTokenRequest(t, rig.caller, http.MethodGet, path, token, ""))
					testwait.Receive(t, "the route to probe "+target+" once it authorized the public record", probing)
					stopped = stopUnderPRIV(t, rig, target)
					release()
					got = testwait.Receive(t, "the route to answer once its probe did", answers)
				} else {
					stopped = stopUnderPRIV(t, rig, target)
					got = rig.call(t, http.MethodGet, token, path, "")
				}
				requireStatus(t, got, http.StatusNotFound, "GET "+path)
				var refusal listenerwire.NoLiveSessionRefusal
				if err := json.Unmarshal(got.Body.Bytes(), &refusal); err != nil {
					t.Fatal(err)
				}
				want := int64(0)
				if namesPRIV {
					want = stopped.LastSeen
				}
				if refusal.State != session.Gone || refusal.LastSeen != want {
					t.Errorf("GET %s answered state %q, last_seen %d; want state %q and last_seen %d (the last_seen the stop under PRIV left on the known record: %d): %s",
						path, refusal.State, refusal.LastSeen, session.Gone, want, stopped.LastSeen, got.Body.String())
				}
			})
		}
	}
}

func TestARecordBuiltAnswerShowsALegacyEntrysHeartbeatOnlyWhereThePrivateRuleShowsIt(t *testing.T) {
	t.Parallel()
	const target = "ses_snapshot_legacy_entry"
	for _, view := range []struct{ name, path string }{
		{"list", "/v1/sessions?include=unresponsive&ids=" + target},
		{"registry", "/v1/registry/" + target + "?include=unresponsive"},
	} {
		for _, scope := range []struct {
			name     string
			projects []string
		}{
			{"private_legacy_entry", []string{"PRIV"}},
			{"unknown_scope_legacy_entry", nil},
		} {
			for _, namesPRIV := range []bool{false, true} {
				reader := "token_without_PRIV"
				if namesPRIV {
					reader = "control_token_names_PRIV"
				}
				t.Run(view.name+"/"+scope.name+"/"+reader, func(t *testing.T) {
					t.Parallel()
					rig, token := newSnapshotRig(t, namesPRIV)
					startSessionStandIn(t, rig.url, target, answerDone)
					heartbeat := rig.harness.sessionClock.Now().UnixMilli()
					putSnapshotEntry(t, rig, target, legacySnapshotEntry(heartbeat, scope.projects))
					rig.harness.sessionClock.Advance(session.GoneHorizon + time.Minute)
					if entry, state := rig.deps.sessions.Lookup(target); state != session.Gone || entry.UpdatedAt != heartbeat || entry.MachineID != "" {
						t.Fatalf("the session copy answers %s with %+v for %s, want the legacy entry, past the gone horizon and still held", state, entry, target)
					}
					putSnapshotRecord(t, rig, publicSnapshot(target, heartbeat-(5*time.Minute).Milliseconds()))
					got := rig.call(t, http.MethodGet, token, view.path, "")
					shown, lastSeen := false, int64(0)
					if view.name == "list" {
						var info listenerwire.SessionInfo
						info, shown = listed(t, got)[target]
						lastSeen = info.LastSeen
					} else if got.Code != http.StatusNotFound {
						requireStatus(t, got, http.StatusOK, "GET "+view.path)
						var info listenerwire.StoppedSessionInfo
						if err := json.Unmarshal(got.Body.Bytes(), &info); err != nil {
							t.Fatal(err)
						}
						shown, lastSeen = true, info.LastSeen
					}
					if shown != namesPRIV || (shown && lastSeen != heartbeat) {
						t.Errorf("GET %s shown %t with last_seen %d; want shown %t with the legacy entry's heartbeat %d: %s",
							view.path, shown, lastSeen, namesPRIV, heartbeat, got.Body.String())
					}
				})
			}
		}
	}
}

func TestAReapedEntrysHeartbeatReachesAKnownRecordOnlyWhereTheRecordsScopeCoversIt(t *testing.T) {
	t.Parallel()
	const target = "ses_snapshot_reaped_entry"
	for _, view := range []struct{ name, path string }{
		{"list", "/v1/sessions?include=unresponsive&ids=" + target},
		{"registry", "/v1/registry/" + target + "?include=unresponsive"},
		{"registry_not_found", "/v1/registry/" + target},
	} {
		for _, scope := range []struct {
			name     string
			projects []string
			covered  bool
		}{
			{"private_legacy_entry", []string{"PRIV"}, false},
			{"unknown_scope_legacy_entry", nil, false},
			{"control_public_entry", []string{"PUB"}, true},
		} {
			for _, namesPRIV := range []bool{false, true} {
				reader := "token_without_PRIV"
				if namesPRIV {
					reader = "token_names_PRIV"
				}
				t.Run(view.name+"/"+scope.name+"/"+reader, func(t *testing.T) {
					t.Parallel()
					rig, token := newSnapshotRig(t, namesPRIV)
					startSessionStandIn(t, rig.url, target, answerDone)
					heartbeat := rig.harness.sessionClock.Now().UnixMilli()
					public := publicSnapshot(target, heartbeat-(5*time.Minute).Milliseconds())
					putSnapshotRecord(t, rig, public)
					putSnapshotEntry(t, rig, target, legacySnapshotEntry(heartbeat, scope.projects))
					rig.harness.sessionClock.Advance(session.GoneHorizon + time.Minute)
					rig.harness.sessions.ReapSessions(testwait.Context(t), session.SessionReaper{
						Known:          rig.deps.known,
						KnownWrites:    rig.deps.checkCounters.KnownSessionReapWrites,
						DeleteConsumer: func(context.Context, string) {},
					})
					if entry, _ := rig.deps.sessions.Lookup(target); entry.UpdatedAt != 0 {
						t.Fatalf("the reaper left the entry of %s: %+v", target, entry)
					}
					got := rig.call(t, http.MethodGet, token, view.path, "")
					var lastSeen int64
					want := public.LastSeen
					if scope.covered {
						want = heartbeat
					}
					switch view.name {
					case "list":
						info, shown := listed(t, got)[target]
						if !shown {
							t.Fatalf("GET %s omitted %s, whose public record it authorizes and whose plugin answers: %s", view.path, target, got.Body.String())
						}
						lastSeen = info.LastSeen
					case "registry":
						requireStatus(t, got, http.StatusOK, "GET "+view.path)
						var info listenerwire.StoppedSessionInfo
						if err := json.Unmarshal(got.Body.Bytes(), &info); err != nil {
							t.Fatal(err)
						}
						lastSeen = info.LastSeen
					default:
						requireStatus(t, got, http.StatusNotFound, "GET "+view.path)
						var refusal listenerwire.NoLiveSessionRefusal
						if err := json.Unmarshal(got.Body.Bytes(), &refusal); err != nil {
							t.Fatal(err)
						}
						lastSeen = refusal.LastSeen
					}
					if lastSeen != want {
						t.Errorf("GET %s answered last_seen %d; want %d (the reaped entry's heartbeat %d, the public record's last_seen %d): %s",
							view.path, lastSeen, want, heartbeat, public.LastSeen, got.Body.String())
					}
				})
			}
		}
	}
}

func TestAMachineEntryWithNoRegistrationTimeHidesItsSessionLikeAnyEntry(t *testing.T) {
	t.Parallel()
	const target = "ses_snapshot_machine_entry"
	send := fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"is this session there?"}`, target, privIntruder)
	for _, view := range []struct{ name, method, path, body string }{
		{"list", http.MethodGet, "/v1/sessions?include=unresponsive&ids=" + target, ""},
		{"registry", http.MethodGet, "/v1/registry/" + target + "?include=unresponsive", ""},
		{"send", http.MethodPost, sendRoute, send},
	} {
		for _, present := range []bool{true, false} {
			row := "private_machine_entry_without_time"
			if !present {
				row = "control_absent_entry"
			}
			t.Run(view.name+"/"+row, func(t *testing.T) {
				t.Parallel()
				rig, token := newSnapshotRig(t, false)
				startSessionStandIn(t, rig.url, target, answerDone)
				putSnapshotRecord(t, rig, publicSnapshot(target, rig.harness.sessionClock.Now().Add(-10*time.Minute).UnixMilli()))
				if present {
					putSnapshotEntry(t, rig, target, session.SessionEntry{
						MachineID: "other-machine", Title: "machine entry without a registration time", SelfSubscribed: true,
						Projects: []string{"PRIV"}, BrokerToken: true,
					})
				}
				got := rig.call(t, view.method, token, view.path, view.body)
				var shown bool
				if view.name == "list" {
					_, shown = listed(t, got)[target]
				} else if shown = got.Code == http.StatusOK; !shown {
					requireStatus(t, got, http.StatusNotFound, view.method+" "+view.path)
				}
				if shown == present {
					t.Errorf("%s %s answered %d, shown %t; want shown %t: %s", view.method, view.path, got.Code, shown, !present, got.Body.String())
				}
			})
		}
	}
}

func TestAnInterestChangeWritesOntoAKnownRecordOnlyARegistrationItsScopeCovers(t *testing.T) {
	t.Parallel()
	const target = "ses_snapshot_interest_change"
	const kept, dropped = "notifications.team.interest-kept", "notifications.team.interest-dropped"
	for _, view := range []struct{ name, path string }{
		{"list", "/v1/sessions?include=unresponsive&ids=" + target},
		{"registry", "/v1/registry/" + target + "?include=unresponsive"},
	} {
		for _, registration := range []struct {
			name, project string
			covered       bool
		}{
			{"private_registration", "PRIV", false},
			{"control_public_registration", "PUB", true},
		} {
			t.Run(view.name+"/"+registration.name, func(t *testing.T) {
				t.Parallel()
				rig, token := newSnapshotRig(t, false)
				startSessionStandIn(t, rig.url, target, answerDone)
				registered := rig.namedToken(target, registration.project)
				title := "registration under " + registration.project
				subscribe := fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"title":%q,"capabilities":["steer"],"topics":[%q,%q],"delivery":{"consumer":true,"epoch":"epoch-1"}}`, target, title, kept, dropped)
				requireStatus(t, rig.call(t, http.MethodPost, registered, "/v1/interests/subscribe", subscribe), http.StatusOK, "the registration of "+target+" under "+registration.project)
				public := publicSnapshot(target, rig.harness.sessionClock.Now().Add(-20*time.Minute).UnixMilli())
				public.Topics = []string{kept, dropped}
				putSnapshotRecord(t, rig, public)
				unsubscribe := fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, target, dropped)
				requireStatus(t, rig.call(t, http.MethodPost, registered, "/v1/interests/unsubscribe", unsubscribe), http.StatusOK, "the interest change of "+target)
				changed, found := rig.deps.known.Get(target)
				if !found {
					t.Fatalf("the known-session copy lost the record of %s at its interest change", target)
				}
				kv, err := rig.harness.client.JS().KeyValue(bus.SessionBucket)
				if err != nil {
					t.Fatalf("open the session bucket: %v", err)
				}
				if err := kv.Delete(target); err != nil {
					t.Fatalf("delete the entry of %s: %v", target, err)
				}
				testwait.Eventually(t, "the session copy to drop the entry of "+target, func() bool {
					entry, _ := rig.deps.sessions.Lookup(target)
					return entry.UpdatedAt == 0
				})
				got := rig.call(t, http.MethodGet, token, view.path, "")
				var shown listenerwire.StoppedSessionInfo
				if view.name == "list" {
					info, present := listed(t, got)[target]
					if !present {
						t.Fatalf("GET %s omitted %s, whose public record it authorizes and whose plugin answers: %s", view.path, target, got.Body.String())
					}
					shown = listenerwire.StoppedSessionInfo{Title: info.Title, Capabilities: info.Capabilities, Topics: info.Topics, LastSeen: info.LastSeen}
				} else {
					requireStatus(t, got, http.StatusOK, "GET "+view.path)
					if err := json.Unmarshal(got.Body.Bytes(), &shown); err != nil {
						t.Fatal(err)
					}
				}
				if !registration.covered {
					if shown.Title != public.Title || !slices.Equal(shown.Capabilities, public.Capabilities) || !slices.Equal(shown.Topics, []string{kept}) || shown.LastSeen != public.LastSeen {
						t.Errorf("GET %s answered title %q, capabilities %v, topics %v, last_seen %d; want the public record's %q, %v, [%s] without the unsubscribed %s, and %d, nothing of the registration under PRIV: %s",
							view.path, shown.Title, shown.Capabilities, shown.Topics, shown.LastSeen, public.Title, public.Capabilities, kept, dropped, public.LastSeen, got.Body.String())
					}
					return
				}
				if changed.LastSeen <= public.LastSeen {
					t.Fatalf("the interest change of a registration under PUB left the record's last_seen at %d; want it moved past %d", changed.LastSeen, public.LastSeen)
				}
				if shown.Title != public.Title || !slices.Equal(shown.Capabilities, public.Capabilities) || !slices.Contains(shown.Topics, kept) || slices.Contains(shown.Topics, dropped) || shown.LastSeen != changed.LastSeen {
					t.Errorf("GET %s answered title %q, capabilities %v, topics %v, last_seen %d; want the record's own %q, %v, topics with %s and without %s, and the interest change's %d: %s",
						view.path, shown.Title, shown.Capabilities, shown.Topics, shown.LastSeen, public.Title, public.Capabilities, kept, dropped, changed.LastSeen, got.Body.String())
				}
			})
		}
	}
}

// A session's own unsubscribe, through the HTTP route or Dispatch's unfollow endpoint, judges its
// known record's last_seen by the registration that the session bucket's leader holds, not by this
// pod's copy, in both directions of the copy's lag: a copy that has not seen the session's latest
// heartbeat would take the session for one that stopped and leave last_seen where it was, and a copy
// that has not seen the session's stop would take it for one that runs and move last_seen to now.
func TestASessionsOwnUnsubscribeJudgesItsRecordByTheLeadersRegistrationWhileThePodsCopyLags(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		stopped, viaDispatch bool
	}{{false, false}, {true, false}, {false, true}, {true, true}} {
		stopped := row.stopped
		name := "the_leader_holds_a_newer_heartbeat"
		if stopped {
			name = "the_leader_holds_no_registration"
		}
		if row.viaDispatch {
			name += "/through_Dispatchs_unfollow"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const target = "ses_snapshot_unsubscribe_behind"
			const kept, dropped = "notifications.team.behind-kept", "notifications.team.behind-dropped"
			rig, _ := newSnapshotRig(t, false)
			if !stopped {
				// The known-session store reads the wall clock and the session registry the rig's session
				// clock: the registration is written a live window and a minute ago by the latter, so this
				// pod's copy of it is no live registration by the store's clock, while the heartbeat that
				// the leader gets below is one.
				rig.harness.sessionClock.Set(time.Now().Add(-session.LiveWindow - time.Minute))
			}
			startSessionStandIn(t, rig.url, target, answerDone)
			registered := rig.namedToken(target, "PUB")
			subscribe := fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"title":"registration under PUB","capabilities":["steer"],"topics":[%q,%q],"delivery":{"consumer":true,"epoch":"epoch-1"}}`, target, kept, dropped)
			requireStatus(t, rig.call(t, http.MethodPost, registered, "/v1/interests/subscribe", subscribe), http.StatusOK, "the registration of "+target)
			kv, err := rig.harness.client.JS().KeyValue(bus.SessionBucket)
			if err != nil {
				t.Fatalf("open the session bucket: %v", err)
			}
			rig.deps.sessions.StopWatch()
			leave := func() {
				t.Helper()
				if row.viaDispatch {
					request := listenerwire.InterestsUnfollowRequest{RequestID: "unfollow-behind", SessionID: target, Topics: []string{dropped},
						Asker: listenerwire.UnfollowAsker{Kind: listenerwire.UnfollowAskerSession, SessionID: target}}
					if _, _, err := unfollow(t.Context(), rig.deps, logging.New("test"), request); err != nil {
						t.Fatalf("Dispatch's unfollow of %s for the session: %v", dropped, err)
					}
					return
				}
				unsubscribe := fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, target, dropped)
				requireStatus(t, rig.call(t, http.MethodPost, registered, "/v1/interests/unsubscribe", unsubscribe), http.StatusOK, "the unsubscribe of "+target)
			}
			if stopped {
				if err := kv.Delete(target); err != nil {
					t.Fatalf("delete the registration of %s at the leader: %v", target, err)
				}
				copied, err := rig.deps.sessions.Get(target)
				if err != nil || time.Now().UnixMilli()-copied.UpdatedAt > session.LiveWindow.Milliseconds() {
					t.Fatalf("UNKNOWN: this pod's copy holds %+v (%v), no live registration, so the leader's absence is not under test", copied, err)
				}
				before, found := rig.deps.known.Get(target)
				if !found {
					t.Fatalf("UNKNOWN: the registration of %s left no known record", target)
				}
				testwait.Eventually(t, "the wall clock to pass the record's last_seen", func() bool { return time.Now().UnixMilli() > before.LastSeen })
				leave()
				after, _ := rig.deps.known.Get(target)
				if after.LastSeen != before.LastSeen || slices.Contains(after.Topics, dropped) {
					t.Errorf("the session's own unsubscribe left its record with last_seen %d and topics %v, want last_seen %d without %s: this pod judged its copy of a registration the leader holds none of", after.LastSeen, after.Topics, before.LastSeen, dropped)
				}
				return
			}
			stored, err := kv.Get(target)
			if err != nil {
				t.Fatalf("read the registration of %s: %v", target, err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(stored.Value(), &fields); err != nil {
				t.Fatal(err)
			}
			heartbeat := time.Now().UnixMilli()
			if fields["updated_at"], err = json.Marshal(heartbeat); err != nil {
				t.Fatal(err)
			}
			body, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := kv.Put(target, body); err != nil {
				t.Fatalf("write the heartbeat of %s at the leader: %v", target, err)
			}
			if copied, err := rig.deps.sessions.Get(target); err == nil && heartbeat-copied.UpdatedAt <= session.LiveWindow.Milliseconds() {
				t.Fatalf("UNKNOWN: this pod's copy holds a registration of %d, inside the live window of the heartbeat %d, so the leader's registration is not under test", copied.UpdatedAt, heartbeat)
			}
			before, found := rig.deps.known.Get(target)
			if !found || before.LastSeen >= heartbeat {
				t.Fatalf("UNKNOWN: the known record of %s names last_seen %d (found %t) before the unsubscribe, want one older than the heartbeat %d", target, before.LastSeen, found, heartbeat)
			}
			leave()
			after, _ := rig.deps.known.Get(target)
			if after.LastSeen < heartbeat {
				t.Errorf("the session's own unsubscribe left its record's last_seen at %d, want it moved to the heartbeat's %d or later: this pod judged its lagging copy", after.LastSeen, heartbeat)
			}
		})
	}
}

//nolint:paralleltest // it changes listenerSendRequestBudget, which every listener in this package shares.
func TestTheListProbesWithinTheProbesOwnSecondUnderALongerRequestBudget(t *testing.T) {
	budget := listenerSendRequestBudget
	t.Cleanup(func() { listenerSendRequestBudget = budget })
	rig := keyedRig(t)
	const target = "ses_listed_within_the_probe"
	rig.register(t, target, deliveryModes(nil))
	rig.stop(t, target)
	fake := clocktest.New(time.Now())
	rig.deps.clock = fake
	armed := make(chan []time.Time, 1)
	rig.deps.probeRequest = func(context.Context, string, string, natsgo.Header) (*natsgo.Msg, error) {
		armed <- fake.Armed()
		return nil, bus.ErrNoReply
	}
	listenerSendRequestBudget = 2 * time.Hour
	if listed := rig.sessionsRoute(t, "?include=unresponsive&ids="+target); len(listed) != 0 {
		t.Errorf("the list of a session that nobody answers for holds %v, want no row", listed)
	}
	timers := testwait.Receive(t, "the list's probe", armed)
	if within := fake.Now().Add(connectionProbeTimeout); !slices.Contains(timers, within) {
		t.Errorf("the probe ran under the timers %v, want one at %v", timers, within)
	}
	if scaled := fake.Now().Add(sendRequestBound(connectionProbeTimeout)); slices.Contains(timers, scaled) {
		t.Errorf("the list's window around its probes ends at %v, with the longer request budget, want the probe's own second", scaled)
	}
}

type clockThatActsFirst struct {
	clock.Clock
	act atomic.Pointer[func()]
}

func (c *clockThatActsFirst) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if act := c.act.Swap(nil); act != nil {
		(*act)()
	}
	return c.Clock.WithTimeout(ctx, d)
}

func TestTheListHoldsASessionThatRegistersWhileItIsMade(t *testing.T) {
	t.Parallel()
	rig := keyedRig(t)
	clk := &clockThatActsFirst{Clock: heldToTheGiveUp(t)}
	rig.deps.clock = clk
	const inTheList, byItsID = "ses_returns_to_the_list", "ses_returns_to_its_id"
	for sessionID, query := range map[string]string{inTheList: "?include=unresponsive", byItsID: "?include=unresponsive&ids=" + byItsID} {
		rig.register(t, sessionID, deliveryModes(nil))
		rig.stop(t, sessionID)
		startSessionStandIn(t, rig.url, sessionID, answerDone)
		registers := func() { rig.register(t, sessionID, deliveryModes(nil)) }
		clk.act.Store(&registers)
		listed := rig.sessionsRoute(t, query)
		if clk.act.Load() != nil {
			t.Fatalf("control: GET /v1/sessions%s set no timer, so %s did not register during it", query, sessionID)
		}
		if _, found := listed[sessionID]; !found {
			t.Errorf("GET /v1/sessions%s lists %v, want %s, which ran before and after its registration", query, listed, sessionID)
		}
	}
}

func stopUnderPUB(t *testing.T, rig *privateRig, target string) {
	t.Helper()
	public := oneRegistrations["PUB"]
	requireStatus(t, public.register(t, rig, target), http.StatusOK, "the registration of "+target+" under PUB")
	requireStatus(t, rig.call(t, http.MethodDelete, public.token(rig, target), "/v1/sessions/"+target, ""), http.StatusOK, "the clean stop of "+target)
	awaitRecordUnder(t, rig, target, "PUB")
	if entry, err := rig.deps.sessions.Get(target); err == nil {
		t.Fatalf("the stop left the entry of %s: %+v", target, entry)
	}
}

func awaitRecordUnder(t *testing.T, rig *privateRig, target, project string) {
	t.Helper()
	testwait.Eventually(t, "the known-session copy to hold "+target+" under "+project, func() bool {
		record, found := rig.deps.known.Get(target)
		return found && slices.Equal(record.ScopeProjects(), []string{project})
	})
}

func TestTheListJudgesASessionThatRegistersWhileItIsProbedByItsNewProject(t *testing.T) {
	t.Parallel()
	for _, order := range []struct {
		name      string
		registers func(t *testing.T, rig *privateRig, target, project string)
	}{
		{"entry_written_and_record_not_yet", func(t *testing.T, rig *privateRig, target, project string) {
			t.Helper()
			now := rig.harness.sessionClock.Now().UnixMilli()
			putSnapshotEntry(t, rig, target, session.SessionEntry{
				MachineID: "other-machine", Title: oneRegistrations[project].title, SelfSubscribed: true,
				Projects: []string{project}, BrokerToken: true, UpdatedAt: now, CredentialAt: now,
			})
			awaitRecordUnder(t, rig, target, "PUB")
		}},
		{"whole_registration", func(t *testing.T, rig *privateRig, target, project string) {
			t.Helper()
			requireStatus(t, oneRegistrations[project].register(t, rig, target), http.StatusOK, "the registration of "+target+" under "+project)
			awaitRecordUnder(t, rig, target, project)
		}},
	} {
		for _, row := range []struct {
			name, project string
			namesPRIV     bool
			shown         bool
		}{
			{"private_project", "PRIV", false, false},
			{"control_public_project", "PUB", false, true},
			{"control_token_names_PRIV", "PRIV", true, true},
		} {
			t.Run(order.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				rig, token := newSnapshotRig(t, row.namesPRIV)
				for _, asked := range []struct{ target, query string }{
					{"ses_moves_in_the_whole_list", "?include=unresponsive"},
					{"ses_moves_in_a_list_by_id", "?include=unresponsive&ids=ses_moves_in_a_list_by_id"},
				} {
					stopUnderPUB(t, rig, asked.target)
					startSessionStandIn(t, rig.url, asked.target, answerDone)
					probing, release := holdSnapshotProbe(t, rig)
					answers := serveInBackground(rig.handler, brokerTokenRequest(t, rig.caller, http.MethodGet, "/v1/sessions"+asked.query, token, ""))
					testwait.Receive(t, "the list to probe "+asked.target+" once it looked at the public record", probing)
					order.registers(t, rig, asked.target, row.project)
					release()
					answer := testwait.Receive(t, "the list to answer once its probe did", answers)
					info, shown := listed(t, answer)[asked.target]
					if shown != row.shown || shown && (info.Title != oneRegistrations["PUB"].title || info.State != session.Unresponsive || !info.FromRecord) {
						t.Errorf("GET /v1/sessions%s shows %s %t as %+v, want shown %t, from its public record: %s",
							asked.query, asked.target, shown, info, row.shown, answer.Body.String())
					}
				}
			})
		}
	}
}

func TestAListThatCannotLookAtARecordAgainShowsNoRowOfIt(t *testing.T) {
	t.Parallel()
	const target = "ses_unread_at_the_last_look"
	for _, row := range []struct {
		name      string
		namesPRIV bool
		status    int
	}{
		{"token_without_PRIV", false, http.StatusServiceUnavailable},
		{"control_token_names_PRIV", true, http.StatusOK},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, token := newSnapshotRig(t, row.namesPRIV)
			stopUnderPUB(t, rig, target)
			startSessionStandIn(t, rig.url, target, answerDone)
			probing, release := holdSnapshotProbe(t, rig)
			path := "/v1/sessions?include=unresponsive&ids=" + target
			answers := serveInBackground(rig.handler, brokerTokenRequest(t, rig.caller, http.MethodGet, path, token, ""))
			testwait.Receive(t, "the list to probe "+target+" once it looked at the public record", probing)
			closeRecords(t, rig.deps.known)
			release()
			answer := testwait.Receive(t, "the list to answer once its probe did", answers)
			requireStatus(t, answer, row.status, "GET "+path)
			if named := strings.Contains(answer.Body.String(), target); named != row.namesPRIV {
				t.Errorf("GET %s names %s %t, want %t: %s", path, target, named, row.namesPRIV, answer.Body.String())
			}
		})
	}
}

func TestAFailedProbeNamesNoSessionThatRegistersUnderAPrivateProjectMeanwhile(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project string
		namesPRIV     bool
		status        int
	}{
		{"private_project", "PRIV", false, http.StatusOK},
		{"control_public_project", "PUB", false, http.StatusServiceUnavailable},
		{"control_token_names_PRIV", "PRIV", true, http.StatusServiceUnavailable},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, token := newSnapshotRig(t, row.namesPRIV)
			for _, asked := range []struct{ target, query string }{
				{"ses_unprobed_in_the_whole_list", "?include=unresponsive"},
				{"ses_unprobed_in_a_list_by_id", "?include=unresponsive&ids=ses_unprobed_in_a_list_by_id"},
			} {
				stopUnderPUB(t, rig, asked.target)
				probing, release := holdSnapshotProbeFor(t, rig, func(context.Context, string, string, natsgo.Header) (*natsgo.Msg, error) {
					return nil, bus.ErrReconnecting
				})
				answers := serveInBackground(rig.handler, brokerTokenRequest(t, rig.caller, http.MethodGet, "/v1/sessions"+asked.query, token, ""))
				testwait.Receive(t, "the list to probe "+asked.target+" once it looked at the public record", probing)
				requireStatus(t, oneRegistrations[row.project].register(t, rig, asked.target), http.StatusOK, "the registration of "+asked.target+" under "+row.project)
				awaitRecordUnder(t, rig, asked.target, row.project)
				release()
				answer := testwait.Receive(t, "the list to answer once its probe failed", answers)
				requireStatus(t, answer, row.status, "GET /v1/sessions"+asked.query)
				if named, want := strings.Contains(answer.Body.String(), asked.target), row.status != http.StatusOK; named != want {
					t.Errorf("GET /v1/sessions%s names %s %t, want %t: %s", asked.query, asked.target, named, want, answer.Body.String())
				}
			}
		})
	}
}

func TestAListShowsNoTopicAndNoRoleOfAProjectThatTurnsPrivateWhileItProbes(t *testing.T) {
	t.Parallel()
	const (
		target            = "ses_follows_what_turns_private"
		privTopic         = "notifications.dispatch.issue.PRIV.PRIV-7.comment.created"
		pubRole, privRole = "legion-pub-pub-7-tester", "legion-priv-priv-7-tester"
	)
	pub := oneRegistrations["PUB"]
	for _, row := range []struct {
		name                     string
		namesPRIV, turns, filter bool
	}{
		{"turns_private", false, true, true},
		{"control_stays_public", false, false, false},
		{"control_token_names_PRIV", true, true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			token := rig.namedToken(privIntruder, "INFRA")
			if row.namesPRIV {
				token = rig.personToken(privIntruder, "INFRA", "PRIV")
			}
			requireStatus(t, rig.subscribe(t, token, privIntruder), http.StatusOK, "the caller's registration")
			requireStatus(t, pub.register(t, rig, target, pub.topic, privTopic), http.StatusOK, "the registration of "+target+" under PUB")
			requireStatus(t, rig.call(t, http.MethodDelete, pub.token(rig, target), "/v1/sessions/"+target, ""), http.StatusOK, "the clean stop of "+target)
			awaitRecordUnder(t, rig, target, "PUB")
			for _, role := range []string{pubRole, privRole} {
				if _, _, err := rig.deps.registry.SetRole(target, "test-machine", role, false); err != nil {
					t.Fatalf("claim %s for %s: %v", role, target, err)
				}
			}
			testwait.Eventually(t, "the role claim copy to name both claims", func() bool {
				held, err := rig.deps.registry.RolesHeldBy(target)
				return err == nil && len(held) == 2
			})
			startSessionStandIn(t, rig.url, target, answerDone)
			probing, release := holdSnapshotProbe(t, rig)
			answers := serveInBackground(rig.handler, brokerTokenRequest(t, rig.caller, http.MethodGet, "/v1/sessions?include=unresponsive", token, ""))
			testwait.Receive(t, "the list to probe "+target, probing)
			if row.turns {
				rig.makePrivate(t, "PRIV")
			}
			release()
			info, shown := listed(t, testwait.Receive(t, "the list to answer once its probe did", answers))[target]
			if !shown || !slices.Contains(info.Topics, pub.topic) || !slices.Contains(info.Roles, pubRole) {
				t.Fatalf("the list shows %s %t as %+v, want it with the topic and the role of PUB", target, shown, info)
			}
			if topic, role := slices.Contains(info.Topics, privTopic), slices.Contains(info.Roles, privRole); topic == row.filter || role == row.filter {
				t.Errorf("the list shows the topic of PRIV %t and its role %t, want both %t: %+v", topic, role, !row.filter, info)
			}
		})
	}
}
