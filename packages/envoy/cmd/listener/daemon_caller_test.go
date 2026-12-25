package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func daemonAnswer(project, person, jkt string) ciphertoken.Introspection {
	return ciphertoken.Introspection{
		Active:       true,
		Session:      "legion-daemon:" + project,
		Person:       person,
		ProjectScope: ciphertoken.ProjectScopeNamed,
		Projects:     []string{project},
		Scope:        ciphertoken.ScopeLegionStatus,
		ValidFor:     new(int64(8)),
		ClientID:     ciphertoken.ExchangeClientID,
		Thumbprint:   jkt,
	}
}

func unmarkedDaemonAnswer(project, person, jkt string) ciphertoken.Introspection {
	answer := daemonAnswer(project, person, jkt)
	answer.Scope = ""
	return answer
}

func notDaemonAnswers(jkt string) map[string]ciphertoken.Introspection {
	personScoped := daemonAnswer("EXAMPLE", "ada@example.com", jkt)
	personScoped.ProjectScope = ciphertoken.ProjectScopePerson
	otherProject := daemonAnswer("EXAMPLE", "ada@example.com", jkt)
	otherProject.Projects = []string{"OTHER"}
	noProject := daemonAnswer("", "ada@example.com", jkt)
	noProject.Projects = nil
	return map[string]ciphertoken.Introspection{
		"access-token-person-scoped-daemon-name":         personScoped,
		"access-token-daemon-name-other-project":         otherProject,
		"access-token-daemon-name-no-project":            noProject,
		"access-token-daemon-name-without-legion-status": unmarkedDaemonAnswer("EXAMPLE", "ada@example.com", jkt),
		"access-token-of-an-agent-session":               sessionAnswer("ses_daemon_bystander", "ada@example.com", jkt),
	}
}

func cleanStopPath(session string) string {
	return "/v1/sessions/" + session + "?if_not_registered_after=" + strconv.FormatInt(time.Now().Add(time.Minute).UnixMilli(), 10)
}

