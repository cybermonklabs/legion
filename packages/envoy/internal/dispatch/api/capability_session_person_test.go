package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
)

type capabilityNamedSession struct {
	state, session string
	want           matrixWant
}

var capabilityNamedSessions = []capabilityNamedSession{
	{"own-session", brokerTestSession, wantAllowed()},
	{"session-of-another-person", sessionPersonOtherSession, wantDenied("ACTOR_SESSION_MISMATCH")},
	{"session-no-broker-token-proved", sessionPersonUnprovedID, wantAllowed()},
	{"no-actor-session", "", wantDenied("ACTOR_KIND")},
}

func proveCapabilitySessions(t *testing.T, rig capabilityRig) {
	t.Helper()
	caller := newBrokerCaller(t)
	for session, person := range map[string]string{brokerTestSession: brokerTestPerson, sessionPersonOtherSession: sessionPersonOther} {
		answer := personScopedTokenAnswer(caller.jkt)
		answer.Session, answer.Person = session, person
		token := "broker-token-of-" + session
		for _, twin := range []*brokerTokenRig{rig.check, rig.call} {
			twin.broker.Says(token, answer)
			wantStatus(t, person+"'s broker token proves "+session,
				twin.serve(caller.presenting(t, http.MethodGet, "/api/v1/whoami", token, nil)), http.StatusOK)
			if ties := countRows(t, twin.database, `select count(*) from session_owners where session_id = $1 and login = $2`, session, person); ties != 1 {
				t.Fatalf("%d rows tie %s to %s, want one", ties, session, person)
			}
		}
	}
}

func (rig capabilityMatrixRig) runNaming(t *testing.T, each capabilityMatrixCase, named capabilityNamedSession) {
	t.Helper()
	each.state, each.traced = named.state, true
	each.want = func(credentialClass) matrixWant { return named.want }
	rig.class.acting = false
	if named.session != "" {
		actor := map[string]any{"actor": namedSession(named.session)}
		each.policy, each.added = mergeMap(each.policy, actor), actor
	}
	rig.run(t, each)
}

func TestACheckHoldsAnIssueWritersSessionToItsPersonAsTheWriteDoes(t *testing.T) {
	t.Parallel()
	base := newCapabilityRig(t, testServerOptions{tracer: requestTracer{}})
	rig := capabilityMatrixRig{capabilityRig: base, class: base.class(t, "writing-personal")}
	proveCapabilitySessions(t, base)
	for _, named := range capabilityNamedSessions {
		t.Run(named.state, func(t *testing.T) {
			targets, policy := titleUpdate(capabilityTitled, "Renamed naming "+named.state)
			rig.runNaming(t, capabilityMatrixCase{tool: "dispatch_issue_update", targets: targets, policy: policy}, named)
		})
	}
}

func TestACheckHoldsTheSessionThatActsForAPersonToThatPersonAsTheCloseDoes(t *testing.T) {
	fillCapabilityMatrixAlone(t, "asks")
	t.Parallel()
	rig := newCapabilityMatrixRig(t, capabilityMatrixFamilies["asks"], "writing-personal")
	proveCapabilitySessions(t, rig.capabilityRig)
	asks := map[string]string{brokerTestSession: matrixAskResolveActor, sessionPersonOtherSession: matrixAskResolveSession, sessionPersonUnprovedID: matrixAskResolveOpen, "": matrixAskResolveBlank}
	for _, named := range capabilityNamedSessions {
		t.Run(named.state, func(t *testing.T) {
			policy := map[string]any{"kind": "resolved", "reason": "The person settled the question."}
			resolve := capabilityMatrixCase{tool: "dispatch_resolve_ask", lookup: matrixAskBy(asks[named.session]), policy: policy}
			ask := matrixTargets(t, rig.check, resolve)["ask"]
			rig.runNaming(t, resolve, named)
			if named.want.verdict == "denied" {
				requireAskState(t, rig.call.database, "after the refused close", ask, "open")
				return
			}
			closer := storedAskResolution(t, rig.call.database, ask).Actor
			requirePersonActor(t, "the close's", closer, brokerTestPerson)
			if closer.Act == nil || closer.Act.Session != named.session || closer.Act.SessionProven {
				t.Errorf("the close records the act %+v, want the unproved word of %s", closer.Act, named.session)
			}
		})
	}
}

// The sight gate answers a missing document before the handler reads who acts, except while no
// project is private.
func TestACheckRefusesAnotherPersonsSessionBeforeAMissingDocument(t *testing.T) {
	t.Parallel()
	base := newCapabilityRig(t, testServerOptions{tracer: requestTracer{}})
	rig := capabilityMatrixRig{capabilityRig: base, class: base.class(t, "writing-personal")}
	leaveNoPrivateProject(t, base)
	proveCapabilitySessions(t, base)
	restore := capabilityMatrixCase{tool: "dispatch_artifact_restore", route: "POST /api/v2/artifacts/{id}/restores", targets: map[string]string{"artifact": capabilityMissingID}}
	unread := wantTargetHidden()
	unread.callCode = "ARTIFACT_NOT_FOUND"
	for _, named := range []capabilityNamedSession{
		{"own-session", brokerTestSession, unread},
		{"session-of-another-person", sessionPersonOtherSession, wantDenied("ACTOR_SESSION_MISMATCH")},
	} {
		t.Run(named.state, func(t *testing.T) {
			rig.runNaming(t, restore, named)
		})
	}
}

// A check chooses no follower route for a personal token, which proves no session, so the path
// always names the caller's own. That session is another person's only where another process tied
// it since this one last did.
func TestACheckHoldsAFollowersPathSessionToItsPersonAsTheFollowDoes(t *testing.T) {
	fillCapabilityMatrixAlone(t, "asks")
	t.Parallel()
	rig := newCapabilityMatrixRig(t, capabilityMatrixFamilies["asks"], "person-broker")
	proveCapabilitySessions(t, rig.capabilityRig)
	follow := capabilityMatrixCase{tool: "dispatch_follow", lookup: matrixAskBy(matrixAskFollow)}
	targets := matrixTargets(t, rig.check, follow)
	other := capabilityNamedSession{"actor-of-another-session", sessionPersonUnprovedID, wantDenied("ACTOR_SESSION_MISMATCH")}
	refusals := map[string]string{}
	for _, person := range []string{brokerTestPerson, sessionPersonOther} {
		for _, twin := range []*brokerTokenRig{rig.check, rig.call} {
			if err := access.TieSession(t.Context(), twin.database.Pool, brokerTestSession, person); err != nil {
				t.Fatalf("another process ties %s to %s: %v", brokerTestSession, person, err)
			}
		}
		t.Run("path-session-of-"+person, func(t *testing.T) {
			rig.runNaming(t, follow, other)
			rig.runNaming(t, follow, capabilityNamedSession{"no-actor-session", "", wantAllowed()})
		})
		answer := rig.ask(t, rig.class, follow.tool, targets, map[string]any{"actor": namedSession(other.session)}).answer
		refusals[person] = oneStep(t, "a follow for "+person+"'s session", answer).Message
	}
	if refusals[brokerTestPerson] == refusals[sessionPersonOther] {
		t.Errorf("the check refuses both follows with %q, so whose the path's session is decided neither", refusals[brokerTestPerson])
	}
}
