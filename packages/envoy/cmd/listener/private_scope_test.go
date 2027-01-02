package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func listedCopy(projects ...string) *privateProjects {
	copied := newPrivateProjects(nil, logging.New("test"))
	copied.recordRead(projects, "", copied.now())
	return copied
}

func unlistedCopy() *privateProjects {
	copied := newPrivateProjects(nil, logging.New("test"))
	copied.unlist()
	return copied
}

// unlist leaves p as after a read that was answered with no list, by a missing bucket or a refused grant. A p that
// was never read is another state: until its first answered read, all mail that names a project waits.
func (p *privateProjects) unlist() { p.view.Store(&privateProjectsView{login: p.login()}) }

func (p *privateProjects) recordRead(projects []string, none string, asked time.Time) {
	switched := make(map[string]time.Time, len(projects))
	for _, project := range projects {
		switched[project] = asked.Add(-time.Hour)
	}
	p.recordView(&privateProjectsView{projects: projects, switched: switched, readAt: asked, login: p.login(), known: true}, none)
}

func rawPut(t *testing.T, rig *privateRig, bucket, key string, fields map[string]any) {
	t.Helper()
	putFields(t, rig.harness.client.JS(), bucket, key, fields)
}

func putFields(t *testing.T, js natsgo.JetStreamContext, bucket, key string, fields map[string]any) {
	t.Helper()
	kv, err := js.KeyValue(bucket)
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

func rewriteWithout(t *testing.T, js natsgo.JetStreamContext, bucket, key string, drop ...string) {
	t.Helper()
	kv, err := js.KeyValue(bucket)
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
	putFields(t, js, bucket, key, fields)
}

func registerScoped(t *testing.T, known *session.KnownSessions, principal string, projects []string, sessionIDs ...string) {
	t.Helper()
	registerScope(t, known, session.NewKnownScope(principal, session.TokenProjects{Named: projects}), sessionIDs...)
}

func registerScope(t *testing.T, known *session.KnownSessions, scope *session.KnownScope, sessionIDs ...string) {
	t.Helper()
	principal, projects := scope.Principal(), scope.Projects()
	for _, sessionID := range sessionIDs {
		admission, err := known.AdmitRegistration(testwait.Context(t), sessionID, principal, nil, nil)
		if err != nil {
			t.Fatalf("admit %s: %v", sessionID, err)
		}
		if err := known.RecordRegistrationWithin(testwait.Context(t), admission, session.KnownSession{SessionID: sessionID, Principal: principal, Scope: scope}, nil); err != nil {
			t.Fatalf("record %s: %v", sessionID, err)
		}
		testwait.Eventually(t, "the copy of "+sessionID+"'s record", func() bool {
			record, recorded := known.Get(sessionID)
			return recorded && record.ScopeRecorded() && slices.Equal(record.ScopeProjects(), projects)
		})
	}
}

func storedOn(t *testing.T, rig *privateRig, sessionID string) bool {
	t.Helper()
	_, err := rig.harness.client.JS().GetLastMsg(bus.Stream, contracts.LegacyAgentSubject(sessionID))
	if err != nil && !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Fatalf("read the stream's last message on %s: %v", contracts.LegacyAgentSubject(sessionID), err)
	}
	return err == nil
}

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
		{"a registration without a token", private, "ses_service", privEvent, nil, frameDrop},
		{"a registration without a token, a public project's frame", private, "ses_service", infraEvent, nil, framePass},
	} {
		m := &sessionRelays{sessions: rig.deps.sessions, private: row.copied}
		if got := m.privateWithholds(row.session, bus.SessionMessage{Subject: row.subject, Data: row.data}); got.action != row.want {
			t.Errorf("%s: action %d (%q), want %d", row.name, got.action, got.reason, row.want)
		}
	}
	if err := rig.deps.sessions.Put("ses_unrecorded", session.SessionEntry{MachineID: "test-machine", Projects: []string{"INFRA"}, BrokerToken: true, ProjectsCheckedAt: time.Now().UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the registry's copy of the next registration", func() bool {
		entry, err := rig.deps.sessions.Get("ses_unrecorded")
		return err == nil && entry.BrokerToken
	})
	m := &sessionRelays{sessions: rig.deps.sessions, private: private}
	if got := m.privateWithholds("ses_unrecorded", bus.SessionMessage{Subject: privEvent, Data: nil}); got.action != frameDrop {
		t.Errorf("after a registration with a token naming INFRA: action %d (%q), want a drop", got.action, got.reason)
	}
}

