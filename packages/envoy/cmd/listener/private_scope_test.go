package main

// private_scope_test.go holds what the private rule (private_projects.go, private_frames.go) reads
// of a session's registration on a shared listener's rig (newPrivateRig): a scope nothing recorded,
// held as a private project's while one exists that the token does not name; a known-session store
// that does not answer; one registration's scope, never a union; a role claim's credential; the
// Legion agent and successor reads; the holder a claim refusal, a lapsed read, a failed holder read
// and a role send name; a frame the readers cannot place; and a Legion entry that cannot be read.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// listedCopy is a copy of the private projects that read projects private.
func listedCopy(projects ...string) *privateProjects {
	copied := newPrivateProjects(nil, logging.New("test"))
	copied.recordRead(projects, "")
	return copied
}

// rawPut writes fields as key's value in bucket past every store, as a writer of another build does.
func rawPut(t *testing.T, rig *privateRig, bucket, key string, fields map[string]any) {
	t.Helper()
	kv, err := rig.harness.client.JS().KeyValue(bucket)
	if err != nil {
		t.Fatalf("open %s: %v", bucket, err)
	}
	value, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kv.Put(key, value); err != nil {
		t.Fatalf("write %s in %s: %v", key, bucket, err)
	}
}

// rewriteWithout writes key's value in bucket again without the keys drop names, as a write of an
// earlier build, which knows none of them, leaves it.
func rewriteWithout(t *testing.T, rig *privateRig, bucket, key string, drop ...string) {
	t.Helper()
	kv, err := rig.harness.client.JS().KeyValue(bucket)
	if err != nil {
		t.Fatalf("open %s: %v", bucket, err)
	}
	entry, err := kv.Get(key)
	if err != nil {
		t.Fatalf("read %s from %s: %v", key, bucket, err)
	}
	var fields map[string]any
	if err := json.Unmarshal(entry.Value(), &fields); err != nil {
		t.Fatalf("decode %s: %v", entry.Value(), err)
	}
	for _, name := range drop {
		delete(fields, name)
	}
	rawPut(t, rig, bucket, key, fields)
}

// registerScoped records each of sessionIDs as having last registered as principal with a token
// listing projects, as the registration route records a session, and waits for the store's copy.
func registerScoped(t *testing.T, known *session.KnownSessions, principal string, projects []string, sessionIDs ...string) {
	t.Helper()
	for _, sessionID := range sessionIDs {
		admission, err := known.AdmitRegistration(testwait.Context(t), sessionID, principal, nil, nil)
		if err != nil {
			t.Fatalf("admit %s: %v", sessionID, err)
		}
		if err := known.RecordRegistrationWithin(testwait.Context(t), admission, session.KnownSession{SessionID: sessionID, Principal: principal, Scope: session.NewKnownScope(principal, projects)}, nil); err != nil {
			t.Fatalf("record %s: %v", sessionID, err)
		}
		testwait.Eventually(t, "the copy of "+sessionID+"'s record", func() bool {
			record, recorded := known.Get(sessionID)
			return recorded && record.ScopeRecorded() && slices.Equal(record.ScopeProjects(), projects)
		})
	}
}

// storedOn reports whether the stream holds a message on sessionID's agent subject.
func storedOn(t *testing.T, rig *privateRig, sessionID string) bool {
	t.Helper()
	_, err := rig.harness.client.JS().GetLastMsg(bus.Stream, contracts.LegacyAgentSubject(sessionID))
	if err != nil && !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Fatalf("read the stream's last message on %s: %v", contracts.LegacyAgentSubject(sessionID), err)
	}
	return err == nil
}

// The relay gives back, unacknowledged and uncounted, a frame of a private project to a session
// whose entry records no credential - one an earlier build wrote naming no project, and one an
// earlier build's write stamped after this build recorded it - and a frame the readers cannot place,
// while PRIV is private; such a session may be a broker token's of no project, which names no
// private project. A frame of a public project, and every frame while no project is private, pass;
// so does every frame to a recorded service registration (control). Once the session registers again
// with a token naming INFRA, PRIV's frame is dropped.
func TestAPrivateFrameIsGivenBackToASessionWhoseCredentialNoWriteRecorded(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	stamp := time.Now().UnixMilli()
	rawPut(t, rig, bus.SessionBucket, "ses_unrecorded", map[string]any{"session_id": "ses_unrecorded", "machine_id": "test-machine", "projects": []string{}, "updated_at": stamp})
	rawPut(t, rig, bus.SessionBucket, "ses_stale", map[string]any{"session_id": "ses_stale", "machine_id": "test-machine", "projects": []string{}, "updated_at": stamp, "credential_at": stamp - 1})
	if err := rig.deps.sessions.Put("ses_service", session.SessionEntry{MachineID: "test-machine", Projects: []string{}}); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the registry's copy of the entries another build wrote", func() bool {
		for _, id := range []string{"ses_unrecorded", "ses_stale"} {
			if entry, err := rig.deps.sessions.Get(id); err != nil || entry.UpdatedAt != stamp {
				return false
			}
		}
		return true
	})
	private, public := listedCopy("PRIV"), listedCopy()
	ambiguous := []byte(`{"topic":"` + infraEvent + `","Topic":"` + privEvent + `"}`)
	for _, row := range []struct {
		name    string
		copied  *privateProjects
		session string
		subject string
		data    []byte
		want    frameAction
	}{
		{"an entry with no credential mark, PRIV private", private, "ses_unrecorded", privEvent, nil, frameGiveBack},
		{"an entry an earlier build stamped after its mark, PRIV private", private, "ses_stale", privEvent, nil, frameGiveBack},
		{"an entry with no credential mark, a frame the readers cannot place", private, "ses_unrecorded", infraEvent, ambiguous, frameGiveBack},
		{"an entry with no credential mark, a public project's frame", private, "ses_unrecorded", infraEvent, nil, framePass},
		{"an entry with no credential mark, no project private", public, "ses_unrecorded", privEvent, nil, framePass},
		{"a recorded service registration (control)", private, "ses_service", privEvent, nil, framePass},
	} {
		m := &sessionRelays{sessions: rig.deps.sessions, private: row.copied}
		if got := m.privateWithholds(row.session, bus.SessionMessage{Subject: row.subject, Data: row.data}); got.action != row.want {
			t.Errorf("%s: action %d (%q), want %d", row.name, got.action, got.reason, row.want)
		}
	}
	if err := rig.deps.sessions.Put("ses_unrecorded", session.SessionEntry{MachineID: "test-machine", Projects: []string{"INFRA"}, BrokerToken: true}); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the registry's copy of the next registration", func() bool {
		entry, err := rig.deps.sessions.Get("ses_unrecorded")
		return err == nil && entry.BrokerToken
	})
	m := &sessionRelays{sessions: rig.deps.sessions, private: private}
	if got := m.privateWithholds("ses_unrecorded", bus.SessionMessage{Subject: privEvent}); got.action != frameDrop {
		t.Errorf("after a registration with a token naming INFRA: action %d (%q), want a drop", got.action, got.reason)
	}
}

