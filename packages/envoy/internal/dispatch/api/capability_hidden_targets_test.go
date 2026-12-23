package api

import (
	"net/http"
	"testing"
)

const capabilityConversationAsk = "c0ffee00-0000-4000-8000-0000000000a1"

func TestAStepOnATargetItsCallerDoesNotSeeIsJudgedAsItsCall(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	judged := func(t *testing.T, class credentialClass, command string, targets map[string]string, policy map[string]any, want matrixWant) {
		t.Helper()
		step := oneStep(t, command, rig.ask(t, class, command, targets, policy).answer)
		call := rig.makeCall(t, class, command, callArguments(targets, policy), nil)
		if step.Verdict != want.verdict || step.Reason != want.reason || step.Code != want.code {
			t.Errorf("%s of %v by %s: the step is %+v, want %s; its call answered %d %s",
				command, targets, class.name, step, want, call.status, call.body)
		}
		requireStepAsCall(t, command+" by "+class.name, step, call, want)
	}
	t.Run("an ask on a conversation's file, for a caller outside it", func(t *testing.T) {
		for _, twin := range []*brokerTokenRig{rig.check, rig.call} {
			if _, err := twin.database.Pool.Exec(t.Context(), `
				with file as (
					insert into artifacts (session_id, slug, name, kind, created_by)
					values ($1, 'capability-conversation-file', 'cover.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
					returning id)
				insert into asks (id, artifact_id, author, question)
				select $2::uuid, id, jsonb_build_object('kind', 'session', 'id', $1::text), 'Which photo goes on the cover?' from file`,
				conversationSession, capabilityConversationAsk); err != nil {
				t.Fatalf("store an ask on a conversation's file: %v", err)
			}
		}
		judged(t, rig.class(t, "person-broker"), "dispatch_follow", map[string]string{"ask": capabilityConversationAsk}, nil, wantTargetNotReadable())
	})
	t.Run("a token naming the private project, held by a person who does not read it", func(t *testing.T) {
		var ask string
		if err := rig.check.database.Pool.QueryRow(t.Context(), `select id::text from asks where issue_key = $1`, capabilityPrivateIssue).Scan(&ask); err != nil {
			t.Fatalf("read the private ask: %v", err)
		}
		caller := newBrokerCaller(t)
		const token = "bob's token naming the private project"
		answer := liveNamedToken(caller.jkt)
		answer.Person, answer.Projects = "bob", []string{privateTestProject}
		for _, twin := range []*brokerTokenRig{rig.check, rig.call} {
			twin.broker.Says(token, answer)
		}
		naming := credentialClass{name: "a token naming the private project for bob", session: brokerTestSession,
			request: func(t *testing.T, method, path string, body any) *http.Request {
				return caller.presenting(t, method, path, token, body)
			}}
		judged(t, naming, "dispatch_resolve_ask", map[string]string{"ask": ask}, map[string]any{"kind": "resolved", "reason": "Settled unseen."},
			wantDenied("PROJECT_SCOPE"))
	})
}