func TestMailProjectConfirmationAgeDoesNotHideARegisteredSession(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		checkedAt int64
	}{
		{"no confirmation", 0},
		{"expired confirmation", time.Now().Add(-10 * time.Minute).UnixMilli()},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			rig.ownedPrivRole(t)
			rig.makePrivate(t, "PRIV")
			rig.makePrivate(t, "OTHER")
			entry, err := rig.deps.sessions.Get(privOwner)
			if err != nil {
				t.Fatal(err)
			}
			entry.ProjectsCheckedAt = row.checkedAt
			if err := rig.deps.sessions.Put(privOwner, entry); err != nil {
				t.Fatal(err)
			}
			testwait.Eventually(t, "the registry's copy of the old project confirmation", func() bool {
				entry, err := rig.deps.sessions.Get(privOwner)
				return err == nil && entry.ProjectsCheckedAt == row.checkedAt
			})
			relays := &sessionRelays{sessions: rig.deps.sessions, private: rig.private}
			for _, frame := range []struct {
				subject string
				want    frameAction
			}{
				{privEvent, frameGiveBack},
				{infraEvent, framePass},
			} {
				if verdict := relays.privateWithholds(privOwner, bus.SessionMessage{Subject: frame.subject}); verdict.action != frame.want {
					t.Errorf("%s: action %d (%q), want %d", frame.subject, verdict.action, verdict.reason, frame.want)
				}
			}
			outsider := rig.namedToken(privIntruder, "INFRA")
			requireStatus(t, rig.sendTo(t, outsider, privOwner), http.StatusNotFound, "the outsider's send")
			if storedOn(t, rig, privOwner) {
				t.Error("the outsider's refused send stored a message")
			}
			member := rig.personToken(privIntruder, "INFRA", "PRIV")
			call := func(method, path, body string) *httptest.ResponseRecorder {
				return rig.call(t, method, member, path, body)
			}
			if _, shown := listed(t, call(http.MethodGet, "/v1/sessions", ""))[privOwner]; !shown {
				t.Error("the member's session list hid the registered session")
			}
			if _, shown := readInterestRows(t, call(http.MethodGet, "/v1/interests/", ""), "/v1/interests/")[privOwner]; !shown {
				t.Error("the member's interest list hid the registered session")
			}
			for _, path := range []string{"/v1/registry/" + privOwner, "/v1/interests/" + privOwner, "/v1/roles/" + privRole} {
				requireStatus(t, call(http.MethodGet, path, ""), http.StatusOK, "the member's read of "+path)
			}
			requireStatus(t, rig.sendTo(t, member, privOwner), http.StatusOK, "the member's send")
			if !storedOn(t, rig, privOwner) {
				t.Error("the member's send stored no message")
			}
		})
	}
}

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
		rewriteWithout(t, rig.harness.client.JS(), bus.KnownSessionBucket, privOwner, "scope")
		testwait.Eventually(t, "the copy of the record an earlier build wrote", func() bool {
			record, recorded := rig.deps.known.Get(privOwner)
			return recorded && !record.ScopeRecorded()
		})
		requireStatus(t, rig.callShared(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(live, "epoch-1", privTopic)), http.StatusOK, "the live session's registration")
		rewriteWithout(t, rig.harness.client.JS(), bus.SessionBucket, live, "broker_token", "credential_at")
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
	t.Run("Dispatch account (control)", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		reached(t, rig, func(method, path, body string) *httptest.ResponseRecorder {
			return rig.callDispatch(t, method, path, body)
		})
	})
}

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
	t.Run("the shared bearer", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		answer := rig.callShared(t, http.MethodGet, paths[0], "")
		requireStatus(t, answer, http.StatusServiceUnavailable, "GET "+paths[0])
		if answer.Header().Get("Retry-After") != "1" {
			t.Errorf("GET %s: Retry-After %q, want 1", paths[0], answer.Header().Get("Retry-After"))
		}
		requireStatus(t, rig.callDispatch(t, http.MethodGet, paths[0], ""), http.StatusOK, "Dispatch's read")
	})
}