// A stopped session whose known-session record an earlier build wrote, naming no scope, and a live
// session whose entry an earlier build wrote, naming no project and no credential, are held as
// sessions of a private project a token naming only INFRA does not name while PRIV is private: the
// stopped one's registry read and interest read answer as a session nobody has heard of, a send to
// it is the 404 that stores nothing and wakes nothing, and the session list and the interest list
// hold neither. The controls read and reach both: PRIV public (no private project the token does
// not name), a token naming PRIV, and the shared bearer.
func TestASessionWhoseScopeNoRegistrationRecordedIsHiddenWhileAPrivateProjectIsUnnamed(t *testing.T) {
	t.Parallel()
	const live = "ses_live_earlier_build"
	stopped := "/v1/registry/" + privOwner + "?include=stopped"
	setUp := func(t *testing.T, private bool) *privateRig {
		t.Helper()
		rig := newPrivateRig(t)
		requireStatus(t, rig.subscribe(t, rig.namedToken(privOwner, "PRIV"), privOwner, privTopic), http.StatusOK, "PRIV's session's registration")
		requireStatus(t, rig.subscribe(t, rig.namedToken(privIntruder, "INFRA"), privIntruder), http.StatusOK, "the INFRA session's registration")
		requireStatus(t, stopSession(t, rig.mux, privOwner, ""), http.StatusOK, "PRIV's session's stop")
		testwait.Eventually(t, "the known-session record of PRIV's stopped session", func() bool {
			record, recorded := rig.deps.known.Get(privOwner)
			return recorded && record.ScopeRecorded()
		})
		rewriteWithout(t, rig, bus.KnownSessionBucket, privOwner, "scope")
		testwait.Eventually(t, "the copy of the record an earlier build wrote", func() bool {
			record, recorded := rig.deps.known.Get(privOwner)
			return recorded && !record.ScopeRecorded()
		})
		requireStatus(t, rig.callShared(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(live, "epoch-1", privTopic)), http.StatusOK, "the live session's registration")
		rewriteWithout(t, rig, bus.SessionBucket, live, "broker_token", "credential_at")
		testwait.Eventually(t, "the copy of the entry an earlier build wrote", func() bool {
			entry, err := rig.deps.sessions.Get(live)
			return err == nil && !entry.CredentialRecorded()
		})
		if private {
			rig.makePrivate(t, "PRIV")
		}
		return rig
	}
	reads := func(t *testing.T, read func(method, path, body string) *httptest.ResponseRecorder) (sessions map[string]listenerwire.SessionInfo, interests map[string]listenerwire.InterestRow) {
		t.Helper()
		return listed(t, read(http.MethodGet, "/v1/sessions", "")), readInterestRows(t, read(http.MethodGet, "/v1/interests/", ""), "/v1/interests/")
	}
	reached := func(t *testing.T, rig *privateRig, call func(method, path, body string) *httptest.ResponseRecorder) {
		t.Helper()
		requireStatus(t, call(http.MethodGet, stopped, ""), http.StatusOK, "the read of the stopped session")
		sessions, interests := reads(t, call)
		if _, shown := sessions[live]; !shown {
			t.Errorf("the session list holds no row of %s: %v", live, sessions)
		}
		if _, shown := interests[privOwner]; !shown {
			t.Errorf("the interest list holds no row of %s", privOwner)
		}
		requireStatus(t, call(http.MethodPost, sendRoute, fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"for PRIV's session"}`, privOwner, privIntruder)), http.StatusOK, "the send to the stopped session")
		if !storedOn(t, rig, privOwner) {
			t.Errorf("the send to the stopped session stored nothing")
		}
	}
	t.Run("private", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		token := rig.namedToken(privIntruder, "INFRA")
		call := func(method, path, body string) *httptest.ResponseRecorder {
			return rig.call(t, method, token, path, body)
		}
		for path, unknown := range map[string]string{
			stopped:                      "/v1/registry/ses_no_such_session?include=stopped",
			"/v1/interests/" + privOwner: "/v1/interests/ses_no_such_session",
		} {
			hidden, never := call(http.MethodGet, path, ""), call(http.MethodGet, unknown, "")
			requireStatus(t, hidden, http.StatusNotFound, "GET "+path)
			if want := strings.ReplaceAll(never.Body.String(), "ses_no_such_session", privOwner); hidden.Body.String() != want {
				t.Errorf("GET %s answers %s, want %s", path, hidden.Body.String(), want)
			}
		}
		sessions, interests := reads(t, call)
		if _, shown := sessions[live]; shown {
			t.Errorf("the session list holds %s, whose entry records no credential", live)
		}
		for _, id := range []string{privOwner, live} {
			if _, shown := interests[id]; shown {
				t.Errorf("the interest list holds %s, whose scope nothing recorded", id)
			}
		}
		requireStatus(t, rig.sendTo(t, token, privOwner), http.StatusNotFound, "the send to the stopped session")
		if storedOn(t, rig, privOwner) {
			t.Errorf("the refused send stored a message on %s", contracts.LegacyAgentSubject(privOwner))
		}
		requireNoWake(t, rig.deps.wakes, rig.wakes, wakeKindAgent, privOwner)
	})
	t.Run("no private project the token does not name (control)", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, false)
		token := rig.namedToken(privIntruder, "INFRA")
		reached(t, rig, func(method, path, body string) *httptest.ResponseRecorder {
			return rig.call(t, method, token, path, body)
		})
	})
	t.Run("a token naming the project (control)", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		token := rig.personToken(privIntruder, "INFRA", "PRIV")
		reached(t, rig, func(method, path, body string) *httptest.ResponseRecorder {
			return rig.call(t, method, token, path, body)
		})
	})
	t.Run("the shared bearer (control)", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		reached(t, rig, func(method, path, body string) *httptest.ResponseRecorder {
			return rig.callShared(t, method, path, body)
		})
	})
}

// While the known-session store does not answer, a read whose decision needs a stopped session's
// record is the bus-unavailable 503 with Retry-After: 1, never a list or a row that leaves the
// session out or shows it on no evidence: the interest list, the single interest read and the
// registry read of PRIV's stopped session by a token naming only INFRA while PRIV is private. The
// controls need no record and answer: PRIV public, and the shared bearer.
func TestAReadThatNeedsAKnownRecordTheStoreDoesNotAnswerIs503(t *testing.T) {
	t.Parallel()
	paths := []string{"/v1/interests/", "/v1/interests/" + privOwner, "/v1/registry/" + privOwner + "?include=stopped"}
	setUp := func(t *testing.T, private bool) *privateRig {
		t.Helper()
		rig := newPrivateRig(t)
		requireStatus(t, rig.subscribe(t, rig.namedToken(privOwner, "PRIV"), privOwner, privTopic), http.StatusOK, "PRIV's session's registration")
		requireStatus(t, stopSession(t, rig.mux, privOwner, ""), http.StatusOK, "PRIV's session's stop")
		testwait.Eventually(t, "the known-session record of PRIV's stopped session", func() bool {
			_, recorded := rig.deps.known.Get(privOwner)
			return recorded
		})
		if private {
			rig.makePrivate(t, "PRIV")
		}
		rig.deps.known = nil
		rig.rebuildRoutes()
		return rig
	}
	t.Run("private", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		token := rig.namedToken(privIntruder, "INFRA")
		for _, path := range paths {
			answer := rig.call(t, http.MethodGet, token, path, "")
			requireStatus(t, answer, http.StatusServiceUnavailable, "GET "+path)
			if answer.Header().Get("Retry-After") != "1" {
				t.Errorf("GET %s: Retry-After %q, want 1", path, answer.Header().Get("Retry-After"))
			}
		}
	})
	t.Run("public (control)", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, false)
		requireStatus(t, rig.call(t, http.MethodGet, rig.namedToken(privIntruder, "INFRA"), paths[0], ""), http.StatusOK, "GET "+paths[0])
	})
	t.Run("the shared bearer (control)", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		requireStatus(t, rig.callShared(t, http.MethodGet, paths[0], ""), http.StatusOK, "GET "+paths[0])
	})
}

// One registration's scope decides a stopped session, never the union of its gone entry's and its
// known-session record's: an entry naming PRIV written after a record naming PUB hides the session
// from a token naming only INFRA while PRIV is private, and so does a record naming PUB written
// since, whose LastSeen cannot tell whether a registration wrote its scope; an entry naming PUB
// written after a record naming PRIV shows it (control). Either store alone decides by its own
// scope, a record no registration of this build scoped is unknown, a session neither store holds
// is held by neither, and a store that does not answer is the error.
func TestAStoppedSessionIsJudgedByOneRegistrationsScope(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	hold := &privateHold{named: []string{"INFRA"}, source: listedCopy("PRIV")}
	entry := func(projects ...string) session.SessionEntry {
		return session.SessionEntry{MachineID: "test-machine", Projects: projects, BrokerToken: true, UpdatedAt: 2_000, CredentialAt: 2_000}
	}
	record := func(lastSeen int64, projects ...string) session.KnownSession {
		return session.KnownSession{Principal: "p", PrincipalRecorded: true, Scope: session.NewKnownScope("p", projects), LastSeen: lastSeen}
	}
	for _, row := range []struct {
		name     string
		entry    session.SessionEntry
		record   session.KnownSession
		recorded bool
		hidden   bool
	}{
		{"an entry naming PRIV after a record naming PUB", entry("PRIV"), record(1_000, "PUB"), true, true},
		{"a record naming PUB written since an entry naming PRIV", entry("PRIV"), record(3_000, "PUB"), true, true},
		{"an entry naming PUB after a record naming PRIV (control)", entry("PUB"), record(1_000, "PRIV"), true, false},
		{"both naming PUB (control)", entry("PUB"), record(3_000, "PUB"), true, false},
		{"the entry alone naming PRIV", entry("PRIV"), session.KnownSession{}, false, true},
		{"the record alone naming PRIV", session.SessionEntry{}, record(1_000, "PRIV"), true, true},
		{"the record alone naming PUB (control)", session.SessionEntry{}, record(1_000, "PUB"), true, false},
		{"a record no registration of this build scoped", session.SessionEntry{}, session.KnownSession{Principal: "p", PrincipalRecorded: true, LastSeen: 1_000}, true, true},
	} {
		scopes, held, err := stoppedScopes(rig.deps.known, "ses_stopped", row.entry, row.record, row.recorded)
		if err != nil || !held {
			t.Errorf("%s: stoppedScopes answered held %t, %v", row.name, held, err)
			continue
		}
		if hidden, err := hold.hidesScope(scopes...); err != nil || hidden != row.hidden {
			t.Errorf("%s: hidden %t, %v; want %t", row.name, hidden, err, row.hidden)
		}
	}
	if _, held, err := stoppedScopes(rig.deps.known, "ses_stopped", session.SessionEntry{}, session.KnownSession{}, false); err != nil || held {
		t.Errorf("a session neither store holds: held %t, %v; want neither", held, err)
	}
	if _, _, err := stoppedScopes(nil, "ses_stopped", entry("PUB"), session.KnownSession{}, false); !errors.Is(err, session.ErrKnownSessionsUnavailable) {
		t.Errorf("a store that does not answer: %v, want ErrKnownSessionsUnavailable", err)
	}
}

// A role claim with a broker token writes that token's credential on the session's entry, which the
// relay holds the session's frames to, and a claim with no broker token keeps the entry's own: a
// session the shared bearer registered, following every issue's events, that claims a role with a
// token naming only INFRA receives none of PRIV's events once PRIV is private, counted once, and
// INFRA's after it; so does one a token naming only INFRA registered that claims a role on the
// shared bearer, which a bearer's claim does not widen to a service's. Control: a session the shared
// bearer registered and claimed for receives PRIV's event then INFRA's, as a service's.
func TestARoleClaimWritesTheCredentialTheRelayHoldsTheSessionTo(t *testing.T) {
	t.Parallel()
	shared := func(rig *privateRig) *httptest.ResponseRecorder {
		return rig.callShared(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(privIntruder, "epoch-1", issueWild))
	}
	sharedClaim := func(rig *privateRig) *httptest.ResponseRecorder {
		return rig.callShared(t, http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":"lead-reviewer"}`, privIntruder))
	}
	for _, row := range []struct {
		name     string
		register func(rig *privateRig) *httptest.ResponseRecorder
		claim    func(rig *privateRig) *httptest.ResponseRecorder
		withheld bool
	}{
		{"a service registration claimed with a broker token", shared, func(rig *privateRig) *httptest.ResponseRecorder {
			return rig.claimAs(t, rig.namedToken(privIntruder, "INFRA"), privIntruder, "lead-reviewer")
		}, true},
		{"a broker registration claimed on the shared bearer", func(rig *privateRig) *httptest.ResponseRecorder {
			return rig.subscribe(t, rig.namedToken(privIntruder, "INFRA"), privIntruder, issueWild)
		}, sharedClaim, true},
		{"a service registration claimed on the shared bearer (control)", shared, sharedClaim, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			standIn := startSessionStandIn(t, rig.url, privIntruder, answerDone)
			requireStatus(t, row.register(rig), http.StatusOK, "the session's registration")
			requireStatus(t, row.claim(rig), http.StatusOK, "the session's claim")
			rig.makePrivate(t, "PRIV")
			priv, _ := rig.storeEvent(t, privEvent)
			marker, _ := rig.storeEvent(t, infraEvent)
			if row.withheld {
				standIn.noneBefore(t, marker)
				if got := rig.withheld(t, withheldPrivateProject); got != 1 {
					t.Errorf("envoy_private_frames_withheld_total{reason=%q} = %d, want 1", withheldPrivateProject, got)
				}
				return
			}
			if first := receiveFrames(t, standIn, 1)[0]; first.item.EventID != priv.EventID {
				t.Fatalf("the session's first frame is %s, want PRIV's %s (INFRA's marker is %s)", first.item.EventID, priv.EventID, marker.EventID)
			}
			if next := receiveFrames(t, standIn, 1)[0]; next.item.EventID != marker.EventID {
				t.Errorf("the session's frame after PRIV's is %s, want INFRA's %s", next.item.EventID, marker.EventID)
			}
		})
	}
}

