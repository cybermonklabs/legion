package sessions_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/sessions"
)

// After a pod loss the step starts only a desired session: the agent of an open step, the retro,
// the merger, the production check, or a notice's recipient (INFRA-6532 R9, relaunch_only_desired;
// INFRA-3570 v51 R42: "the stopped task wants no agent"). The sequences are those of the Lean
// refutation Cores/Acceptance/Sessions/Desired.lean.
func TestRelaunchStartsOnlyADesiredSession(t *testing.T) {
	t.Parallel()
	stepWant := []sessions.Want{{Reason: sessions.ReasonStep, Ref: "T1"}}
	want := func(at core.Time, agent string, wants []sessions.Want, stopped bool) sessions.Event {
		return sessions.NewDesired(at, sessions.Desired{Agent: agent, Issue: "I", NoPlugin: true, Wants: wants,
			TaskStopped: stopped})
	}
	// An admitted issue with its pod, and its agent started and ready.
	admittedWith := func(agent string, wants []sessions.Want) []sessions.Event {
		return []sessions.Event{
			sessions.NewIssueFacts(1, sessions.IssueFacts{Issue: "I", Status: sessions.Workflow, Rank: 1,
				Owners: []string{"arch"}, Pod: "p"}),
			sessions.NewPodSeen(1, sessions.PodSeen{Issue: "I", Pod: "p", PodUID: "u", Volume: "v"}),
			sessions.NewAdmitted(2, "I", 7),
			want(3, agent, wants, false),
			sessions.NewRegistered(4, sessions.Registered{Agent: agent, Launch: 1, Session: "s-" + agent}),
			sessions.NewReady(4, agent, 1),
		}
	}
	podLoss := func(agent string) sessions.Event {
		return sessions.NewPodEnded(6, sessions.PodEnded{Pod: "p",
			Ended: []sessions.Ended{{Agent: agent, Launch: 1, Cause: "pod gone"}}})
	}
	starts := func(events []sessions.Event) []sessions.StartSession {
		l := sessions.Defaults()
		var s sessions.State
		var fx []sessions.Effect
		for _, e := range events {
			s, fx = sessions.Step(l, s, e)
		}
		var out []sessions.StartSession
		for _, x := range fx {
			if x.Kind == sessions.EffectStartSession {
				out = append(out, x.StartSession)
			}
		}
		return out
	}

	t.Run("control: the agent of an open step is started again", func(t *testing.T) {
		t.Parallel()
		got := starts(append(admittedWith("w", stepWant), podLoss("w")))
		if len(got) != 1 || got[0].Agent != "w" || got[0].Launch != 2 {
			t.Fatalf("the pod loss's step starts %+v, want launch 2 of w", got)
		}
	})
	t.Run("the agent of a stopped task is not started", func(t *testing.T) {
		t.Parallel()
		events := append(admittedWith("w", stepWant), want(5, "w", stepWant, true), podLoss("w"))
		if got := starts(events); len(got) != 0 {
			t.Errorf("the pod loss's step starts %+v, the agent of task T1, which a person stopped", got)
		}
	})
	t.Run("an agent wanted only as architect is not started", func(t *testing.T) {
		t.Parallel()
		architect := []sessions.Want{{Reason: sessions.ReasonArchitect, Ref: "I"}}
		if got := starts(append(admittedWith("arch", architect), podLoss("arch"))); len(got) != 0 {
			t.Errorf("the pod loss's step starts %+v, an agent no open step, retro, merger, production check or notice wants", got)
		}
	})
	// The pod goes while a turn of the architect is under way, after that turn showed notice N1 and
	// before it ended: N1 is still owed, so the delivery core has not taken its need back, and the
	// architect is the notice's recipient. Its owed work makes the death wait its backoff (2 s).
	t.Run("an architect whose turn the pod loss cut while it carried a notice is started again", func(t *testing.T) {
		t.Parallel()
		architect := []sessions.Want{{Reason: sessions.ReasonArchitect, Ref: "I"}}
		events := append(admittedWith("arch", architect), sessions.NewNeed(5, "arch", "N1"),
			sessions.NewWork(5, "arch", sessions.Work{Busy: true, Owes: true}), podLoss("arch"))
		l := sessions.Defaults()
		var s sessions.State
		var got []sessions.StartSession
		for i, e := range append(events, sessions.NewTick(2006)) {
			var fx []sessions.Effect
			s, fx = sessions.Step(l, s, e)
			for _, x := range fx {
				if x.Kind == sessions.EffectStartSession && i >= len(events)-1 {
					got = append(got, x.StartSession)
				}
			}
		}
		if len(got) != 1 || got[0].Agent != "arch" || got[0].Launch != 2 {
			t.Errorf("after the pod loss the steps start %+v, want launch 2 of arch, the recipient of notice N1", got)
		}
	})
}
