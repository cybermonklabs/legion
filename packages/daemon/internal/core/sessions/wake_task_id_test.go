package sessions_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/sessions"
)

// A worker declares wait w1, is woken, declares w1 again and is woken again. The delivery core takes
// a task_ready that names a task it still holds for the agent as a repeat and opens nothing, and the
// first wake's task may still be held when the second wake comes. If both wakes name the task
// wait:<agent>/<wait id>, the second wait closes woken while no deliver obligation opens for it. So
// each wake must name a task that no earlier wake of the agent named.
func TestEachWakeOfAWaitNamesItsOwnTask(t *testing.T) {
	t.Parallel()
	l := sessions.Defaults()
	var s sessions.State
	var effects []sessions.Effect
	apply := func(e sessions.Event) { s, effects = sessions.Step(l, s, e) }
	launch := func() int64 {
		for _, a := range s.Agents {
			if a.Key == "a1" {
				return a.Launch
			}
		}
		return 0
	}
	// declareAndWake declares w1 at at for a minute, then gives its work point, and answers the task
	// its wake names.
	declareAndWake := func(at core.Time) string {
		apply(sessions.NewWaitDeclared(at, sessions.WaitDeclared{Wait: "w1", Agent: "a1", Run: "R1", For: 60_000}))
		var open core.Open
		for _, f := range effects {
			if f.Kind == sessions.EffectOpen {
				open = f.Open
			}
		}
		if open.Subject != "a1/w1" || open.Episode == 0 {
			t.Fatalf("the wait declared at %d opened no obligation: %+v", at, effects)
		}
		apply(sessions.NewWorkPoint(at+60_000, open.Kind, open.Subject, open.Episode))
		for _, f := range effects {
			if f.Kind == sessions.EffectWake {
				return f.Wake.Task
			}
		}
		t.Fatalf("the work point of the wait declared at %d woke no one: %+v", at, effects)
		return ""
	}

	apply(sessions.NewIssueFacts(1_000, sessions.IssueFacts{Issue: "I1", Status: sessions.Workflow, Rank: 1,
		Owners: []string{"ctl"}, Pod: "p1"}))
	apply(sessions.NewPodSeen(1_000, sessions.PodSeen{Issue: "I1", Pod: "p1", PodUID: "u1", Volume: "v1"}))
	apply(sessions.NewAdmitted(2_000, "I1", 7))
	apply(sessions.NewDesired(3_000, sessions.Desired{Agent: "a1", Issue: "I1", Role: "implementer", Backend: "codex",
		NoPlugin: true, Wants: []sessions.Want{{Reason: sessions.ReasonStep, Ref: "T1"}}}))
	apply(sessions.NewRegistered(4_000, sessions.Registered{Agent: "a1", Launch: launch(), Session: "s-a1"}))
	apply(sessions.NewReady(5_000, "a1", launch()))
	first := declareAndWake(10_000)
	second := declareAndWake(130_000)
	if first == second {
		t.Errorf("both wakes of wait w1 name the task %q, so the delivery core takes the second as a repeat", first)
	}
}