// A token naming only INFRA reads, while PRIV is private, no Legion agent of a PRIV issue - its
// session read answers as an agent the registry does not hold, its issue's and its role token's
// lists leave it out, and the role token's answering flag reads false - and no session of PRIV
// among a session's successors, nor any successor of a session of PRIV. The controls read every one:
// PRIV public, a token naming PRIV, and the shared bearer.
func TestPrivateProjectsLegionAgentsAndSuccessorsAreHiddenFromATokenThatDoesNotNameIt(t *testing.T) {
	t.Parallel()
	const agent = "ses_priv_discovered_agent"
	const replaced, privReplaced = "ses_succ_replaced", "ses_succ_priv_replaced"
	const infraSucc, privSucc, laterSucc = "ses_succ_infra", "ses_succ_priv", "ses_succ_later"
	entry := legionAgentEntry(agent, "PRIV-7", "architect")
	setUp := func(t *testing.T, private bool) *privateRig {
		t.Helper()
		rig := newPrivateRig(t)
		withLegionAgent(t, rig.deps, entry)
		writeHandoverRecords(t, rig.harness.client,
			bus.HandoverSubject("lead-reviewer", replaced, infraSucc),
			bus.HandoverSubject("lead-reviewer", replaced, privSucc),
			bus.HandoverSubject("lead-reviewer", privReplaced, laterSucc))
		const principal = "named:INFRA:fleet@example.com"
		registerScoped(t, rig.deps.known, principal, []string{"INFRA"}, replaced, infraSucc, laterSucc)
		registerScoped(t, rig.deps.known, principal, []string{"PRIV"}, privSucc, privReplaced)
		if private {
			rig.makePrivate(t, "PRIV")
		}
		return rig
	}
	successors := func(t *testing.T, answer *httptest.ResponseRecorder, of string) []string {
		t.Helper()
		requireStatus(t, answer, http.StatusOK, "the successors of "+of)
		var read listenerwire.SessionSuccessors
		if err := json.Unmarshal(answer.Body.Bytes(), &read); err != nil {
			t.Fatalf("decode %s: %v", answer.Body.String(), err)
		}
		return read.Successors
	}
	paths := map[string]string{
		"session":    "/v1/legion/agents/sessions/" + agent,
		"issue":      "/v1/legion/agents?issue=PRIV-7",
		"role token": "/v1/legion/agents/roles/" + entry.RoleToken,
	}
	shows := func(t *testing.T, read func(path string) *httptest.ResponseRecorder) {
		t.Helper()
		for name, path := range paths {
			answer := read(path)
			requireStatus(t, answer, http.StatusOK, "the "+name+" read")
			if !strings.Contains(answer.Body.String(), agent) {
				t.Errorf("the %s read answers %s, want %s in it", name, answer.Body.String(), agent)
			}
		}
		if answer := read(paths["role token"]); !strings.Contains(answer.Body.String(), `"answering":true`) {
			t.Errorf("the role token read answers %s, want answering true", answer.Body.String())
		}
		if got := successors(t, read("/v1/sessions/"+replaced+"/successors"), replaced); !slices.Equal(got, []string{infraSucc, privSucc}) {
			t.Errorf("the successors of %s = %v, want [%s %s]", replaced, got, infraSucc, privSucc)
		}
		if got := successors(t, read("/v1/sessions/"+privReplaced+"/successors"), privReplaced); !slices.Equal(got, []string{laterSucc}) {
			t.Errorf("the successors of %s = %v, want [%s]", privReplaced, got, laterSucc)
		}
	}
	t.Run("private", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		token := rig.namedToken(privIntruder, "INFRA")
		read := func(path string) *httptest.ResponseRecorder { return rig.call(t, http.MethodGet, token, path, "") }
		single := read(paths["session"])
		requireStatus(t, single, http.StatusNotFound, "the session read")
		if !strings.Contains(single.Body.String(), "unknown legion agent "+agent) {
			t.Errorf("the session read answers %s, want the answer of an agent the registry does not hold", single.Body.String())
		}
		for _, name := range []string{"issue", "role token"} {
			answer := read(paths[name])
			requireStatus(t, answer, http.StatusOK, "the "+name+" read")
			if strings.Contains(answer.Body.String(), agent) {
				t.Errorf("the %s read answers %s, which names %s", name, answer.Body.String(), agent)
			}
		}
		if answer := read(paths["role token"]); strings.Contains(answer.Body.String(), `"answering":true`) {
			t.Errorf("the role token read answers %s, want no answering flag of PRIV's role", answer.Body.String())
		}
		if got := successors(t, read("/v1/sessions/"+replaced+"/successors"), replaced); !slices.Equal(got, []string{infraSucc}) {
			t.Errorf("the successors of %s = %v, want [%s] alone", replaced, got, infraSucc)
		}
		if got := successors(t, read("/v1/sessions/"+privReplaced+"/successors"), privReplaced); len(got) != 0 {
			t.Errorf("the successors of PRIV's %s = %v, want none", privReplaced, got)
		}
	})
	t.Run("public (control)", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, false)
		token := rig.namedToken(privIntruder, "INFRA")
		shows(t, func(path string) *httptest.ResponseRecorder { return rig.call(t, http.MethodGet, token, path, "") })
	})
	t.Run("a token naming the project (control)", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		token := rig.personToken(privIntruder, "INFRA", "PRIV")
		shows(t, func(path string) *httptest.ResponseRecorder { return rig.call(t, http.MethodGet, token, path, "") })
	})
	t.Run("the shared bearer (control)", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		shows(t, func(path string) *httptest.ResponseRecorder { return rig.callShared(t, http.MethodGet, path, "") })
	})
}