func TestADaemonsTokenMakesTheCleanStopOfAnotherSession(t *testing.T) {
	t.Parallel()
	rig := newBrokerRig(t)
	const daemonToken = "access-token-of-the-daemon"
	rig.broker.Says(daemonToken, daemonAnswer("EXAMPLE", "ada@example.com", rig.caller.JKT()))
	controls := notDaemonAnswers(rig.caller.JKT())
	for token, answer := range controls {
		rig.broker.Says(token, answer)
	}
	registered := func(session string) bool {
		t.Helper()
		_, err := rig.deps.sessions.RefreshFromLeader(context.Background(), session)
		return err == nil
	}
	refused := func(t *testing.T, answer *httptest.ResponseRecorder, what, session string) {
		t.Helper()
		if answer.Code != http.StatusForbidden {
			t.Fatalf("%s: status = %d, want 403; body = %s", what, answer.Code, answer.Body.String())
		}
		if !registered(session) {
			t.Fatalf("%s removed %s's registration, want it kept", what, session)
		}
	}

	t.Run("the daemon's clean stop removes another session's registration", func(t *testing.T) {
		const role = "ses_daemon_clean_stop"
		rig.register(t, role)
		answer := rig.call(t, rig.handler, http.MethodDelete, daemonToken, cleanStopPath(role), "")
		if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), `"deleted":true`) {
			t.Fatalf("the daemon's clean stop of %s: status = %d, body = %s; want 200 and the registration gone", role, answer.Code, answer.Body.String())
		}
		if registered(role) {
			t.Fatalf("the daemon's clean stop of %s answered deleted, and the registration is still there", role)
		}
	})

	t.Run("the daemon's unconditional delete of another session is refused", func(t *testing.T) {
		const role = "ses_daemon_unconditional"
		rig.register(t, role)
		refused(t, rig.call(t, rig.handler, http.MethodDelete, daemonToken, "/v1/sessions/"+role, ""), "an unconditional DELETE under the daemon's token", role)
		refused(t, rig.call(t, rig.handler, http.MethodDelete, daemonToken, "/v1/sessions/"+role+"?client_instance_id=4f1c2a9e8b7d6c5a", ""),
			"a DELETE naming a client instance alone under the daemon's token", role)
	})

	moment := func(ahead time.Duration) string {
		return strconv.FormatInt(time.Now().Add(ahead).UnixMilli(), 10)
	}
	t.Run("the daemon's stop dated just under five minutes ahead removes the registration", func(t *testing.T) {
		const role = "ses_daemon_near_moment"
		rig.register(t, role)
		answer := rig.call(t, rig.handler, http.MethodDelete, daemonToken, "/v1/sessions/"+role+"?if_not_registered_after="+moment(5*time.Minute-5*time.Second), "")
		if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), `"deleted":true`) || registered(role) {
			t.Fatalf("a clean stop dated 4m55s ahead under the daemon's token: status = %d, body = %s, still registered %v; want 200 and the registration gone",
				answer.Code, answer.Body.String(), registered(role))
		}
	})
	t.Run("the daemon's stop dated just over five minutes ahead is refused", func(t *testing.T) {
		const role = "ses_daemon_far_moment"
		rig.register(t, role)
		refused(t, rig.call(t, rig.handler, http.MethodDelete, daemonToken, "/v1/sessions/"+role+"?if_not_registered_after="+moment(5*time.Minute+5*time.Second), ""),
			"a clean stop dated 5m05s ahead under the daemon's token", role)
	})

	t.Run("the daemon's token removes no other session's interests", func(t *testing.T) {
		const role = "ses_daemon_interests"
		rig.register(t, role)
		answer := rig.call(t, rig.handler, http.MethodDelete, daemonToken, "/v1/interests/"+role, "")
		if answer.Code != http.StatusForbidden {
			t.Fatalf("DELETE /v1/interests/%s under the daemon's token: status = %d, want 403; body = %s", role, answer.Code, answer.Body.String())
		}
	})

	for token := range controls {
		t.Run("the clean stop under "+token+" is refused", func(t *testing.T) {
			role := "ses_daemon_control_" + id.New()
			rig.register(t, role)
			refused(t, rig.call(t, rig.handler, http.MethodDelete, token, cleanStopPath(role), ""), "the clean stop under "+token, role)
		})
	}
}

func TestARegistryWriteOfADaemonOfNoLegionProjectIsRefused(t *testing.T) {
	t.Parallel()
	logger := logging.NewWithWriter("test-machine", io.Discard)
	for project, want := range map[string]struct {
		refused bool
		project string
	}{
		"INFRA": {project: "infra"},
		"--":    {refused: true},
	} {
		caller := ciphertoken.Caller{Session: ciphertoken.LegionDaemonSessionPrefix + project, Person: "ada@example.com",
			Projects: []string{project}, ProjectScope: ciphertoken.ProjectScopeNamed, LegionStatus: true}
		request := httptest.NewRequest(http.MethodPut, "/v1/legion/projects/infra", nil)
		request = request.WithContext(withBrokerCaller(request.Context(), caller))
		if !daemonCaller(request) {
			t.Fatalf("the caller of project %q is no daemon's own; want daemonCaller to take it, so the rule below decides it", project)
		}
		refusal, writable := registryWriteRule(request, logger)
		if (refusal != "") != want.refused || writable != want.project {
			t.Errorf("the registry write of a daemon of project %q = refusal %q, project %q; want refused %t, project %q",
				project, refusal, writable, want.refused, want.project)
		}
	}
}