func TestAStoppedSessionIsJudgedByOneRegistrationsScope(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	hold := &privateHold{allowed: []string{"INFRA"}, source: listedCopy("PRIV")}
	entry := func(projects ...string) session.SessionEntry {
		return session.SessionEntry{MachineID: "test-machine", Projects: projects, BrokerToken: true, UpdatedAt: 2_000, CredentialAt: 2_000}
	}
	record := func(lastSeen int64, projects ...string) session.KnownSession {
		return session.KnownSession{Principal: "p", PrincipalRecorded: true, Scope: session.NewKnownScope("p", session.TokenProjects{Named: projects}), LastSeen: lastSeen}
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
		{"a legacy entry with no machine naming PRIV after a record naming PUB", session.SessionEntry{Projects: []string{"PRIV"}, BrokerToken: true, UpdatedAt: 2_000, CredentialAt: 2_000}, record(1_000, "PUB"), true, true},
		{"a legacy entry with a machine and no registration time naming PRIV under a record naming PUB", session.SessionEntry{MachineID: "other-machine", Projects: []string{"PRIV"}, BrokerToken: true}, record(1_000, "PUB"), true, true},
		{"the entry alone naming PRIV", entry("PRIV"), session.KnownSession{}, false, true},
		{"the record alone naming PRIV", session.SessionEntry{}, record(1_000, "PRIV"), true, true},
		{"the record alone naming PUB (control)", session.SessionEntry{}, record(1_000, "PUB"), true, false},
		{"a record no registration of this build scoped", session.SessionEntry{}, session.KnownSession{Principal: "p", PrincipalRecorded: true, LastSeen: 1_000}, true, true},
	} {
		scopes, held, err := stoppedScopes(rig.deps.known.Look(), row.entry, row.record, row.recorded)
		if err != nil || !held {
			t.Errorf("%s: stoppedScopes answered held %t, %v", row.name, held, err)
			continue
		}
		if hidden, err := hold.hidesScope(scopes...); err != nil || hidden != row.hidden {
			t.Errorf("%s: hidden %t, %v; want %t", row.name, hidden, err, row.hidden)
		}
	}
	if _, held, err := stoppedScopes(rig.deps.known.Look(), session.SessionEntry{}, session.KnownSession{}, false); err != nil || held {
		t.Errorf("a session neither store holds: held %t, %v; want neither", held, err)
	}
	if _, _, err := stoppedScopes((*session.KnownSessions)(nil).Look(), entry("PUB"), session.KnownSession{}, false); !errors.Is(err, session.ErrKnownSessionsUnavailable) {
		t.Errorf("a store that does not answer: %v, want ErrKnownSessionsUnavailable", err)
	}
}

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
		{"a registration without a token claimed with a token naming PRIV (control)", shared, func(rig *privateRig) *httptest.ResponseRecorder {
			return rig.claimAs(t, rig.personToken(privIntruder, "INFRA", "PRIV"), privIntruder, "lead-reviewer")
		}, false},
		{"a registration without a token claimed on the shared bearer", shared, sharedClaim, true},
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
				rig.awaitWithheld(t, withheldPrivateProject, 1, "PRIV's event")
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