// A session of PRIV alone holds a role of no project. While PRIV is private, a token naming only
// INFRA reads no holder of it: a soft claim's 409 names no holder, a role send's answer names none,
// and once the holder's session entry is gone the lapsed holder's read is the read of a role no
// claim holds, judged by the holder's known-session record. The controls name the holder: PRIV
// public, and the shared bearer.
func TestAHolderThePrivateRuleHidesIsNamedByNoRefusalSendOrLapsedRead(t *testing.T) {
	t.Parallel()
	const role = "lead-reviewer"
	soft := fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":true}`, privIntruder, role)
	publish := fmt.Sprintf(`{"topic":%q,"message":"for the reviewer","source":"agent","source_session":%q}`, contracts.RoleTopicPrefix+role, privIntruder)
	setUp := func(t *testing.T, private bool) *privateRig {
		t.Helper()
		rig := newPrivateRig(t)
		owner, _ := rig.ownedPrivRole(t)
		requireStatus(t, rig.claimAs(t, owner, privOwner, role), http.StatusOK, "PRIV's session's claim of a role of no project")
		startSessionStandIn(t, rig.url, privOwner, answerDone)
		if private {
			rig.makePrivate(t, "PRIV")
		}
		return rig
	}
	lapse := func(t *testing.T, rig *privateRig) {
		t.Helper()
		kv, err := rig.harness.client.JS().KeyValue(bus.SessionBucket)
		if err != nil {
			t.Fatal(err)
		}
		if err := kv.Delete(privOwner); err != nil {
			t.Fatalf("delete PRIV's session's entry: %v", err)
		}
		testwait.Eventually(t, "the registry's copy without PRIV's session's entry", func() bool {
			_, err := rig.deps.sessions.Get(privOwner)
			return err != nil
		})
	}
	names := func(t *testing.T, call func(method, path, body string) *httptest.ResponseRecorder, rig *privateRig) {
		t.Helper()
		refusal := call(http.MethodPost, "/v1/roles/set", soft)
		requireStatus(t, refusal, http.StatusConflict, "the soft claim of the held role")
		if !strings.Contains(refusal.Body.String(), privOwner) {
			t.Errorf("the soft claim's 409 %s names no holder", refusal.Body.String())
		}
		if sent := call(http.MethodPost, "/v1/messages/publish", publish); !strings.Contains(sent.Body.String(), privOwner) {
			t.Errorf("the role send's answer %d %s names no holder", sent.Code, sent.Body.String())
		}
		lapse(t, rig)
		if lapsed := call(http.MethodGet, "/v1/roles/"+role, ""); !strings.Contains(lapsed.Body.String(), privOwner) {
			t.Errorf("the lapsed holder's read %d %s names no holder", lapsed.Code, lapsed.Body.String())
		}
	}
	t.Run("private", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		token := rig.namedToken(privIntruder, "INFRA")
		refusal := rig.call(t, http.MethodPost, token, "/v1/roles/set", soft)
		requireStatus(t, refusal, http.StatusConflict, "the INFRA token's soft claim of the held role")
		if strings.Contains(refusal.Body.String(), privOwner) {
			t.Errorf("the soft claim's 409 %s names PRIV's session", refusal.Body.String())
		}
		sent := rig.call(t, http.MethodPost, token, "/v1/messages/publish", publish)
		requireStatus(t, sent, http.StatusOK, "the INFRA token's role send")
		if strings.Contains(sent.Body.String(), privOwner) {
			t.Errorf("the role send's answer %s names PRIV's session", sent.Body.String())
		}
		lapse(t, rig)
		unclaimed := rig.call(t, http.MethodGet, token, "/v1/roles/nobody-holds-this", "")
		lapsed := rig.call(t, http.MethodGet, token, "/v1/roles/"+role, "")
		requireStatus(t, lapsed, http.StatusNotFound, "the INFRA token's read of the lapsed holder's role")
		if want := strings.ReplaceAll(unclaimed.Body.String(), "nobody-holds-this", role); lapsed.Body.String() != want {
			t.Errorf("the lapsed holder's read answers %s, want the read of a role no claim holds, %s", lapsed.Body.String(), want)
		}
	})
	t.Run("public (control)", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, false)
		token := rig.namedToken(privIntruder, "INFRA")
		names(t, func(method, path, body string) *httptest.ResponseRecorder {
			return rig.call(t, method, token, path, body)
		}, rig)
	})
	t.Run("the shared bearer (control)", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		names(t, func(method, path, body string) *httptest.ResponseRecorder {
			return rig.callShared(t, method, path, body)
		}, rig)
	})
}

