package sessions_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/sessions"
)

// Two agents' waits are two obligations: the same wait id declared by two agents opens two
// different (Kind, Subject), so neither is a second Open of a subject held open (design 3.2).
func TestSameWaitIDOfTwoAgentsOpensDistinctSubjects(t *testing.T) {
	t.Parallel()
	l := sessions.Defaults()
	var s sessions.State
	var opens []sessions.Effect
	for _, e := range []sessions.Event{
		sessions.NewIssueFacts(1, sessions.IssueFacts{Issue: "INFRA-1", Status: sessions.Workflow, Rank: 1,
			Owners: []string{"INFRA-1/architect"}}),
		sessions.NewDesired(2, sessions.Desired{Agent: "INFRA-1/implementer", Issue: "INFRA-1", Role: "worker"}),
		sessions.NewDesired(2, sessions.Desired{Agent: "INFRA-1/tester", Issue: "INFRA-1", Role: "worker"}),
		sessions.NewWaitDeclared(3, sessions.WaitDeclared{Wait: "x", Agent: "INFRA-1/implementer", Run: "r1", For: 60_000}),
		sessions.NewWaitDeclared(3, sessions.WaitDeclared{Wait: "x", Agent: "INFRA-1/tester", Run: "r2", For: 60_000}),
	} {
		var fx []sessions.Effect
		s, fx = sessions.Step(l, s, e)
		for _, f := range fx {
			if f.Kind == sessions.EffectOpen {
				opens = append(opens, f)
			}
		}
	}
	if len(opens) != 2 {
		t.Fatalf("want one Open per declared wait, got %+v", opens)
	}
	if opens[0].Open.Subject == opens[1].Open.Subject {
		t.Errorf("the two agents' waits open the same subject %q", opens[0].Open.Subject)
	}
}