func TestAFailedReadOfAPrivateIssuesAgentsReadsAsNoAgentToAnOutsider(t *testing.T) {
	t.Parallel()
	architect := func(sessionID, issue string) legionagents.Entry {
		entry := legionAgentEntry(sessionID, issue, "architect")
		entry.LegionProject, entry.RoleToken = "priv", legionclaim.RoleToken("priv", issue, "architect")
		return entry
	}
	faulty, sibling := architect("ses_priv_faulty", "PRIV-7"), architect("ses_priv_sibling", "PRIV-7")
	noAgent := architect("ses_priv_nobody", "PRIV-8")
	rig := newPrivateRig(t)
	agents := withLegionAgent(t, rig.deps, faulty)
	var logs logtest.Buffer
	rig.deps.handoff.logger = logging.NewWithWriter("test-machine", &logs)
	putLegionAgent(t, agents, sibling)
	stateAnswering(t, agents, "priv", true)
	outsider, insider := rig.namedToken(privIntruder, "INFRA"), rig.namedToken(privOwner, "PRIV")
	requireStatus(t, rig.subscribe(t, outsider, privIntruder), http.StatusOK, "the INFRA session's registration")
	requireStatus(t, rig.subscribe(t, insider, privOwner), http.StatusOK, "the PRIV session's registration")
	rig.makePrivate(t, "PRIV")
	raw, err := rig.harness.client.JS().KeyValue(bus.LegionAgentBucket)
	if err != nil {
		t.Fatalf("open the legion agent bucket: %v", err)
	}

	ended := kvwatchtest.StartEndedWatches(t, rig.deps.client.Conn.ConnectedUrl(), bus.LegionAgentBucket)
	unanswered := testnats.StartUnansweredRelayOn(t, ended, "$JS.API.STREAM.INFO.KV_"+bus.LegionAgentBucket)
	unread := kvwatchtest.StartUnreadKeys(t, unanswered.URL(), bus.LegionAgentBucket)
	conn := testnats.Connect(t, unread.URL())
	t.Cleanup(conn.Close)
	if err := agents.Reopen(testwait.Context(t), conn); err != nil {
		t.Fatalf("open the registry through the relays: %v", err)
	}

	type ask func(t *testing.T, token string, of legionagents.Entry) *httptest.ResponseRecorder
	get := func(path func(legionagents.Entry) string) ask {
		return func(t *testing.T, token string, of legionagents.Entry) *httptest.ResponseRecorder {
			return rig.call(t, http.MethodGet, token, path(of), "")
		}
	}
	byIssue := get(func(of legionagents.Entry) string { return "/v1/legion/agents?issue=" + of.Issue })
	byRole := get(func(of legionagents.Entry) string { return "/v1/legion/agents/roles/" + of.RoleToken })
	bySession := get(func(of legionagents.Entry) string { return "/v1/legion/agents/sessions/" + of.SessionID })
	lookup := get(func(of legionagents.Entry) string { return "/v1/registry/" + of.SessionID })
	post := func(route, body string, target func(legionagents.Entry) string) ask {
		return func(t *testing.T, token string, of legionagents.Entry) *httptest.ResponseRecorder {
			source := privIntruder
			if token == insider {
				source = privOwner
			}
			return rig.call(t, http.MethodPost, token, route, fmt.Sprintf(body, target(of), source))
		}
	}
	send := post(sendRoute, `{"target_session":%q,"source_session":%q,"message":"for the architect"}`, func(of legionagents.Entry) string { return of.SessionID })
	publish := post("/v1/messages/publish", `{"topic":%q,"source_session":%q,"source":"agent","message":"for the architect"}`, func(of legionagents.Entry) string { return contracts.RoleTopicPrefix + of.RoleToken })

	routes := []struct {
		name string
		ask  ask
	}{
		{"the issue read", byIssue}, {"the role read", byRole}, {"the session read", bySession},
		{"the session lookup", lookup}, {"the send", send}, {"the publish to the role", publish},
	}
	requests := func(ask ask, token string, of legionagents.Entry) uint64 {
		before := conn.Stats().OutMsgs
		ask(t, token, of)
		return conn.Stats().OutMsgs - before
	}
	outsiders := make([]uint64, len(routes))
	for i, route := range routes {
		none := requests(route.ask, outsider, noAgent)
		if outsiders[i] = requests(route.ask, outsider, sibling); outsiders[i] != none {
			t.Errorf("%s of an outsider costs the registry %d requests, want the %d of an issue with no agent", route.name, outsiders[i], none)
		}
	}
	for i, route := range routes {
		if own := requests(route.ask, insider, sibling); own <= outsiders[i] {
			t.Errorf("%s of a caller of the project costs the registry %d requests and an outsider's %d, so the count shows nothing", route.name, own, outsiders[i])
		}
	}

	issueKey, roleKey, sessionKey := "issue.PRIV-7."+faulty.SessionID, "role."+faulty.RoleToken+"."+faulty.SessionID, "session."+faulty.SessionID
	unreadable := func(t *testing.T, key string) func() bool {
		var reads atomic.Int64
		unread.Miss(key, -1)
		unread.Before(func(read string, _ int) {
			if read == key {
				reads.Add(1)
			}
		})
		t.Cleanup(func() { unread.Miss(key, 0) })
		return func() bool { return reads.Load() > 0 }
	}
	undecodable := func(t *testing.T, key string) func() bool {
		held, err := raw.Get(key)
		if err != nil {
			t.Fatalf("read %s: %v", key, err)
		}
		if _, err := raw.Put(key, []byte(`{"session_id":`)); err != nil {
			t.Fatalf("break %s: %v", key, err)
		}
		t.Cleanup(func() {
			if _, err := raw.Put(key, held.Value()); err != nil {
				t.Errorf("restore %s: %v", key, err)
			}
		})
		return func() bool { return true }
	}
	timedOut := func(t *testing.T, _ string) func() bool {
		unanswered.Arm(1000)
		t.Cleanup(func() { unanswered.Arm(0) })
		return func() bool { return true }
	}
	for _, row := range []struct {
		name, key string
		ask       ask
		asked     legionagents.Entry
		fault     func(t *testing.T, key string) func() bool
		insider   int
	}{
		{"the issue read, a record not read", issueKey, byIssue, sibling, unreadable, http.StatusOK},
		{"the role read, a record not read", roleKey, byRole, sibling, unreadable, http.StatusOK},
		{"the session read, its role's other record not read", roleKey, bySession, sibling, unreadable, http.StatusOK},
		{"the issue read, a record that does not decode", issueKey, byIssue, sibling, undecodable, http.StatusInternalServerError},
		{"the role read, a record that does not decode", roleKey, byRole, sibling, undecodable, http.StatusInternalServerError},
		{"the session read, its role's other record does not decode", roleKey, bySession, sibling, undecodable, http.StatusInternalServerError},
		{"the session read, its own record does not decode", sessionKey, bySession, faulty, undecodable, http.StatusInternalServerError},
		{"the session lookup, the role's other record does not decode", roleKey, lookup, sibling, undecodable, http.StatusNotFound},
		{"the publish to the role, a record that does not decode", roleKey, publish, sibling, undecodable, http.StatusAccepted},
		{"the send, the role's other record does not decode", roleKey, send, sibling, undecodable, http.StatusOK},
		{"the send, the agent's own record does not decode", sessionKey, send, faulty, undecodable, http.StatusNotFound},
		{"the issue read, no answer", "", byIssue, sibling, timedOut, http.StatusServiceUnavailable},
		{"the role read, no answer", "", byRole, sibling, timedOut, http.StatusServiceUnavailable},
		{"the session read, no answer", "", bySession, sibling, timedOut, http.StatusServiceUnavailable},
		{"the send, no answer to a list", "", send, sibling, timedOut, http.StatusOK},
	} {
		t.Run(row.name, func(t *testing.T) {
			none := row.ask(t, outsider, noAgent)
			met := row.fault(t, row.key)
			if own := row.ask(t, insider, row.asked); own.Code != row.insider || !met() {
				t.Errorf("a caller of the project answers %d %s, want %d and a read that met the fault", own.Code, own.Body.String(), row.insider)
			}
			logged := logs.Len()
			answer := row.ask(t, outsider, row.asked)
			if warned := strings.Contains(logs.String()[logged:], "registry entry that does not decode"); warned != (row.name == "the send, the agent's own record does not decode") {
				t.Errorf("an outsider's %s: warned of a record that does not decode: %t, want it of the send alone", row.name, warned)
			}
			want := strings.NewReplacer(noAgent.SessionID, row.asked.SessionID, noAgent.RoleToken, row.asked.RoleToken).Replace(none.Body.String())
			if answer.Code != none.Code || answer.Body.String() != want {
				t.Errorf("an outsider answers %d %s, want the answer of an issue with no agent, %d %s", answer.Code, answer.Body.String(), none.Code, want)
			}
		})
	}
}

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
	t.Run("Dispatch account (control)", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		shows(t, func(path string) *httptest.ResponseRecorder { return rig.callDispatch(t, http.MethodGet, path, "") })
	})
}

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
	t.Run("Dispatch account (control)", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		names(t, func(method, path, body string) *httptest.ResponseRecorder {
			return rig.callDispatch(t, method, path, body)
		}, rig)
	})
}