// A read of a role holder's session that did not answer names that session in its error; the
// answer a broker token gets names no holder while the private rule may hide one from it, in the
// listener's own words with the read's failure beneath, which still decides its status. The
// controls name the holder: no request the rule holds, and a token no private project is hidden
// from; the edge's answer names none either.
func TestAHolderReadThatFailedNamesNoHolderThePrivateRuleMayHide(t *testing.T) {
	t.Parallel()
	failure := errors.New("the session bucket did not answer")
	logger := logging.New("test")
	for _, err := range []error{
		&roles.ReadError{Step: roles.SessionRead, Holder: privOwner, Err: fmt.Errorf("read role holder session %s: %w", privOwner, failure)},
		&holderSessionUnread{read: "read role holder liveness", holder: privOwner, err: failure},
	} {
		for _, row := range []struct {
			name  string
			scope *edgeScope
			hold  *privateHold
			names bool
		}{
			{"a broker token, PRIV private", nil, &privateHold{named: []string{"INFRA"}, source: listedCopy("PRIV")}, false},
			{"a broker token, no list", nil, &privateHold{named: []string{"INFRA"}, source: newPrivateProjects(nil, logger)}, false},
			{"no request the rule holds (control)", nil, nil, true},
			{"a token no private project is hidden from (control)", nil, &privateHold{named: []string{"INFRA", "PRIV"}, source: listedCopy("PRIV")}, true},
			{"the edge (control)", &edgeScope{logger: logger}, nil, false},
		} {
			answered := unresolvedHolder(row.scope, row.hold, "lead-reviewer", err, logger)
			var hidden *edgeHolderHidden
			if got := !errors.As(answered, &hidden); got != row.names {
				t.Errorf("%T, %s: the answer %q is the read's own, which names the holder: %t, want %t", err, row.name, answered, got, row.names)
			}
			if _, resolution := err.(*roles.ReadError); resolution && strings.Contains(answered.Error(), privOwner) != row.names {
				t.Errorf("%T, %s: the answer %q names %s: %t, want %t", err, row.name, answered, privOwner, !row.names, row.names)
			}
			if !errors.Is(answered, failure) {
				t.Errorf("%T, %s: the answer %q does not wrap the read's failure", err, row.name, answered)
			}
		}
	}
}

