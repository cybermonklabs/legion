package delivery_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
	"github.com/sjawhar/legion/daemon/internal/core/delivery/leancopy"
)

// The fixed cases of the code-fault rows L33 and L34 of INFRA-6532's spec, from the histories of
// dispatch://INFRA-6532/artifact/confirmed-resend-md. Each row reproduces on the old Go: L33 by the
// two tests of c76a5b369ee9, which fail at dcea789ac993, and L34 by the three of dcea789ac993,
// which fail at d5fbe6ea0b30. Each case here keeps the row's history, asserts what the new rule
// says the step does, and has a planted fault that puts the old behaviour back.

// history builds a sequence against a state of its own, so each event names the effect the step
// just emitted rather than an id a reader must count.
type history struct {
	t      *testing.T
	l      delivery.Limits
	s      delivery.State
	events []delivery.Event
}

func newHistory(t *testing.T) *history {
	return &history{t: t, l: delivery.Defaults()}
}

func (h *history) add(e delivery.Event) {
	h.t.Helper()
	h.events = append(h.events, e)
	h.s, _ = delivery.Step(h.l, h.s, e)
}

// pending is the effect of kind the step waits for; it fails the test where there is none.
func (h *history) pending(kind delivery.EffectKind) core.EffectID {
	h.t.Helper()
	for _, p := range h.s.Pending {
		if p.Kind == kind {
			return p.ID
		}
	}
	h.t.Fatalf("the step waits for no %s; pending %+v, tasks %+v", kind, h.s.Pending, h.s.Tasks)
	return 0
}

// ready gives the agent a running, ready session of launch 1 that holds the task, sent to the
// prompt: the state every row of this file starts from.
func (h *history) ready(agent, task string) {
	h.t.Helper()
	h.add(delivery.NewUp(1000, delivery.Up{Agent: agent, Launch: 1}))
	h.add(delivery.NewFacts(1000, agent, delivery.Facts{Launch: 1, Ready: true, Sendable: true,
		Recipient: true, Owner: "ctl", Owners: []string{"ctl"}, Role: "implementer"}))
	h.add(delivery.NewTaskReady(2000, delivery.TaskReady{Task: task, Agent: agent, Run: "R1",
		Role: "implementer", Entry: 1}))
	h.add(delivery.NewRendered(3000, delivery.Rendered{Effect: h.pending(delivery.EffectRender), Digest: "d"}))
}

// compare runs the sequence through the step and the copy, when the copy is linked.
func (h *history) compare(step leancopy.Step) error {
	return leancopy.Compare(step, h.l, delivery.State{}, h.events)
}

func prompts(effects []delivery.Effect) []delivery.Effect {
	var out []delivery.Effect
	for _, e := range effects {
		if e.Kind == delivery.EffectPrompt {
			out = append(out, e)
		}
	}
	return out
}

// L33: the prompt's wait ran out (its answer says lost), the agent ran the turn all the same, and
// the result of that prompt came after it. The result confirms the task and ends it, and no prompt
// of it goes after that.
func TestL33_AResultThatEndsTheTaskLeavesNoLaterPrompt(t *testing.T) {
	h := newHistory(t)
	h.ready("worker-a", "T1")
	h.add(delivery.NewPromptAnswer(4000, delivery.PromptAnswer{Effect: h.pending(delivery.EffectPrompt),
		Outcome: delivery.AnswerLost}))
	h.add(delivery.NewTurnStarted(5000, delivery.Turn{Agent: "worker-a", Launch: 1,
		Obs: delivery.Obs{Conn: 1, Frame: 1}}))
	h.add(delivery.NewTurnEnded(6000, delivery.Turn{Agent: "worker-a", Launch: 1,
		Obs: delivery.Obs{Conn: 1, Frame: 2}}))
	before := h.s
	e := delivery.NewPromptResult(7000, delivery.PromptResult{Agent: "worker-a", Launch: 1,
		Obs: delivery.Obs{Conn: 1, Frame: 3}, Task: "T1", Send: 1, AgentInvoked: true, Completed: true})
	h.add(e)
	_, effects := delivery.Step(h.l, before, e)
	if len(h.s.Tasks) != 0 {
		t.Fatalf("after the result the state holds %+v, want no task", h.s.Tasks)
	}
	if got := prompts(effects); len(got) != 0 {
		t.Fatalf("the result's step wrote %+v, want no prompt: the task it confirmed is over", got)
	}
	ended := false
	for _, f := range effects {
		if f.Kind == delivery.EffectTaskEnded && f.TaskEnded.Task == "T1" {
			ended = true
		}
	}
	if !ended {
		t.Fatalf("the result's effects are %+v, want the task ended", effects)
	}
	if leancopy.Linked() {
		if err := h.compare(delivery.Step); err != nil {
			t.Fatalf("the copy differs on this case: %v", err)
		}
	}
}

