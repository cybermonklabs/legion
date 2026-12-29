package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var askCloses = []struct {
	name, method, path string
	body               map[string]any
}{
	{"resolves it", http.MethodPost, "/api/v1/asks/%s/resolve", map[string]any{"kind": "resolved", "reason": "Settled in the call."}},
	{"retracts it", http.MethodPost, "/api/v1/asks/%s/resolve", map[string]any{"kind": "retracted", "reason": "Settled in the call."}},
	{"resolves it on /api/v2", http.MethodPut, "/api/v2/asks/%s/state", map[string]any{"state": "resolved", "reason": "Settled in the call."}},
	{"retracts it on /api/v2", http.MethodPut, "/api/v2/asks/%s/state", map[string]any{"state": "retracted", "reason": "Settled in the call."}},
}

func requireCloser(t *testing.T, rig *legionStatusRig, what, ask string, want model.Actor, session string) {
	t.Helper()
	resolution := storedAskResolution(t, rig.database, ask).Actor
	for whose, actor := range map[string]model.Actor{"ask.resolved event": latestAskEventActor(t, rig.database, ask, "ask.resolved"), "stored resolution": resolution} {
		if actor.Kind != want.Kind || actor.ID != want.ID {
			t.Errorf("%s: the %s names %s:%s, want %s:%s", what, whose, actor.Kind, actor.ID, want.Kind, want.ID)
		}
	}
	if want.Kind != "user" {
		return
	}
	switch act := resolution.Act; {
	case session == "" && act != nil:
		t.Errorf("%s: the stored resolution's act names %+v, want none", what, *act)
	case session != "" && (act == nil || act.Session != session):
		t.Errorf("%s: the stored resolution's act is %+v, want one naming session %s", what, act, session)
	}
}

func TestACloseOfAnotherSessionsAskIsRecordedAsTheCredentialsPerson(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRig(t)
	actsFor := map[string]string{legionBrowserSignIn: "", "a personal token holding person": sessionActor()["id"].(string), legionPersonScopedToken: brokerTestSession}
	for _, credential := range rig.credentials {
		if credential.verdict == legionRefusedFirst {
			continue
		}
		t.Run(credential.name, func(t *testing.T) {
			key := rig.issue(t, nil, "", "")
			session, person := actsFor[credential.name]
			for _, write := range askCloses {
				ask := openAskAs(t, rig.handler, key, "session-asking", "Which transport, when "+credential.name+" "+write.name+"?")
				requireTaken(t, credential.name+" "+write.name, credential.send(t, write.method, fmt.Sprintf(write.path, ask), write.body), http.StatusOK)
				if person {
					requireCloser(t, rig, credential.name+" "+write.name, ask, model.Actor{Kind: "user", ID: brokerTestPerson}, session)
					continue
				}
				if actor := latestAskEventActor(t, rig.database, ask, "ask.resolved"); actor.Kind != "session" {
					t.Errorf("%s %s: the ask.resolved event names %s:%s, want the session it acts for", credential.name, write.name, actor.Kind, actor.ID)
				}
			}
		})
	}
}

