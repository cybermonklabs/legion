//go:build testhooks

package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestSessionAndGateIdentifierWritesWarnOfALoneCR(t *testing.T) {
	// Not parallel: it swaps the default logger (identifierWarnings, logtest.SetDefault).
	logs := identifierWarnings(t)
	stream := agentstream.NewMemory()
	listener := newQueueingListener(t, map[string]fakeSession{interruptTestSession: {title: "stop target", capabilities: []string{"steer"}}})
	rig := newControllerAPIRig(t, testServerOptions{agentStream: stream, envoyURL: listener.url})
	rig.handler = eachIdentifierCaller(rig.handler)
	handler, database := rig.handler, rig.database
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		t.Run(prefix+" turn_id", func(t *testing.T) {
			for _, sent := range identifierForms("turn-plain") {
				message := sendWithdrawalMessage(t, handler, "", interruptTestSession)
				setStopped(t, stream, interruptTestSession, message.ID)
				response := identifierWrite(t, logs, "POST "+prefix+"/agents/{session_id}/interrupts", "turn_id", sent, func() *httptest.ResponseRecorder {
					return dispatchRequest(t, handler, http.MethodPost, prefix+interruptTestPath, agentInterruptInput{TurnID: sent}, "alice")
				})
				wantStatus(t, "interrupt", response, http.StatusOK)
				if got := storedText(t, database, "the withdrawal's turn", `select payload->>'turn_id' from events where type = 'message.withdrawn' and payload->>'message_id' = $1`, message.ID); got != sent {
					t.Errorf("turn = %q, want %q", got, sent)
				}
			}
		})
		t.Run(prefix+" artifact_id", func(t *testing.T) {
			project := map[string]string{"/api/v1": "CGA", "/api/v2": "CGB"}[prefix]
			created := createInteractionIssue(t, handler, project, "A gate's identifiers", "A spec\n")
			for _, sent := range identifierForms(created.PrimaryArtifactID) {
				route := "PUT /api/v1/issues/{key}/design-gates"
				if prefix == "/api/v2" {
					route = "PATCH /api/v2/issues/{key}"
				}
				before := eventCount(t, database, created.Key)
				response := identifierWrite(t, logs, route, "artifact_id", sent, func() *httptest.ResponseRecorder {
					gates := []map[string]any{{"step": model.GatedStepSpec, "artifact_id": sent}}
					if prefix == "/api/v1" {
						return publishDesignGatesResponse(t, handler, created.Key, map[string]any{"gates": gates, "actor": sessionActor()})
					}
					return dispatchRequest(t, handler, http.MethodPatch, prefix+"/issues/"+created.Key, map[string]any{"design_gates": gates}, "alice")
				})
				wantStatus(t, "publish gate", response, http.StatusOK)
				if got := storedText(t, database, "the gate's document", `select artifact_id from design_gates where issue = $1 and step = $2`, created.Key, model.GatedStepSpec); got != sent {
					t.Errorf("artifact_id = %q, want %q", got, sent)
				}
				if eventCount(t, database, created.Key) != before {
					t.Fatal("a gate publish appended an event")
				}
			}
		})
		t.Run(prefix+" controller session", func(t *testing.T) {
			project := map[string]string{"/api/v1": brokerTestProject, "/api/v2": otherControllerProject}[prefix]
			for index, sent := range identifierForms("controller-plain") {
				before := storedText(t, database, "the controller", `select coalesce((select coalesce(session, '') || '|' || coalesce(published_session, '') from project_controllers where project_key = $1), '')`, project)
				events := countRows(t, database, `select count(*) from events where project_key = $1 and type = 'project.controller_changed'`, project)
				response := identifierWrite(t, logs, "PUT "+prefix+"/projects/{key}/controller", "session", sent, func() *httptest.ResponseRecorder {
					return rig.send(t, "daemon-"+project, http.MethodPut, prefix+"/projects/"+project+"/controller", map[string]any{"session": sent, "revision": index + 1})
				})
				want := sent + "|" + sent
				if strings.TrimSpace(sent) != sent {
					expectRefusal(t, "the existing controller trim check", response, http.StatusBadRequest, "INVALID_PROJECT")
					want = before
					if countRows(t, database, `select count(*) from events where project_key = $1 and type = 'project.controller_changed'`, project) != events {
						t.Fatal("an invalid controller appended an event")
					}
				} else {
					wantStatus(t, "controller", response, http.StatusOK)
					if got := storedText(t, database, "the controller event", `select payload->>'session' from events where project_key = $1 and type = 'project.controller_changed' order by id desc limit 1`, project); got != sent {
						t.Errorf("event session = %q, want %q", got, sent)
					}
				}
				if got := storedText(t, database, "the controller", `select coalesce((select coalesce(session, '') || '|' || coalesce(published_session, '') from project_controllers where project_key = $1), '')`, project); got != want {
					t.Errorf("controller = %q, want %q", got, want)
				}
			}
		})
	}
}

