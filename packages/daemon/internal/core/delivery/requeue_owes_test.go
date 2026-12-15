package delivery_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
)

// A started task that its worker's session must be sent again is owed again: R7's table opens a
// deliver obligation when "the worker's own turn ends with the task still owed" (core.DeliverBound,
// internal/core/core.go). The task's first obligation closed as started when its turn began, so the
// requeue must open a new episode. A requeue that opens none leaves the task owed with no deadline
// and no owner to tell.
func TestARequeuedStartedTaskOpensADeliverObligation(t *testing.T) {
	const worker, task = "LEG-7/implementer", "T1"
	subject := worker + "/" + task

	type run struct {
		l       delivery.Limits
		s       delivery.State
		effects []delivery.Effect
	}
	step := func(t *testing.T, r *run, e delivery.Event) {
		t.Helper()
		r.s, r.effects = delivery.Step(r.l, r.s, e)
	}
	effectOf := func(t *testing.T, r *run, kind delivery.EffectKind) core.EffectID {
		t.Helper()
		for _, f := range r.effects {
			if f.Kind == kind {
				return f.ID
			}
		}
		t.Fatalf("setup: no %s effect among %+v", kind, r.effects)
		return 0
	}
	// started is the worker up and told of, its task T1 ready, rendered, accepted and in a turn: the
	// task's first deliver obligation has closed as started.
	started := func(t *testing.T) *run {
		t.Helper()
		r := &run{l: delivery.Defaults()}
		step(t, r, delivery.NewFacts(1000, worker, delivery.Facts{Launch: 1, Ready: true, Sendable: true, Recipient: true,
			Owner: "ctl", Owners: []string{"ctl"}}))
		step(t, r, delivery.NewUp(1000, delivery.Up{Agent: worker, Launch: 1}))
		step(t, r, delivery.NewTaskReady(2000, delivery.TaskReady{Task: task, Agent: worker}))
		step(t, r, delivery.NewRendered(2100, delivery.Rendered{Effect: effectOf(t, r, delivery.EffectRender), Digest: "d"}))
		step(t, r, delivery.NewPromptAnswer(2200, delivery.PromptAnswer{Effect: effectOf(t, r, delivery.EffectPrompt),
			Outcome: delivery.AnswerAccepted}))
		step(t, r, delivery.NewTurnStarted(2300, delivery.Turn{Agent: worker, Launch: 1, Obs: delivery.Obs{Conn: 1, Frame: 1}}))
		closed := false
		for _, f := range r.effects {
			closed = closed || (f.Kind == delivery.EffectClose && f.Close.Subject == subject && f.Close.Outcome == core.Started)
		}
		if !closed || len(r.s.Owed) != 0 || len(r.s.Tasks) != 1 || !r.s.Tasks[0].Started {
			t.Fatalf("setup: want T1 started with its obligation closed as started and nothing owed, have effects %+v, owed %+v, tasks %+v",
				r.effects, r.s.Owed, r.s.Tasks)
		}
		return r
	}
	// owedAgain checks that the last step put T1 back to be sent and opened a deliver obligation for it.
	owedAgain := func(t *testing.T, r *run, bound core.Bound) {
		t.Helper()
		if len(r.s.Tasks) != 1 || r.s.Tasks[0].ID != task || !r.s.Tasks[0].Started || r.s.Tasks[0].Withdrawn != "" {
			t.Fatalf("setup: want T1 started, kept and not withdrawn, have %+v", r.s.Tasks)
		}
		if r.s.Tasks[0].Phase == delivery.TaskRunning || r.s.Tasks[0].Phase == delivery.TaskAccepted {
			t.Fatalf("setup: want T1 back to be sent, have it %s", r.s.Tasks[0].Phase)
		}
		var opened *core.Open
		for _, f := range r.effects {
			if f.Kind == delivery.EffectOpen && f.Open.Kind == delivery.KindDeliver && f.Open.Subject == subject {
				o := f.Open
				opened = &o
			}
		}
		if opened == nil {
			var kinds []delivery.EffectKind
			for _, f := range r.effects {
				kinds = append(kinds, f.Kind)
			}
			t.Errorf("T1 is owed to its worker again (%s) and the step opened no deliver obligation for it; its effects are %v",
				r.s.Tasks[0].Phase, kinds)
		} else if bound != "" && opened.WorkLimit != bound {
			t.Errorf("T1's new deliver obligation has work limit %q, want %q", opened.WorkLimit, bound)
		}
		owed := false
		for _, o := range r.s.Owed {
			owed = owed || (o.Kind == delivery.KindDeliver && o.Subject == subject)
		}
		if !owed {
			t.Errorf("T1 is owed to its worker again and the core holds no deliver obligation for it: owed %+v", r.s.Owed)
		}
	}

	// The turn ends with no result (expireNoResult, internal/core/delivery/step.go): at the result
	// bound T1 is sent again to the worker's running session.
	t.Run("turn ends with no result", func(t *testing.T) {
		r := started(t)
		step(t, r, delivery.NewTurnEnded(2400, delivery.Turn{Agent: worker, Launch: 1, Obs: delivery.Obs{Conn: 1, Frame: 2}}))
		step(t, r, delivery.NewTick(8000))
		owedAgain(t, r, core.DeliverBound)
	})
	// The runner restarts while the turn runs: the turn is in doubt (expireDoubt), and at the doubt's
	// bound T1 is queued again.
	t.Run("restart puts the turn in doubt", func(t *testing.T) {
		r := started(t)
		step(t, r, delivery.NewRestart(3000))
		step(t, r, delivery.NewTick(8100))
		owedAgain(t, r, "")
	})
	// Control: the session goes down during the turn; that requeue calls requeued and opens one.
	t.Run("control: the session goes down", func(t *testing.T) {
		r := started(t)
		step(t, r, delivery.NewDown(3000, delivery.Down{Agent: worker, Launch: 1, Cause: "died"}))
		owedAgain(t, r, "")
	})
}
