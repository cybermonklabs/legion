package gateway

import (
	"context"
	"fmt"
	"slices"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

func (c *conn) Prompt(_ context.Context, params acp.PromptRequest) (_ acp.PromptResponse, err error) {
	defer c.asRefusal(&err)
	arrival := arrivalOf(params.Meta)
	defer c.committed(string(params.SessionId), arrival)
	if hook := c.g.opts.beforePromptHandler; hook != nil {
		hook()
	}
	actor, err := c.actorOf(params.Meta)
	if err != nil {
		return acp.PromptResponse{}, actorError(string(params.SessionId), actor, err)
	}
	sid, err := sessionID(params.SessionId)
	if err != nil {
		return acp.PromptResponse{}, err
	}
	meta, err := readPromptMeta(params.Meta)
	if err != nil {
		return acp.PromptResponse{}, err
	}
	if meta.wake != nil && !*meta.wake {
		return acp.PromptResponse{}, invalidParams("session/prompt always wakes its session; send a quiet input with %s", legionacp.MethodSubmit)
	}
	in, err := promptInput(params.Prompt, meta.deliveryID, nil, meta.source)
	if err != nil {
		return acp.PromptResponse{}, err
	}
	mark, err := c.receipt(arrival)
	if err != nil {
		return acp.PromptResponse{}, logError(sid, err)
	}
	in.ReceivedAfter = &mark
	if err := c.g.log.Permit(c.ctx, sid, actor, access.Read); err != nil {
		return acp.PromptResponse{}, logError(sid, err)
	}
	c.mu.Lock()
	s := c.streams[sid]
	c.mu.Unlock()
	if s != nil {
		select {
		case <-s.failed:
			if s.failure != nil {
				return acp.PromptResponse{}, s.failure
			}
		default:
		}
	}
	c.own(in.DeliveryID)
	seq, dup, err := c.appendPrompt(c.ctx, sid, actor, in, sessionlog.AppendOpts{RequireRunnable: true})
	c.committed(string(params.SessionId), arrival)
	if err != nil {
		return acp.PromptResponse{}, err
	}
	end, err := c.waitTurn(sid, seq, dup)
	if err != nil {
		return acp.PromptResponse{}, err
	}
	if end.stopped != nil {
		resp := acp.PromptResponse{StopReason: acp.StopReasonCancelled}
		note := legionacp.StopComplete{
			SessionID: sid.String(), Seq: end.seq, RequestSeq: end.stopped.RequestSeq,
			DeliveryID: end.stopped.DeliveryID, SettledInputSeqs: end.stopped.SettledInputSeqs,
		}
		if err := resp.Meta.Set(legionacp.KeyStopped, note); err != nil {
			return acp.PromptResponse{}, err
		}
		return resp, nil
	}
	reason, _ := legionacp.StopReason(string(end.body.Code))
	resp := acp.PromptResponse{StopReason: reason, Usage: usage(end.body.Usage)}
	note := turnEndedNote(sid, end.seq, end.body)
	note.InputSeq = seq
	if err := resp.Meta.Set(legionacp.KeyTurnEnded, note); err != nil {
		return acp.PromptResponse{}, err
	}
	return resp, nil
}
func (c *conn) waitTurn(sid uuid.UUID, seq int64, dup bool) (turnEnd, error) {
	inputs, err := c.g.log.Range(c.ctx, sid, seq, seq)
	if err != nil {
		return turnEnd{}, logError(sid, err)
	}
	if len(inputs) != 1 || inputs[0].Seq != seq {
		return turnEnd{}, internal(fmt.Errorf("input at sequence %d was not found", seq))
	}
	if end, ok := answers(inputs[0], seq); ok {
		return end, nil
	}
	c.mu.Lock()
	s, ok := c.streams[sid]
	if ok {
		s.waitRefs++
	}
	retired := c.ended[sid]
	c.mu.Unlock()
	if !ok && (dup || retired) {
		end, found, next, err := c.scanEnd(sid, seq)
		if err != nil || found {
			return end, err
		}
		s = c.waitStream(sid, next)
	} else if !ok {
		s = c.waitStream(sid, seq)
	}
	defer c.releaseWait(s)
	return s.waitTurn(c.ctx, seq)
}
func (c *conn) scanEnd(sid uuid.UUID, seq int64) (turnEnd, bool, int64, error) {
	next := seq + 1
	for {
		evs, err := c.g.log.Range(c.ctx, sid, next, next+pageSize-1)
		if err != nil {
			return turnEnd{}, false, 0, logError(sid, err)
		}
		for _, ev := range evs {
			if end, ok := answers(ev, seq); ok {
				return end, true, 0, nil
			}
			next = ev.Seq + 1
		}
		if len(evs) < pageSize {
			return turnEnd{}, false, next, nil
		}
	}
}
func answers(ev event.Event, seq int64) (turnEnd, bool) {
	switch ev.Kind {
	case event.KindInput:
		if ev.Seq == seq {
			input, err := event.Decode[event.Input](ev.Body)
			if err == nil && input.SettledBy != 0 {
				return turnEnd{stopped: &event.StopComplete{RequestSeq: input.SettledBy}}, true
			}
		}
	case event.KindStopComplete:
		stop, err := event.Decode[event.StopComplete](ev.Body)
		if err == nil && slices.Contains(stop.SettledInputSeqs, seq) {
			return turnEnd{seq: ev.Seq, stopped: &stop}, true
		}
	case event.KindTurnEnded:
		end, err := event.Decode[event.TurnEnded](ev.Body)
		if err == nil && slices.Contains(end.InputSeqs, seq) {
			return turnEnd{seq: ev.Seq, body: end}, true
		}
	}
	return turnEnd{}, false
}
