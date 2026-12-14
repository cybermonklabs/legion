package sessions_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/sessions"
)

// A want of reason controller makes only the controller wanted: a worker of an issue the core first
// learns of in backlog, with no park, that holds one starts nothing (contract item 7). The Lean copy's backlog_starts_nothing states it.
func TestControllerWantStartsNoBacklogIssue(t *testing.T) {
	t.Parallel()
	l := sessions.Defaults()
	var s sessions.State
	var effects []sessions.Effect
	for _, e := range []sessions.Event{
		sessions.NewIssueFacts(3, sessions.IssueFacts{Issue: "INFRA-1", Status: sessions.Backlog, Rank: 1,
			Owners: []string{"INFRA-1/architect"}}),
		sessions.NewDesired(4, sessions.Desired{Agent: "INFRA-1/implementer", Issue: "INFRA-1", Role: "worker",
			Backend: "codex", NoPlugin: true, Wants: []sessions.Want{{Reason: sessions.ReasonController, Ref: "c"}}}),
	} {
		var fx []sessions.Effect
		s, fx = sessions.Step(l, s, e)
		effects = append(effects, fx...)
	}
	for _, e := range effects {
		if e.Kind == sessions.EffectStartSession {
			t.Errorf("a worker of the backlog issue started: %+v", e.StartSession)
		}
	}
}