func TestAFrameTheReadersCannotPlaceIsWithheldWhileAPrivateProjectIsUnnamed(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	for id, entry := range map[string]session.SessionEntry{
		payloadSession:    {MachineID: "test-machine", Projects: []string{"INFRA"}, BrokerToken: true, ProjectsCheckedAt: time.Now().UnixMilli()},
		"ses_priv_name":   {MachineID: "test-machine", Projects: []string{"INFRA", "PRIV"}, BrokerToken: true, ProjectsCheckedAt: time.Now().UnixMilli()},
		"ses_service":     {MachineID: "test-machine", Projects: []string{}},
		"ses_unconfirmed": {MachineID: "test-machine", Projects: []string{"INFRA", "PRIV"}, BrokerToken: true},
		"ses_stale":       {MachineID: "test-machine", Projects: []string{"INFRA", "PRIV"}, BrokerToken: true, ProjectsCheckedAt: time.Now().Add(-10 * time.Minute).UnixMilli()},
	} {
		if err := rig.deps.sessions.Put(id, entry); err != nil {
			t.Fatal(err)
		}
	}
	own := contracts.LegacyAgentSubject(payloadSession)
	rows := []struct {
		name    string
		subject string
		data    []byte
		reason  string
	}{
		{"a topic under two keys", infraEvent, []byte(`{"topic":"` + infraEvent + `","Topic":"` + privEvent + `"}`), withheldAmbiguousKey},
		{"a __proto__ key", infraEvent, []byte(`{"__proto__":{"topic":"` + privEvent + `"},"topic":"` + infraEvent + `"}`), withheldPrototypeKey},
		{"an agent-subject frame that is no JSON object", own, []byte(`"for the session"`), withheldFrameUnread},
		{"a Dispatch event whose project and issue key disagree", own, dispatchFrame(t, "a Dispatch event of PRIV whose issue key is INFRA's"), withheldDispatchProjectUnread},
		{"a Dispatch event naming neither", own, dispatchFrame(t, "a Dispatch event naming neither a project nor an issue"), withheldDispatchProjectUnread},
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
			{"a token naming only INFRA, no list", unlistedCopy(), payloadSession, frameGiveBack},
			{"a token naming only INFRA, PRIV public (control)", listedCopy(), payloadSession, framePass},
			{"a token naming PRIV (control)", listedCopy("PRIV"), "ses_priv_name", framePass},
			{"a session without a token", listedCopy("PRIV"), "ses_service", frameDrop},
			{"a broker entry without project confirmation", listedCopy("PRIV"), "ses_unconfirmed", frameGiveBack},
			{"a broker entry whose project confirmation expired", listedCopy("PRIV"), "ses_stale", frameGiveBack},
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
	awaitCounts(t, rig.met, refused)
	for reason, count := range withheld {
		rig.awaitWithheld(t, reason, count, "the frames that no reader can place")
	}
}

func TestASendHeldToThePrivateRuleIsRetriedWhileTheTargetsLegionEntryCannotBeRead(t *testing.T) {
	t.Parallel()
	const target = "ses_unreadable_legion_target"
	body := fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"for the agent"}`, target, privIntruder)
	for _, registry := range []struct {
		name string
		code string
		open func(t *testing.T, rig *privateRig) *legionAgentRegistry
	}{
		{"the registry is not open", listenerwire.CodeLegionRegistryUnavailable, func(*testing.T, *privateRig) *legionAgentRegistry { return newLegionAgentRegistry(nil) }},
		{"the registry's read fails", listenerwire.CodeBusUnanswered, func(t *testing.T, rig *privateRig) *legionAgentRegistry {
			conn := testnats.Connect(t, rig.url)
			store, err := legionagents.Open(t.Context(), conn, legionagents.WithReplicas(1), legionagents.WithOpenWait(untilGiveUp(t)), legionagents.WithReadWait(untilGiveUp(t)))
			if err != nil {
				t.Fatalf("open the legion agent registry: %v", err)
			}
			conn.Close()
			return newLegionAgentRegistry(store)
		}},
		{"the registry's read is refused", listenerwire.CodeBusUnanswered, func(t *testing.T, _ *privateRig) *legionAgentRegistry {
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
			if _, err := legionagents.Open(t.Context(), connect(adminSeed), legionagents.WithReplicas(1), legionagents.WithOpenWait(untilGiveUp(t)), legionagents.WithReadWait(untilGiveUp(t))); err != nil {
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
				if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil || refusal.Error != busUnansweredPrefix+": "+errLegionEntryUnread.Error() || refusal.Code != registry.code {
					t.Errorf("the send answered %s (%v), want the unreadable entry's error alone, naming no cause, and code %q", answer.Body.String(), err, registry.code)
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
			t.Run("Dispatch account (control)", func(t *testing.T) {
				t.Parallel()
				rig := setUp(t, true)
				fallsBack(t, rig, rig.callDispatch(t, http.MethodPost, sendRoute, body))
			})
		})
	}
}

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

func TestARecordAllowsOnlyTheTopicsOfItsOwnProjects(t *testing.T) {
	t.Parallel()
	const team, infra, private = "notifications.team.authorization", contracts.DispatchRecordTopicPrefix + "INFRA.>", contracts.DispatchRecordTopicPrefix + "PRIV.>"
	const lane, two, pub = contracts.RoleTopicPrefix + "PRIV.reviewer", "notifications.github.acme.two.>", "notifications.github.acme.pub.>"
	const principal = "person:outside@example.com"
	topics := []string{team, infra, private, lane, two}
	scope := func(named, refused []string, brokerToken bool) *session.KnownScope {
		return session.NewKnownScope(principal, session.TokenProjects{Named: named, Refused: refused}).WithCredential(brokerToken)
	}
	both := []string{"INFRA", "PRIV"}
	listed := func() *listenerDeps { return &listenerDeps{privateProjects: listedCopy("PRIV")} }
	unread := func() *listenerDeps {
		return &listenerDeps{privateProjects: unlistedCopy()}
	}
	answers := func(projects ...string) func() *listenerDeps {
		return func() *listenerDeps {
			repositories := map[string]string{"INFRA": "acme/two", "PRIV": "acme/priv"}
			edge := &edgeRepositories{now: time.Now, answers: map[string]repositoryAnswer{}}
			for _, project := range projects {
				edge.answers[project] = repositoryAnswer{repositories: []string{repositories[project]}, readAt: time.Now()}
			}
			return &listenerDeps{repositories: edge}
		}
	}
	for _, row := range []struct {
		name         string
		deps         func() *listenerDeps
		scope        *session.KnownScope
		topics, want []string
	}{
		{"the record's projects hold the private one", listed, scope(both, nil, true), topics, topics},
		{"the record's projects do not", listed, scope([]string{"INFRA"}, nil, true), topics, []string{team, infra, two}},
		{"Dispatch refused the session's person the private one", listed, scope(both, []string{"PRIV"}, true), topics, []string{team, infra, two}},
		{"a session with no token of its own", listed, scope(nil, nil, false), topics, []string{team, infra, two}},
		{"a record with no scope", listed, nil, topics, nil},
		{"the private projects cannot be read", unread, scope([]string{"INFRA"}, nil, true), topics, []string{team, infra, two}},
		{"an edge, and a project of the record holds the repository", answers(both...), scope(both, nil, true), []string{two, pub}, []string{two}},
		{"an edge, and no project of the record holds it", answers(both...), scope([]string{"PRIV"}, nil, true), []string{two, pub}, nil},
		{"an edge that has no answer for one project of the record", answers("INFRA"), scope(both, nil, true), []string{two, pub}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			record := session.KnownSession{SessionID: "ses_judged_by_its_record", Principal: principal, PrincipalRecorded: true, Scope: row.scope}
			if got := row.deps().allowedByRecord(row.topics)(record); !slices.Equal(got, row.want) {
				t.Errorf("the record may name %v of %v, want %v", got, row.topics, row.want)
			}
		})
	}
}

func TestARecordIsJudgedByTheListOfPrivateProjectsAtEachLook(t *testing.T) {
	t.Parallel()
	infra, priv := contracts.DispatchRecordTopicPrefix+"INFRA.>", contracts.DispatchRecordTopicPrefix+"PRIV.>"
	const principal = "person:outside@example.com"
	record := session.KnownSession{SessionID: "ses_judged_at_each_look", Principal: principal, PrincipalRecorded: true,
		Scope: session.NewKnownScope(principal, session.TokenProjects{Named: []string{"INFRA"}}).WithCredential(true)}
	private := listedCopy()
	restored := (&listenerDeps{privateProjects: private}).restoredTopics(record.SessionID, []string{infra, priv}, session.KnownSession{}, nil, nil)
	for _, look := range []struct {
		private, want []string
	}{
		{nil, []string{infra, priv}},
		{[]string{"PRIV"}, []string{infra}},
	} {
		private.recordRead(look.private, "", private.now())
		if got := restored.Allowed(record); !slices.Equal(got, look.want) {
			t.Errorf("with %v private, the record may name %v, want %v", look.private, got, look.want)
		}
	}
}

func TestAHolderWithAKnownRevisionAndNoCachedRegistrationIsStillHidden(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	const holder = "ses_removed_registration"
	stamp := time.Now().UnixMilli()
	entry := session.SessionEntry{MachineID: "test-machine", Projects: []string{"PRIV"},
		BrokerToken: true, UpdatedAt: stamp, CredentialAt: stamp}
	if err := rig.deps.sessions.Put(holder, entry); err != nil {
		t.Fatal(err)
	}
	registerScoped(t, rig.deps.known, "named:PRIV:owner@example.com", []string{"PRIV"}, holder)
	bucket, err := rig.harness.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	if err := bucket.Delete(holder); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the removed registration's revision to remain without its cached entry", func() bool {
		_, revision, err := rig.deps.sessions.GetRevision(holder)
		return errors.Is(err, natsgo.ErrKeyNotFound) && revision != 0
	})
	read := session.SessionEntry{MachineID: "test-machine", UpdatedAt: stamp, CredentialAt: stamp}
	for _, row := range []struct {
		named  []string
		hidden bool
	}{{[]string{"INFRA"}, true}, {[]string{"INFRA", "PRIV"}, false}} {
		hold := &privateHold{allowed: row.named, source: listedCopy("PRIV")}
		if hidden, err := hold.hidesHolder(rig.deps.sessions, rig.deps.known, holder, read); err != nil || hidden != row.hidden {
			t.Errorf("a caller naming %v sees hidden %t (%v), want %t", row.named, hidden, err, row.hidden)
		}
	}
}