func TestACloseStaysTheSessionsWhereItIsNoPersonsActOnAnothersAsk(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRig(t)
	token := rig.credential(t, legionPersonScopedToken)
	personal := rig.credential(t, "a personal token holding person")
	caller := newBrokerCaller(t)
	pod := personScopedTokenAnswer(caller.jkt)
	pod.PersonPod = true
	rig.broker.Says("a-person-pod-token", pod)
	podSends := func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
		return rig.serve(caller.presenting(t, method, path, "a-person-pod-token", body))
	}
	key := rig.issue(t, nil, "", "")
	openWith := func(t *testing.T, send func(*testing.T, string, string, map[string]any) *httptest.ResponseRecorder, question string) string {
		t.Helper()
		opened := send(t, http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{"question": question, "options": []map[string]string{{"label": "Yes"}, {"label": "No"}}})
		requireTaken(t, "open "+question, opened, http.StatusCreated)
		return decodeBody[struct {
			ID string `json:"id"`
		}](t, opened).ID
	}
	for _, write := range askCloses {
		t.Run("a person-scoped broker token's session "+write.name+", its own question", func(t *testing.T) {
			ask := openWith(t, token.send, "Which transport, its own, when it "+write.name+"?")
			requireTaken(t, write.name, token.send(t, write.method, fmt.Sprintf(write.path, ask), write.body), http.StatusOK)
			requireCloser(t, rig, write.name, ask, model.Actor{Kind: "session", ID: brokerTestSession}, "")
		})
		t.Run("a personal token's session "+write.name+", its own question", func(t *testing.T) {
			ask := openWith(t, personal.send, "Which transport, the personal token's own, when it "+write.name+"?")
			requireTaken(t, write.name, personal.send(t, write.method, fmt.Sprintf(write.path, ask), write.body), http.StatusOK)
			requireCloser(t, rig, write.name, ask, model.Actor{Kind: "session", ID: sessionActor()["id"].(string)}, "")
		})
		t.Run("a person's pod's token "+write.name+", another session's question", func(t *testing.T) {
			ask := openAskAs(t, rig.handler, key, "session-asking", "Which transport, for the pod, when it "+write.name+"?")
			requireTaken(t, write.name, podSends(t, write.method, fmt.Sprintf(write.path, ask), write.body), http.StatusOK)
			requireCloser(t, rig, write.name, ask, model.Actor{Kind: "session", ID: brokerTestSession}, "")
		})
	}
	t.Run("a body naming another session than the token proved", func(t *testing.T) {
		ask := openAskAs(t, rig.handler, key, "session-asking", "Which transport, under another session's name?")
		named := map[string]any{"kind": "resolved", "reason": "Settled in the call.", "actor": map[string]any{"kind": "session", "id": "session-someone-else"}}
		refused := token.send(t, http.MethodPost, "/api/v1/asks/"+ask+"/resolve", named)
		if refused.Code != http.StatusForbidden || decodeBody[refusalAnswer](t, refused).Code != apicode.ActorSessionMismatch.V1Name() {
			t.Fatalf("the close naming another session = %d %s; want 403 %s", refused.Code, refused.Body.String(), apicode.ActorSessionMismatch.V1Name())
		}
		requireAskState(t, rig.database, "after the refused close", ask, "open")
	})
	t.Run("the person's token closes a question the person opened at their browser", func(t *testing.T) {
		browser := rig.credential(t, legionBrowserSignIn)
		ask := openWith(t, browser.send, "Which transport, the person's own?")
		requireTaken(t, "the close", token.send(t, http.MethodPost, "/api/v1/asks/"+ask+"/resolve", askCloses[0].body), http.StatusOK)
		requireCloser(t, rig, "the person's own question", ask, model.Actor{Kind: "user", ID: brokerTestPerson}, brokerTestSession)
	})
	t.Run("the person's token repeats its close of another session's question on /api/v2", func(t *testing.T) {
		ask := openAskAs(t, rig.handler, key, "session-asking", "Which transport, closed twice?")
		path, body := fmt.Sprintf(askCloses[2].path, ask), askCloses[2].body
		requireTaken(t, "the close", token.send(t, http.MethodPut, path, body), http.StatusOK)
		requireTaken(t, "the repeat", token.send(t, http.MethodPut, path, body), http.StatusOK)
		requireCloser(t, rig, "the repeated close", ask, model.Actor{Kind: "user", ID: brokerTestPerson}, brokerTestSession)
		if resolved := askEventCounts(t, rig.handler, key, ask)["ask.resolved"]; resolved != 1 {
			t.Fatalf("the ask holds %d ask.resolved events after the repeat, want 1", resolved)
		}
	})
	t.Run("the person's token closes another session's approval request", func(t *testing.T) {
		issue := createInteractionIssue(t, rig.handler, "PSC", "An approval request the person withdraws", "A spec")
		ask := openApprovalAsk(t, rig.handler, issue.PrimaryArtifactID)
		requireTaken(t, "the retract", token.send(t, http.MethodPost, "/api/v1/asks/"+ask+"/resolve", askCloses[1].body), http.StatusOK)
		requireCloser(t, rig, "another session's approval request", ask, model.Actor{Kind: "user", ID: brokerTestPerson}, brokerTestSession)
	})
}

func TestAPodsRewordOfAnotherSessionsAskStaysItsSessions(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRig(t)
	token := rig.credential(t, legionPersonScopedToken)
	caller := newBrokerCaller(t)
	pod := personScopedTokenAnswer(caller.jkt)
	pod.PersonPod = true
	rig.broker.Says("a-person-pod-token", pod)
	key := rig.issue(t, nil, "", "")
	for _, route := range []struct {
		name, prefix string
	}{{"/api/v1", "/api/v1"}, {"/api/v2", "/api/v2"}} {
		for _, writer := range []struct {
			name string
			send func(*testing.T, string, string, map[string]any) *httptest.ResponseRecorder
			want model.Actor
		}{
			{"a person's pod's token", func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
				return rig.serve(caller.presenting(t, method, path, "a-person-pod-token", body))
			}, model.Actor{Kind: "session", ID: brokerTestSession}},
			{"the person's own token", token.send, model.Actor{Kind: "user", ID: brokerTestPerson}},
		} {
			t.Run(writer.name+" on "+route.name, func(t *testing.T) {
				ask := openAskAs(t, rig.handler, key, "session-asking", "Which transport, reworded by "+writer.name+" on "+route.name+"?")
				requireTaken(t, "the reword", writer.send(t, http.MethodPatch, route.prefix+"/asks/"+ask, map[string]any{"question": "Which transport, reworded?"}), http.StatusOK)
				if actor := latestAskEventActor(t, rig.database, ask, "ask.edited"); actor.Kind != writer.want.Kind || actor.ID != writer.want.ID {
					t.Errorf("the reword by %s on %s is an ask.edited by %s:%s, want %s:%s", writer.name, route.name, actor.Kind, actor.ID, writer.want.Kind, writer.want.ID)
				}
			})
		}
	}
}