func TestTheSenderLimitDoesNotCountTheDaemonsNotices(t *testing.T) {
	t.Parallel()
	rig := newBrokerRig(t)
	const daemonToken = "access-token-of-the-publishing-daemon"
	rig.broker.Says(daemonToken, daemonAnswer("EXAMPLE", "ada@example.com", rig.caller.JKT()))
	controls := notDaemonAnswers(rig.caller.JKT())
	for token, answer := range controls {
		rig.broker.Says(token, answer)
	}
	publish := func(t *testing.T, token, topic string) limitedAnswer {
		t.Helper()
		body := messageJSON(t, map[string]any{"topic": topic, "message": countedMessage}, nil)
		return serveLimited(t, rig.handler, rig.logs.String, brokerTokenRequest(t, rig.caller, http.MethodPost, "/v1/messages/publish", token, body))
	}

	t.Run("the daemon's notices past the burst are each published and counted for nobody", func(t *testing.T) {
		rig.deps.senderLimit = newSenderLimit(4, 1, func() time.Time { return senderLimitStart })
		topic := "notifications.team.daemon-notices-" + id.New()
		for i := range 3 {
			notice := publish(t, daemonToken, topic)
			notice.requireStatus(t, "the daemon's notice "+strconv.Itoa(i+1), http.StatusOK)
			notice.requireUnnamed(t, "the daemon's notice "+strconv.Itoa(i+1))
		}
	})

	for token, answer := range controls {
		t.Run("a message under "+token+" is counted", func(t *testing.T) {
			rig.deps.senderLimit = newSenderLimit(4, 1, func() time.Time { return senderLimitStart })
			topic := "notifications.team.daemon-notices-control-" + id.New()
			first := publish(t, token, topic)
			first.requireStatus(t, "the first message under "+token, http.StatusOK)
			first.requireNamed(t, "the first message under "+token, answer.Session)
			publish(t, token, topic).requireRefused(t, "the next message under "+token, answer.Session, 4, 1, 15)
		})
	}
}

