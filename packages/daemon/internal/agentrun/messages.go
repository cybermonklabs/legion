package agentrun

import (
	"context"
	"errors"
	"slices"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/acphub"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/backoff"
)

const (
	slowestLate = time.Minute
)

type message struct {
	actor   string
	turn    *turn
	going   bool
	steered bool
}

func (a asked) Steer(ctx context.Context, m acphub.Message) (answer legionacp.SteeringResult, refusal *acp.RequestError) {
	if refusal := a.refuses(m); refusal != nil {
		return answer, refusal
	}
	m.Blocks = a.taken(m.Blocks)
	for {
		in, refusal := a.wentIn(ctx, m)
		switch {
		case refusal != nil:
			return answer, refusal
		case in:
			return legionacp.SteeringResult{Outcome: legionacp.OutcomeInjected}, nil
		}
		a.mu.Lock()
		changed, t := a.changed, a.turn
		switch {
		case a.messages[m.ID] != nil:
			a.mu.Unlock()
			continue
		case a.free():
			answer = legionacp.SteeringResult{Outcome: legionacp.OutcomePromptRequired, Reason: legionacp.ReasonNoRunningTurn}
			if a.stopHolds(m.ID) {
				answer.Reason = legionacp.ReasonStopped
			}
			a.mu.Unlock()
			return answer, nil
		case t == nil || a.rewinding || t.stopped || t.ending != nil || !t.sent && t.kind != journal.KindProgram:
			a.mu.Unlock()
			if refusal := await(ctx, changed); refusal != nil {
				return answer, refusal
			}
			continue
		case a.commands[commandIn(m.Blocks)]:
			a.mu.Unlock()
			return legionacp.SteeringResult{Outcome: legionacp.OutcomePromptRequired, Reason: legionacp.ReasonCommand}, nil
		}
		if err := a.failure(a.journal.Steer(m.ID)); err != nil {
			a.mu.Unlock()
			return answer, internal(err)
		}
		a.messages[m.ID] = &message{actor: m.Actor, turn: t, going: true, steered: true}
		a.steering++
		session := a.session
		a.mu.Unlock()

		err := session.Steer(a.life, m.Blocks, nil)
		took := err == nil || errors.Is(err, acpclient.ErrSteerStartedTurn)
		a.mu.Lock()
		a.steering--
		if took {
			a.messages[m.ID].going = false
			a.released(t, m.ID)
			a.hub.Message(m)
			a.watchers.Go(func() { a.watchMessage(t, m) })
		} else {
			delete(a.messages, m.ID)
		}
		a.notify()
		a.mu.Unlock()
		switch {
		case took:
			return legionacp.SteeringResult{Outcome: legionacp.OutcomeInjected}, nil
		case !errors.Is(err, acpclient.ErrIdle) && !errors.Is(err, acpclient.ErrNoSteering) && !errors.Is(err, acpclient.ErrSteerRefused):
			return answer, internal(err)
		}
	}
}

func (a asked) Prompt(ctx context.Context, m acphub.Message) (acp.StopReason, *acp.RequestError) {
	if refusal := a.refuses(m); refusal != nil {
		return "", refusal
	}
	m.Blocks = a.taken(m.Blocks)
	for {
		in, refusal := a.wentIn(ctx, m)
		if refusal != nil {
			return "", refusal
		}
		a.mu.Lock()
		changed, t, held := a.changed, a.turn, a.messages[m.ID]
		switch {
		case held != nil:
		case in:
			a.mu.Unlock()
			return a.stopReason(a.journal.Message(m.ID).Turn), nil
		case a.free() && a.stopHolds(m.ID):
			a.mu.Unlock()
			return "", acp.NewInvalidRequest(map[string]string{"reason": legionacp.ReasonStopped})
		case a.free() && !a.owes():
			if err := a.begin(journal.KindWork, m.ID, m.Blocks); err != nil {
				a.mu.Unlock()
				return "", internal(err)
			}
			held = &message{actor: m.Actor, turn: a.turn}
			a.messages[m.ID] = held
		case t != nil:
			a.mu.Unlock()
			return "", acp.NewInvalidRequest(map[string]string{"reason": "session_busy", "turn": t.id})
		default:
			a.mu.Unlock()
			if refusal := await(ctx, changed); refusal != nil {
				return "", refusal
			}
			continue
		}
		a.mu.Unlock()
		if refusal := await(ctx, held.turn.done); refusal != nil {
			return "", refusal
		}
		return held.turn.stopReason(), nil
	}
}

func (r *runner) released(t *turn, id string) {
	if r.turn != t || t.stopped || !r.journal.Message(id).Dropped {
		return
	}
	if err := r.failure(r.journal.Took(id)); err != nil {
		r.log.Error("the stop still holds a message that the program took", "message", id, "error", err)
	}
}