// A frame the edge's readers cannot place in a project is withheld, as the edge withholds it, from
// a session whose token names only INFRA while PRIV is private: a key readers disagree on, a frame
// on an agent subject whose role no read can tell, a Dispatch event whose project and issue key
// disagree, and one naming neither that is no person's message in the session's own conversation.
// The controls pass each: a service session, a token naming PRIV, PRIV public; and with no list the
// frame is given back. The relay of such a session registered with that token hands it none of
// them before INFRA's marker, and counts each, as withheld and as its refusal, under its reason.
func TestAFrameTheReadersCannotPlaceIsWithheldWhileAPrivateProjectIsUnnamed(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	for id, entry := range map[string]session.SessionEntry{
		payloadSession:  {MachineID: "test-machine", Projects: []string{"INFRA"}, BrokerToken: true},
		"ses_priv_name": {MachineID: "test-machine", Projects: []string{"INFRA", "PRIV"}, BrokerToken: true},
		"ses_service":   {MachineID: "test-machine", Projects: []string{}},
	} {
		if err := rig.deps.sessions.Put(id, entry); err != nil {
			t.Fatal(err)
		}
	}
	own := contracts.LegacyAgentSubject(payloadSession)
	contradictory := issueEvent("PRIV", "comment.created", comment("PRIV-1", "private"))
	infraKey := "INFRA-1"
	contradictory.IssueKey = &infraKey
	rows := []struct {
		name    string
		subject string
		data    []byte
		reason  string
	}{
		{"a topic under two keys", infraEvent, []byte(`{"topic":"` + infraEvent + `","Topic":"` + privEvent + `"}`), withheldAmbiguousKey},
		{"a __proto__ key", infraEvent, []byte(`{"__proto__":{"topic":"` + privEvent + `"},"topic":"` + infraEvent + `"}`), withheldPrototypeKey},
		{"an agent-subject frame that is no JSON object", own, []byte(`"for the session"`), withheldFrameUnread},
		{"a Dispatch event whose project and issue key disagree", own, routed(t, contradictory, own, ""), withheldDispatchProjectUnread},
		{"a Dispatch event naming neither", own, routed(t, apiEvent("", "comment.created", comment("", "no project")), own, ""), withheldDispatchProjectUnread},
	}
	for _, row := range rows {
		msg := bus.SessionMessage{Subject: row.subject, Data: row.data}
		for _, verdict := range []struct {
			name    string
			copied  *privateProjects
			session string
			want    frameAction
		}{
			{"a token naming only INFRA, PRIV private", listedCopy("PRIV"), payloadSession, frameDrop},
			{"a token naming only INFRA, no list", newPrivateProjects(nil, logging.New("test")), payloadSession, frameGiveBack},
			{"a token naming only INFRA, PRIV public (control)", listedCopy(), payloadSession, framePass},
			{"a token naming PRIV (control)", listedCopy("PRIV"), "ses_priv_name", framePass},
			{"a service session (control)", listedCopy("PRIV"), "ses_service", framePass},
		} {
			got := (&sessionRelays{sessions: rig.deps.sessions, private: verdict.copied}).privateWithholds(verdict.session, msg)
			if got.action != verdict.want || (verdict.want == frameDrop && got.reason != row.reason) {
				t.Errorf("%s, %s: action %d (%q), want %d (%q)", row.name, verdict.name, got.action, got.reason, verdict.want, row.reason)
			}
		}
	}
	standIn := startSessionStandIn(t, rig.url, payloadSession, answerDone)
	requireStatus(t, rig.subscribe(t, rig.namedToken(payloadSession, "INFRA"), payloadSession, infraEvent), http.StatusOK, "the INFRA session's registration")
	rig.makePrivate(t, "PRIV")
	refused := outcomeCounts{outcomeSeries(outcomeRefused): float64(len(rows)), refusalSeries(metrics.Other): 0}
	withheld := map[string]int64{}
	for _, row := range rows {
		if _, err := rig.harness.client.JS().Publish(row.subject, row.data); err != nil {
			t.Fatalf("store %s on %s: %v", row.name, row.subject, err)
		}
		refused[refusalSeries(row.reason)]++
		withheld[row.reason]++
	}
	marker, _ := rig.storeEvent(t, infraEvent)
	standIn.noneBefore(t, marker)
	requireCounts(t, rig.met, refused)
	for reason, count := range withheld {
		if got := rig.withheld(t, reason); got != count {
			t.Errorf("envoy_private_frames_withheld_total{reason=%q} = %d, want %d", reason, got, count)
		}
	}
}

