package delivery_test

import (
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/delivery"
)

// A worker's task ran and its result ended it, its launch then ended, and the agent came back up
// in a new launch with its session resumed: the relaunch record is the one task that tells the new
// session to go on, since nothing else sends a resumed worker anything (INFRA-6532 L32, run
// ev/rl-main-1 of dispatch://INFRA-6532/artifact/relaunch-no-task-md). The sessions core's down
// carries an empty cause for a stop of an agent that is not busy and passes on whatever cause the
// runtime gave a death, so the record cannot hang on the cause.
func TestARelaunchIsSentItsTaskWhateverTheDeathCause(t *testing.T) {
	if err := relaunchSentAtReady(""); err != nil {
		t.Fatal(err)
	}
}

func TestARelaunchAfterADeathWithACauseIsSentItsTask(t *testing.T) {
	if err := relaunchSentAtReady("died"); err != nil {
		t.Fatal(err)
	}
}

func relaunchSentAtReady(cause string) error {
	const agent, task = "CC608127-1/implementer", "outbox:49"
	record := fmt.Sprintf("relaunch:%s:2", agent)
	l := delivery.Defaults()
	var s delivery.State
	var effects []delivery.Effect
	step := func(e delivery.Event) { s, effects = delivery.Step(l, s, e) }
	awaited := func(kind delivery.EffectKind) delivery.Effect {
		for _, f := range effects {
			if f.Kind == kind {
				return f
			}
		}
		return delivery.Effect{}
	}
	facts := func(launch int64) delivery.Facts {
		return delivery.Facts{Launch: launch, Ready: true, Sendable: true, Recipient: true, Owner: "ctl",
			Owners: []string{"ctl"}, Role: "implementer"}
	}

	step(delivery.NewUp(1000, delivery.Up{Agent: agent, Launch: 1}))
	step(delivery.NewFacts(1000, agent, facts(1)))
	step(delivery.NewTaskReady(2000, delivery.TaskReady{Task: task, Agent: agent, Run: "R1", Role: "implementer", Entry: 1}))
	step(delivery.NewRendered(3000, delivery.Rendered{Effect: awaited(delivery.EffectRender).ID, Digest: "d1"}))
	step(delivery.NewPromptAnswer(4000, delivery.PromptAnswer{Effect: awaited(delivery.EffectPrompt).ID,
		Obs: delivery.Obs{Conn: 1, Frame: 1}, Outcome: delivery.AnswerAccepted}))
	step(delivery.NewTurnStarted(5000, delivery.Turn{Agent: agent, Launch: 1, Obs: delivery.Obs{Conn: 1, Frame: 2}}))
	step(delivery.NewTurnEnded(6000, delivery.Turn{Agent: agent, Launch: 1, Obs: delivery.Obs{Conn: 1, Frame: 3}}))
	step(delivery.NewPromptResult(6000, delivery.PromptResult{Agent: agent, Launch: 1, Obs: delivery.Obs{Conn: 1, Frame: 4},
		Task: task, Send: 1, AgentInvoked: true}))
	if len(s.Tasks) != 0 {
		return fmt.Errorf("setup: after its result %s's task %s is still held (death cause %q): %+v", agent, task, cause, s.Tasks)
	}
	step(delivery.NewDown(7000, delivery.Down{Agent: agent, Launch: 1, Cause: cause, Cut: true}))
	step(delivery.NewUp(8000, delivery.Up{Agent: agent, Launch: 2}))
	step(delivery.NewFacts(8000, agent, facts(2)))

	held := false
	for _, u := range s.Tasks {
		held = held || (u.Agent == agent && u.ID == record)
	}
	if !held {
		return fmt.Errorf("at its relaunched ready %s holds %+v, want its relaunch record %s, though its task %s ended and its last launch died with cause %q",
			agent, s.Tasks, record, task, cause)
	}
	owed := false
	for _, o := range s.Owed {
		owed = owed || (o.Kind == delivery.KindDeliver && o.Carrier == agent+"/"+record)
	}
	if !owed {
		return fmt.Errorf("at its relaunched ready no open deliver obligation carries %s's relaunch record %s (death cause %q): owed %+v",
			agent, record, cause, s.Owed)
	}
	sent := false
	for _, f := range effects {
		sent = sent || (f.Kind == delivery.EffectRender && f.Render.Agent == agent && f.Render.Task == record) ||
			(f.Kind == delivery.EffectPrompt && f.Prompt.Agent == agent && f.Prompt.Task == record)
	}
	if !sent {
		return fmt.Errorf("at its relaunched ready %s was sent no render or prompt of its relaunch record %s (death cause %q): effects %+v",
			agent, record, cause, effects)
	}
	return nil
}
