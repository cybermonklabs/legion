package delivery_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
)

// A task_ready for agent B may name the id that the relaunch record of agent A takes
// ("relaunch:<A>:<launch>"): taskReady refuses only an id the core holds, and relaunchRecord adds
// its task without asking. The two tasks then share one id, and a deliver obligation is carried by a
// task id, so the start of A's turn would close B's obligation as started while B's task was never
// sent. The test asserts that A's turn leaves B's obligation open and B's task unsent.
func TestARelaunchRecordSharingAnotherAgentsTaskIDLeavesThatTaskOwed(t *testing.T) {
	const (
		a, b = "LEG-7/implementer", "LEG-7/reviewer"
		id   = "relaunch:" + a + ":2"
	)
	l := delivery.Defaults()
	var s delivery.State
	var effects []delivery.Effect
	step := func(e delivery.Event) {
		t.Helper()
		s, effects = delivery.Step(l, s, e)
	}
	effectOf := func(kind delivery.EffectKind) core.EffectID {
		t.Helper()
		for _, f := range effects {
			if f.Kind == kind {
				return f.ID
			}
		}
		t.Fatalf("setup: no %s effect among %+v", kind, effects)
		return 0
	}
	facts := func(launch int64, sendable bool) delivery.Facts {
		return delivery.Facts{Launch: launch, Ready: true, Sendable: sendable, Recipient: true, Owner: "ctl", Owners: []string{"ctl"}}
	}

	step(delivery.NewFacts(1000, a, facts(1, true)))
	step(delivery.NewUp(1000, delivery.Up{Agent: a, Launch: 1}))
	// B is known and not up, so its task waits and its deliver obligation opens under the start bound.
	step(delivery.NewFacts(1000, b, facts(1, false)))
	step(delivery.NewTaskReady(2000, delivery.TaskReady{Task: id, Agent: b}))
	var opened *core.Open
	for _, f := range effects {
		if f.Kind == delivery.EffectOpen && f.Open.Subject == b+"/"+id {
			o := f.Open
			opened = &o
		}
	}
	if opened == nil {
		t.Fatalf("setup: B's task %q opened no deliver obligation: %+v", id, effects)
	}
	// A's launch 1 ends, so its launch 2 gets the relaunch record's task, which takes the same id.
	step(delivery.NewDown(3000, delivery.Down{Agent: a, Launch: 1, Cause: "died"}))
	step(delivery.NewFacts(4000, a, facts(2, true)))
	step(delivery.NewUp(4000, delivery.Up{Agent: a, Launch: 2}))
	holders := map[string]bool{}
	for _, u := range s.Tasks {
		if u.ID == id {
			holders[u.Agent] = true
		}
	}
	if !holders[a] || !holders[b] {
		t.Fatalf("setup: want tasks of %s and %s both named %q, have %+v", a, b, id, s.Tasks)
	}
	step(delivery.NewRendered(4100, delivery.Rendered{Effect: effectOf(delivery.EffectRender), Digest: "d1"}))
	step(delivery.NewPromptAnswer(4200, delivery.PromptAnswer{Effect: effectOf(delivery.EffectPrompt), Outcome: delivery.AnswerAccepted}))
	step(delivery.NewTurnStarted(4300, delivery.Turn{Agent: a, Launch: 2, Obs: delivery.Obs{Conn: 1, Frame: 1}}))

	for _, f := range effects {
		if f.Kind == delivery.EffectClose && f.Close.Kind == opened.Kind && f.Close.Subject == opened.Subject &&
			f.Close.Episode == opened.Episode {
			t.Errorf("A's turn closed B's deliver obligation %+v as %q", *opened, f.Close.Outcome)
		}
	}
	owed := false
	for _, o := range s.Owed {
		if o.Kind == opened.Kind && o.Subject == opened.Subject && o.Episode == opened.Episode {
			owed = true
		}
	}
	if !owed {
		t.Errorf("B's deliver obligation %+v is no longer owed after A's turn started", *opened)
	}
	for _, u := range s.Tasks {
		if u.Agent == b && u.ID == id && (u.Started || u.Phase != delivery.TaskQueued) {
			t.Errorf("B's task %q left the queue (%s, started %v) though it was never sent", id, u.Phase, u.Started)
		}
	}
}