func TestOnlyTheProvedDaemonStampsItsTaskCards(t *testing.T) {
	t.Parallel()
	rig := newBrokerRig(t)
	rig.deps.confirmed = newConfirmedRecord(t)
	const (
		role        = "legion-example-example-42-implementer"
		holder      = "ses_daemon_task_holder"
		daemon      = "legion-daemon:EXAMPLE"
		daemonToken = "access-token-of-task-daemon"
		otherToken  = "access-token-of-other-daemon"
		agentToken  = "access-token-of-task-bystander"
		publishPath = "/v1/messages/publish"
		sendPath    = "/v1/messages/send"
	)
	rig.broker.Says(daemonToken, daemonAnswer("EXAMPLE", "ada@example.com", rig.caller.JKT()))
	rig.broker.Says(otherToken, daemonAnswer("OTHER", "ada@example.com", rig.caller.JKT()))
	rig.broker.Says(agentToken, sessionAnswer("ses_task_bystander", "ada@example.com", rig.caller.JKT()))
	claimRoleFor(t, rig.deps.registry, rig.deps.sessions, holder, role, nil)
	topic := contracts.RoleTopicPrefix + role
	subject := contracts.LegacyAgentSubject(holder)

	request := func(t *testing.T, token, path, key, deliveryID, claim, source string) *http.Request {
		t.Helper()
		const task = "implement the approved change"
		fields := map[string]any{
			"message": task, "source": source,
			"payload": fmt.Sprintf(`{"task":%q,"delivery_id":%q,"claim":%q,"generation":1}`, task, deliveryID, claim),
		}
		if path == publishPath {
			fields["topic"], fields["dedupe_key"] = topic, key
			fields["keep"], fields["handoff"] = false, false
		} else {
			fields["target_session"] = holder
		}
		body := messageJSON(t, fields, nil)
		req := brokerTokenRequest(t, rig.caller, http.MethodPost, path, token, body)
		req.Header.Set(listenerwire.ReadsHeader, listenerwire.ReadsKeyTaken)
		return req
	}

	var taskEventID, forgedRelayKey string
	for _, tc := range []struct {
		name, token, key, deliveryID, claim string
		wantTask, omitReads                 bool
	}{
		{name: "forged task payload", token: agentToken, key: "task-1", deliveryID: "task-1", claim: role},
		{name: "proved task publish", token: daemonToken, key: "task-1", deliveryID: "task-1", claim: role, wantTask: true},
		{name: "daemon for another project", token: otherToken, key: "task-2", deliveryID: "task-2", claim: role},
		{name: "claim differs from target", token: daemonToken, key: "task-3", deliveryID: "task-3", claim: "legion-example-example-42-tester"},
		{name: "missing delivery ID", token: daemonToken, key: "task-4", claim: role},
		{name: "ordinary daemon publish", token: daemonToken, key: "task-5", deliveryID: "task-5", claim: role, omitReads: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := request(t, tc.token, publishPath, tc.key, tc.deliveryID, tc.claim, "")
			if tc.omitReads {
				req.Header.Del(listenerwire.ReadsHeader)
			}
			answer := httptest.NewRecorder()
			rig.handler.ServeHTTP(answer, req)
			var published listenerwire.PublishResponse
			if err := json.Unmarshal(answer.Body.Bytes(), &published); err != nil || answer.Code != http.StatusOK ||
				published.Holder != holder || published.EventID == "" || published.Duplicate || published.DedupeKey != tc.key {
				t.Fatalf("publish: status %d body %s (%v); want a new forward to %s for key %s", answer.Code, answer.Body.String(), err, holder, tc.key)
			}
			stored, err := readStored(testwait.Context(t), rig.deps.client, subject)
			if err != nil {
				t.Fatal(err)
			}
			for _, frame := range stored {
				var item contracts.Envelope
				if err := json.Unmarshal(frame.Data, &item); err != nil {
					t.Fatal(err)
				}
				if item.EventID != published.EventID {
					continue
				}
				if tc.wantTask {
					if item.Source != "legion-task" || item.SourceSession != daemon || item.Topic != topic {
						t.Fatalf("stored task: source %q, source_session %q, topic %q; want legion-task from %s on %s", item.Source, item.SourceSession, item.Topic, daemon, topic)
					}
					if err := item.Validate(); err != nil {
						t.Fatalf("stored task does not satisfy the envelope contract: %v", err)
					}
					if forgedRelayKey == "" || item.DedupeKey == forgedRelayKey {
						t.Fatalf("stored task key %q is not isolated from the ordinary relay key %q", item.DedupeKey, forgedRelayKey)
					}
					taskEventID = item.EventID
				} else if item.Source != "agent" || item.SourceSession != "" {
					t.Fatalf("ordinary message was stamped: source %q, source_session %q", item.Source, item.SourceSession)
				} else if tc.key == "task-1" {
					forgedRelayKey = item.DedupeKey
				}
				return
			}
			t.Fatalf("the holder's stream does not contain event %s", published.EventID)
		})
	}

	t.Run("repeat of the proved task names its stored event and caller key", func(t *testing.T) {
		req := request(t, daemonToken, publishPath, "task-1", "task-1", role, "")
		answer := httptest.NewRecorder()
		rig.handler.ServeHTTP(answer, req)
		var repeated listenerwire.PublishResponse
		if err := json.Unmarshal(answer.Body.Bytes(), &repeated); err != nil || answer.Code != http.StatusOK ||
			repeated.Holder != holder || taskEventID == "" || repeated.EventID != taskEventID || !repeated.Duplicate ||
			repeated.DedupeKey != "task-1" || repeated.Source != "legion-task" {
			t.Fatalf("repeat: status %d body %s (%v); want duplicate of event %s for key task-1", answer.Code, answer.Body.String(), err, taskEventID)
		}
	})

	t.Run("caller cannot choose a listener-owned task key", func(t *testing.T) {
		req := request(t, agentToken, publishPath, "legion-task:task-1", "task-1", role, "")
		answer := httptest.NewRecorder()
		rig.handler.ServeHTTP(answer, req)
		requireRefusalNaming(t, "reserved task key", answer.Code, answer.Body.String(), http.StatusBadRequest, "dedupe_key")
	})

	for _, path := range []string{publishPath, sendPath} {
		for _, token := range []string{agentToken, daemonToken} {
			t.Run("explicit reserved source "+path+" "+token, func(t *testing.T) {
				req := request(t, token, path, "task-forged", "task-forged", role, "legion-task")
				answer := httptest.NewRecorder()
				rig.handler.ServeHTTP(answer, req)
				requireRefusalNaming(t, "explicit legion-task", answer.Code, answer.Body.String(), http.StatusBadRequest, "source")
			})
		}
	}
}

