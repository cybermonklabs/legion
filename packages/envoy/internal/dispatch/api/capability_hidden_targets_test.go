package api

import (
	"net/http"
	"testing"
)

// capabilityConversationAsk is an ask on a file of conversationSession's conversation, which no
// project owns, by its whole id.
const capabilityConversationAsk = "c0ffee00-0000-4000-8000-0000000000a1"

// TestAStepOnATargetItsCallerDoesNotSeeIsJudgedAsItsCall: the check judges a step whose target the
// call's hidden-target layer hides (withinSeenTarget) as that call answers it, on each twin's clone
// of the same rows. An ask on a file of an agent's conversation belongs to no project, so only the
// access rule of an ask (access.ItemOwnerClause) hides it from a caller outside that conversation:
// the person's broker token's follow of it is at-call TARGET_NOT_READABLE, as the call answers 404.
// A broker token that names the private project, held by a person who does not read that project,
// is covered by its own list (access.CredentialCovers), so only the mark the hidden-target layer
// leaves makes the project check refuse it: its resolve of the private project's ask is denied 403
// PROJECT_SCOPE with the call's message.
func TestAStepOnATargetItsCallerDoesNotSeeIsJudgedAsItsCall(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	judged := func(t *testing.T, class credentialClass, command string, targets map[string]string, policy map[string]any, want stepVerdict) {
		t.Helper()
		step := oneStep(t, command, rig.ask(t, class, command, targets, policy).answer)
		call := rig.makeCall(t, class, command, callArguments(targets, policy), nil)
		if step.Verdict != want.verdict || step.Reason != string(want.reason) || step.Code != want.code {
			t.Errorf("%s of %v by %s: the step is %+v, want %s %s %s; its call answered %d %s",
				command, targets, class.name, step, want.verdict, want.reason, want.code, call.status, call.body)
		}
		requireStepAsCall(t, command+" by "+class.name, step, call)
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
		judged(t, rig.class(t, "person-broker"), "dispatch_follow", map[string]string{"ask": capabilityConversationAsk}, nil, unreadableTargetStep())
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
			stepVerdict{verdict: verdictDenied, code: "PROJECT_SCOPE"})
	})
}