// While the private rule may hide anything from a token naming only INFRA, a send to a session no
// session store holds whose Legion agent registry entry cannot be read - the registry not open, its
// read failing, or its read refused by the reader's NATS grant - is the retryable 503 with
// Retry-After: 1 whose error names no cause, whatever the read's failure, and nothing is stored,
// handed off or woken. The controls answer as without the entry: the 404 of a session nobody
// knows, with its wake reported, on the shared bearer and for the INFRA token while PRIV is public.
func TestASendHeldToThePrivateRuleIsRetriedWhileTheTargetsLegionEntryCannotBeRead(t *testing.T) {
	t.Parallel()
	const target = "ses_unreadable_legion_target"
	body := fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"for the agent"}`, target, privIntruder)
	for _, registry := range []struct {
		name string
		open func(t *testing.T, rig *privateRig) *legionAgentRegistry
	}{
		{"the registry is not open", func(*testing.T, *privateRig) *legionAgentRegistry { return newLegionAgentRegistry(nil) }},
		{"the registry's read fails", func(t *testing.T, rig *privateRig) *legionAgentRegistry {
			conn := testnats.Connect(t, rig.url)
			store, err := legionagents.Open(t.Context(), conn, legionagents.WithReplicas(1))
			if err != nil {
				t.Fatalf("open the legion agent registry: %v", err)
			}
			conn.Close()
			return newLegionAgentRegistry(store)
		}},
		{"the registry's read is refused", func(t *testing.T, _ *privateRig) *legionAgentRegistry {
			adminSeed, adminPublic := testnats.User(t)
			readerSeed, readerPublic := testnats.User(t)
			_, uri := testnats.StartConfig(t, testnats.GrantedUsersConfig(
				testnats.StaticUser{NKey: adminPublic, Publish: []string{">"}, Subscribe: []string{">"}},
				testnats.StaticUser{NKey: readerPublic, Publish: []string{"$JS.API.INFO", "$JS.API.STREAM.INFO.KV_" + bus.LegionAgentBucket}, Subscribe: []string{"_INBOX.>"}},
			), []string{"-js"}, false)
			connect := func(seed string) *natsgo.Conn {
				client, err := bus.Connect([]string{uri}, bus.WithEnvironment(testnats.SeedOnly(seed)))
				if err != nil {
					t.Fatalf("connect: %v", err)
				}
				t.Cleanup(client.Close)
				return client.Connection()
			}
			if _, err := legionagents.Open(t.Context(), connect(adminSeed), legionagents.WithReplicas(1)); err != nil {
				t.Fatalf("create the legion agent registry: %v", err)
			}
			store, err := legionagents.Open(t.Context(), connect(readerSeed), legionagents.WithReplicas(1))
			if err != nil {
				t.Fatalf("open the legion agent registry on a connection whose grant refuses its reads: %v", err)
			}
			return newLegionAgentRegistry(store)
		}},
	} {
		setUp := func(t *testing.T, private bool) *privateRig {
			t.Helper()
			rig := newPrivateRig(t)
			agents := registry.open(t, rig)
			rig.deps.legionAgents = agents
			rig.deps.handoff = &legionHandoff{client: rig.deps.client, registry: rig.deps.registry, sessions: rig.deps.sessions, agents: agents, logger: logging.New("test")}
			rig.deps.delivery.handoff = rig.deps.handoff
			requireStatus(t, rig.subscribe(t, rig.namedToken(privIntruder, "INFRA"), privIntruder), http.StatusOK, "the INFRA session's registration")
			if private {
				rig.makePrivate(t, "PRIV")
			}
			return rig
		}
		fallsBack := func(t *testing.T, rig *privateRig, answer *httptest.ResponseRecorder) {
			t.Helper()
			requireStatus(t, answer, http.StatusNotFound, "the send to a session nobody knows")
			awaitWake(t, rig.wakes, wakeKindAgent, target)
		}
		t.Run(registry.name, func(t *testing.T) {
			t.Parallel()
			t.Run("private", func(t *testing.T) {
				t.Parallel()
				rig := setUp(t, true)
				answer := rig.call(t, http.MethodPost, rig.namedToken(privIntruder, "INFRA"), sendRoute, body)
				requireStatus(t, answer, http.StatusServiceUnavailable, "the INFRA token's send")
				if answer.Header().Get("Retry-After") != "1" {
					t.Errorf("the send's Retry-After is %q, want 1", answer.Header().Get("Retry-After"))
				}
				var refusal listenerwire.APIError
				if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil || refusal.Error != busUnansweredPrefix+": "+errLegionEntryUnread.Error() {
					t.Errorf("the send's error is %s (%v), want the unreadable entry's alone, naming no cause", answer.Body.String(), err)
				}
				if storedOn(t, rig, target) {
					t.Errorf("the refused send stored a message on %s", contracts.LegacyAgentSubject(target))
				}
				requireNoWake(t, rig.deps.wakes, rig.wakes, wakeKindAgent, target)
			})
			t.Run("public (control)", func(t *testing.T) {
				t.Parallel()
				rig := setUp(t, false)
				fallsBack(t, rig, rig.call(t, http.MethodPost, rig.namedToken(privIntruder, "INFRA"), sendRoute, body))
			})
			t.Run("the shared bearer (control)", func(t *testing.T) {
				t.Parallel()
				rig := setUp(t, true)
				fallsBack(t, rig, rig.callShared(t, http.MethodPost, sendRoute, body))
			})
		})
	}
}

// privateProjectsRequests counts the requests of the private-projects bucket the server's trace
// shows connection cid sent, refused or not.
func privateProjectsRequests(trace string, cid uint64) int {
	connection, stream := fmt.Sprintf(" cid:%d ", cid), "KV_"+bus.PrivateProjectsBucket
	count := 0
	for line := range strings.SplitSeq(trace, "\n") {
		if strings.Contains(line, connection) && strings.Contains(line, "[PUB $JS.API.") && strings.Contains(line, stream) {
			count++
		}
	}
	return count
}

// A listener that connects as a static NATS user reads no project as private and asks the server
// nothing: the server's trace shows no request of the bucket from its connection. Control: a copy
// on the same connection that is not static asks, and the trace shows its request.
func TestAStaticUsersCopyAsksTheServerNothing(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	server := testnats.StartNkeyGranted(t, public, ">")
	client, err := bus.Connect([]string{server.URL}, bus.WithEnvironment(testnats.SeedOnly(seed)))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	cid, err := conn.GetClientID()
	if err != nil {
		t.Fatal(err)
	}
	static := newPrivateProjects(func() *natsgo.Conn { return conn }, logging.New("test"))
	static.static = true
	static.refresh(t.Context())
	if projects, ok := static.current(); !ok || len(projects) != 0 {
		t.Errorf("the static user's copy reads %v (%t), want no project private", projects, ok)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	if got := privateProjectsRequests(server.Log(), cid); got != 0 {
		t.Errorf("the static user's copy sent %d requests of the bucket, want none", got)
	}
	reader := newPrivateProjects(func() *natsgo.Conn { return conn }, logging.New("test"))
	reader.refresh(t.Context())
	testwait.Eventually(t, "the control's request in the server's trace", func() bool {
		return privateProjectsRequests(server.Log(), cid) > 0
	})
}

// A copy whose read the server refused asks again on the same connection only once
// privateProjectsRefusalBackoff, a minute, has passed: the server's trace shows one refused read,
// still one a second short of the minute, and two past it.
func TestARefusedReadOfThePrivateProjectsIsAskedAgainOnlyAfterAMinute(t *testing.T) {
	t.Parallel()
	if privateProjectsRefusalBackoff != time.Minute {
		t.Fatalf("privateProjectsRefusalBackoff = %s, want a minute", privateProjectsRefusalBackoff)
	}
	seed, public := testnats.User(t)
	server := testnats.StartNkeyGranted(t, public, "_INBOX.>")
	client, err := bus.Connect([]string{server.URL}, bus.WithEnvironment(testnats.SeedOnly(seed)))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	cid, err := conn.GetClientID()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	copied := newPrivateProjects(func() *natsgo.Conn { return conn }, logging.New("test"))
	copied.now = func() time.Time { return now }
	refused := func() int { return refusedBucketReads(server.Log(), cid, bus.PrivateProjectsBucket) }
	copied.refresh(t.Context())
	testwait.Eventually(t, "the first refused read in the server's trace", func() bool { return refused() >= 1 })
	if got := refused(); got != 1 {
		t.Fatalf("the first read was refused %d times, want once", got)
	}
	if projects, ok := copied.current(); ok {
		t.Errorf("the refused copy acts on %v, want no list", projects)
	}
	now = now.Add(privateProjectsRefusalBackoff - time.Second)
	copied.refresh(t.Context())
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	if got := refused(); got != 1 {
		t.Errorf("a second short of the minute the server refused %d reads, want 1", got)
	}
	now = now.Add(2 * time.Second)
	before := refused()
	copied.refresh(t.Context())
	testwait.Eventually(t, "a refused read past the minute", func() bool { return refused() > before })
	if got := refused(); got != 2 {
		t.Errorf("past the minute the server refused %d reads in all, want 2", got)
	}
}