// L34: a turn's start was taken for the task's prompt, and the agent's busy answer takes that
// confirmation back. The turn is the agent's own, so the session names no task in it.
func TestL34_ABusyAnswerLeavesTheTurnNamingNoTask(t *testing.T) {
	h := newHistory(t)
	h.ready("worker-b", "T2")
	prompt := h.pending(delivery.EffectPrompt)
	h.add(delivery.NewTurnStarted(4000, delivery.Turn{Agent: "worker-b", Launch: 1,
		Obs: delivery.Obs{Conn: 1, Frame: 1}}))
	if by := h.s.Sessions[0].TurnBy; by != "T2" {
		t.Fatalf("the turn's start named %q, want the task its prompt was sent for", by)
	}
	h.add(delivery.NewPromptAnswer(5000, delivery.PromptAnswer{Effect: prompt,
		Obs: delivery.Obs{Conn: 1, Frame: 2}, Outcome: delivery.AnswerBusy}))
	if by := h.s.Sessions[0].TurnBy; by != "" {
		t.Fatalf("after the busy answer the session's turn names %q, want no task", by)
	}
	for _, u := range h.s.Tasks {
		if u.Started {
			t.Fatalf("the busy answer left %s marked started", u.ID)
		}
	}
	if leancopy.Linked() {
		if err := h.compare(delivery.Step); err != nil {
			t.Fatalf("the copy differs on this case: %v", err)
		}
	}
}

// Each row's planted fault puts the old behaviour back, and the comparison names the first event at
// which the faulted step and the copy differ, with the unchanged step passing in the same run.
func TestStallFixedCases_PlantedFaults(t *testing.T) {
	linked(t)

	l33 := newHistory(t)
	l33.ready("worker-a", "T1")
	l33.add(delivery.NewPromptAnswer(4000, delivery.PromptAnswer{Effect: l33.pending(delivery.EffectPrompt),
		Outcome: delivery.AnswerLost}))
	l33.add(delivery.NewPromptResult(7000, delivery.PromptResult{Agent: "worker-a", Launch: 1,
		Task: "T1", Send: 1, AgentInvoked: true, Completed: true}))

	l34 := newHistory(t)
	l34.ready("worker-b", "T2")
	prompt := l34.pending(delivery.EffectPrompt)
	l34.add(delivery.NewTurnStarted(4000, delivery.Turn{Agent: "worker-b", Launch: 1,
		Obs: delivery.Obs{Conn: 1, Frame: 1}}))
	l34.add(delivery.NewPromptAnswer(5000, delivery.PromptAnswer{Effect: prompt,
		Obs: delivery.Obs{Conn: 1, Frame: 2}, Outcome: delivery.AnswerBusy}))

	for _, tc := range []struct {
		name string
		h    *history
		step leancopy.Step
	}{{
		// The old Go wrote the prompt of a send under way after the result had retired the task.
		// Here the result leaves the task queued instead of ending it, so the step sends it again.
		name: "L33, a task sent again after its result confirmed it",
		h:    l33,
		step: func(l delivery.Limits, s delivery.State, e delivery.Event) (delivery.State, []delivery.Effect) {
			if e.Kind == delivery.EventPromptResult {
				e.PromptResult.AgentInvoked = false
			}
			return delivery.Step(l, s, e)
		},
	}, {
		// The old Go left the turn's delivery set after a busy answer took the task back.
		name: "L34, a turn that still names the task a busy answer took back",
		h:    l34,
		step: func(l delivery.Limits, s delivery.State, e delivery.Event) (delivery.State, []delivery.Effect) {
			held := map[string]string{}
			for _, x := range s.Sessions {
				held[x.Agent] = x.TurnBy
			}
			next, effects := delivery.Step(l, s, e)
			if e.Kind == delivery.EventPromptAnswer && e.PromptAnswer.Outcome == delivery.AnswerBusy {
				for i := range next.Sessions {
					if next.Sessions[i].TurnBy == "" && held[next.Sessions[i].Agent] != "" {
						next.Sessions[i].TurnBy = held[next.Sessions[i].Agent]
					}
				}
			}
			return next, effects
		},
	}} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.h.compare(tc.step)
			if err == nil {
				t.Fatal("the comparison passed the faulted step")
			}
			d, ok := err.(*leancopy.Difference)
			if !ok {
				t.Fatalf("the comparison failed as %v, want a difference at an event", err)
			}
			t.Logf("the faulted step first differs at event %d, %s, in the %s", d.Index, d.Event.Kind, d.Field)
			if err := tc.h.compare(delivery.Step); err != nil {
				t.Fatalf("the unchanged step failed in the same run: %v", err)
			}
		})
	}
}