func (r *runner) stopHolds(id string) bool {
	if !r.journal.Message(id).Dropped {
		return false
	}
	r.hub.MessageState(id, legionacp.MessageDropped)
	return true
}

func (r *runner) stopReason(turn string) acp.StopReason {
	if end, known := r.journal.End(turn); known {
		return stopReason(end.Ending)
	}
	return acp.StopReasonEndTurn
}

func (a asked) wentIn(ctx context.Context, m acphub.Message) (bool, *acp.RequestError) {
	for looked := false; ; {
		a.mu.Lock()
		changed, held, saved := a.changed, a.messages[m.ID], a.journal.Message(m.ID)
		runs := a.turn != nil && a.turn.id == saved.Turn
		switch {
		case a.closing || a.session == nil:
			a.mu.Unlock()
			return false, acp.NewInternalError(map[string]string{"reason": legionacp.ErrSessionEnded})
		case saved.TakenBack:
			a.mu.Unlock()
			return false, acp.NewInvalidRequest(map[string]string{"reason": legionacp.ReasonTakenBack})
		case saved.State == journal.MessageStarted:
			if !looked {
				a.hub.MessageState(m.ID, legionacp.MessageSaved)
			}
			a.mu.Unlock()
			return true, nil
		case held != nil && !held.going && (held.turn.runs() || held.steered && !saved.Dropped):
			a.mu.Unlock()
			return true, nil
		case held == nil && saved.State == journal.MessageUnknown:
			a.mu.Unlock()
			return false, nil
		}
		a.mu.Unlock()
		switch {
		case held != nil || runs:
			if refusal := await(ctx, changed); refusal != nil {
				return false, refusal
			}
		case looked:
			return false, internal(errors.New("the conversation cannot be read"))
		case a.absent(launcherwire.TurnRequest{Message: m.ID, Blocks: m.Blocks}, saved, m.Actor):
			return false, nil
		default:
			looked = true
		}
	}
}

func (r *runner) watchMessage(t *turn, m acphub.Message) {
	sought := Sought{Blocks: m.Blocks, Since: r.journal.Message(m.ID).Window.Since}
	late := 0
	for wait := firstLook; ; {
		over := r.over(t)
		shown, read := r.shows(t.conversation, sought)
		if shown && r.prove(t.id, written{Conversation: t.conversation, Delivery: m.ID, Actor: m.Actor}, sought) {
			return
		}
		most := slowestLook
		if over {
			if late++; late == 1 {
				wait = firstLook
			}
			if late >= missedLooks && r.settleMessage(t, m, read) {
				return
			}
			most = slowestLate
		}
		if late < missedLooks {
			if backoff.Sleep(r.life, wait) != nil {
				return
			}
		} else if r.turnEnds(wait) {
			late = 0
		} else if r.life.Err() != nil {
			return
		}
		wait = min(2*wait, most)
	}
}

func (r *runner) turnEnds(within time.Duration) bool {
	ctx, done := context.WithTimeout(r.life, within)
	defer done()
	for busy := false; ; {
		r.mu.Lock()
		changed, free := r.changed, r.free()
		r.mu.Unlock()
		if free && busy {
			return true
		}
		busy = !free
		if await(ctx, changed) != nil {
			return false
		}
	}
}

func (r *runner) settleMessage(t *turn, m acphub.Message, read bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch message := r.journal.Message(m.ID); {
	case message.State == journal.MessageStarted:
		return true
	case message.Dropped:
		r.forgetMessage(t, m.ID, read)
		return true
	case !read || !r.free() || r.owes():
		return false
	}
	if err := r.begin(journal.KindWork, m.ID, m.Blocks); err != nil {
		r.log.Error("the turn for a message that the last one did not read did not start", "message", m.ID, "turn", t.id, "error", err)
		return false
	}
	r.messages[m.ID] = &message{actor: m.Actor, turn: r.turn}
	return true
}

func (r *runner) forgetMessage(t *turn, id string, certain bool) {
	if m := r.messages[id]; m == nil || m.turn != t {
		return
	}
	delete(r.messages, id)
	if certain && r.journal.Message(id).Dropped {
		r.hub.MessageState(id, legionacp.MessageDropped)
	}
	r.notify()
}

func (r *runner) writer(id string) string {
	if id == "" || slices.ContainsFunc(r.items, func(it *item) bool { return it.id == id }) {
		return legionacp.ActorLegion
	}
	if m := r.messages[id]; m != nil {
		return m.actor
	}
	return ""
}

func await(ctx context.Context, ready <-chan struct{}) *acp.RequestError {
	select {
	case <-ready:
		return nil
	case <-ctx.Done():
		return internal(ctx.Err())
	}
}

func internal(err error) *acp.RequestError {
	return acp.NewInternalError(map[string]string{"error": err.Error()})
}
