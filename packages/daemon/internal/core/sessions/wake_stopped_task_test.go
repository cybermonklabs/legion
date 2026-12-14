package sessions_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/sessions"
)

// A worker declared a wait, then a person stopped its task while the plan still wants it for its
// step. The sessions core tells the delivery core the worker is blocked (Facts.Blocked
// "task_stopped"), and the delivery core opens no deliver obligation for a blocked agent's task. So a
// wake at the wait's work point closes the wait's obligation woken while no obligation takes its
// place, and the composed step tells no one. The wait must not end woken while the task is stopped:
// it may stay open, so its owner is told at its work point, or be withdrawn by core.TaskStopped and
// opened again when the task resumes, as a pause withdraws it by core.ProjectPause.
func TestAStoppedTasksWaitIsNotWoken(t *testing.T) {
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
	desired := func(at core.Time, stopped bool) sessions.Event {
		return sessions.NewDesired(at, sessions.Desired{Agent: "a1", Issue: "I1", Role: "implementer", Backend: "codex",
			NoPlugin: true, Wants: []sessions.Want{{Reason: sessions.ReasonStep, Ref: "T1"}}, TaskStopped: stopped})
	}

	apply(sessions.NewIssueFacts(1_000, sessions.IssueFacts{Issue: "I1", Status: sessions.Workflow, Rank: 1,
		Owners: []string{"ctl"}, Pod: "p1"}))
	apply(sessions.NewPodSeen(1_000, sessions.PodSeen{Issue: "I1", Pod: "p1", PodUID: "u1", Volume: "v1"}))
	apply(sessions.NewAdmitted(2_000, "I1", 7))
	apply(desired(3_000, false))
	apply(sessions.NewRegistered(4_000, sessions.Registered{Agent: "a1", Launch: launch(), Session: "s-a1"}))
	apply(sessions.NewReady(5_000, "a1", launch()))
	apply(sessions.NewWaitDeclared(10_000, sessions.WaitDeclared{Wait: "w1", Agent: "a1", Run: "R1", For: 60_000}))
	var open core.Open
	for _, f := range effects {
		if f.Kind == sessions.EffectOpen {
			open = f.Open
		}
	}
	if open.Subject != "a1/w1" || open.Episode == 0 {
		t.Fatalf("the declared wait opened no obligation: %+v", effects)
	}
	apply(desired(20_000, true))
	apply(sessions.NewWorkPoint(70_000, open.Kind, open.Subject, open.Episode))
	for _, f := range effects {
		if f.Kind == sessions.EffectWake {
			t.Errorf("the wait of a worker whose task is stopped was woken: %+v", f.Wake)
		}
		if f.Kind == sessions.EffectClose && f.Close.Outcome == "woken" {
			t.Errorf("the wait of a worker whose task is stopped was closed woken: %+v", f.Close)
		}
	}
}