func TestOnlyTheProvedDaemonStampsItsUpdateAsks(t *testing.T) {
	t.Parallel()
	rig := newBrokerRig(t)
	rig.deps.confirmed = newConfirmedRecord(t)
	const (
		role        = "legion-example-example-43-implementer"
		holder      = "ses_daemon_update_holder"
		daemon      = "legion-daemon:EXAMPLE"
		daemonToken = "access-token-of-update-daemon"
		otherToken  = "access-token-of-other-update-daemon"
		agentToken  = "access-token-of-update-bystander"
		message     = "Answer the pod update."
	)
	rig.broker.Says(daemonToken, daemonAnswer("EXAMPLE", "ada@example.com", rig.caller.JKT()))
	rig.broker.Says(otherToken, daemonAnswer("OTHER", "ada@example.com", rig.caller.JKT()))
	rig.broker.Says(agentToken, sessionAnswer("ses_update_bystander", "ada@example.com", rig.caller.JKT()))
	claimRoleFor(t, rig.deps.registry, rig.deps.sessions, holder, role, nil)
	topic := contracts.RoleTopicPrefix + role
	subject := contracts.LegacyAgentSubject(holder)
	payload, err := json.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, token, key string
		stamped          bool
	}{
		{name: "proved update ask", token: daemonToken, key: "legion-update-ask:" + role + ":71:1797665400123456", stamped: true},
		{name: "update-shaped key from a session", token: agentToken, key: "legion-update-ask:" + role + ":72:1797665400123456"},
		{name: "update-shaped key from another project's daemon", token: otherToken, key: "legion-update-ask:" + role + ":73:1797665400123456"},
		{name: "daemon notice of another kind", token: daemonToken, key: "legion-outbox:74:1797665400123456"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := messageJSON(t, map[string]any{
				"topic": topic, "message": message, "payload": string(payload), "dedupe_key": tc.key, "keep": false, "handoff": false,
			}, nil)
			answer := httptest.NewRecorder()
			rig.handler.ServeHTTP(answer, brokerTokenRequest(t, rig.caller, http.MethodPost, "/v1/messages/publish", tc.token, body))
			var published listenerwire.PublishResponse
			if err := json.Unmarshal(answer.Body.Bytes(), &published); err != nil || answer.Code != http.StatusOK ||
				published.Holder != holder || published.EventID == "" || published.DedupeKey != tc.key {
				t.Fatalf("publish: status %d body %s (%v); want a forward to %s for key %s", answer.Code, answer.Body.String(), err, holder, tc.key)
			}
			stored, err := readStored(testwait.Context(t), rig.deps.client, subject)
			if err != nil {
				t.Fatal(err)
			}
			for _, frame := range stored {
				var item contracts.Envelope
				if err := json.Unmarshal(frame.Data, &item); err != nil {
					t.Fatal(err)
				}
				if item.EventID != published.EventID {
					continue
				}
				switch {
				case tc.stamped && (item.Source != "legion-daemon" || item.SourceSession != daemon || item.Topic != topic):
					t.Fatalf("stored update ask: source %q, source_session %q, topic %q; want legion-daemon from %s on %s", item.Source, item.SourceSession, item.Topic, daemon, topic)
				case !tc.stamped && (item.Source != "agent" || item.SourceSession != ""):
					t.Fatalf("message under key %s was stamped: source %q, source_session %q", tc.key, item.Source, item.SourceSession)
				}
				if err := item.Validate(); tc.stamped && err != nil {
					t.Fatalf("stored update ask does not satisfy the envelope contract: %v", err)
				}
				return
			}
			t.Fatalf("the holder's stream does not contain event %s", published.EventID)
		})
	}
}
