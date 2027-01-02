package gateway

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

var errBTWTimeout = errors.New("the by-the-way question did not finish before its deadline")

type btwTurns struct {
	last    int
	matched event.TurnEnded
}

func (t *btwTurns) add(turn event.TurnEnded, input int64) {
	t.last = turn.Turn
	if slices.Contains(turn.InputSeqs, input) {
		t.matched = turn
	}
}

func (t btwTurns) matchesEnd() bool {
	return t.last != 0 && t.matched.Turn == t.last
}

func (c *conn) btw(ctx context.Context, actor event.Actor, p legionacp.BTWParams) (legionacp.BTWResult, error) {
	var result legionacp.BTWResult
	sid, err := sessionID(acp.SessionId(p.SessionID))
	if err != nil {
		return result, err
	}
	if strings.TrimSpace(p.Question) == "" {
		return result, invalidParams("question is required")
	}
	if p.DeadlineMS < 0 || p.DeadlineMS > math.MaxInt64/int64(time.Millisecond) {
		return result, invalidParams("deadlineMs must be a non-negative duration in milliseconds")
	}
	waitCtx := ctx
	if p.DeadlineMS != 0 {
		var cancel context.CancelFunc
		waitCtx, cancel = context.WithTimeoutCause(ctx, time.Duration(p.DeadlineMS)*time.Millisecond, errBTWTimeout)
		defer cancel()
	}
	source, err := c.forkSource(ctx, sid, actor)
	if err != nil {
		return result, err
	}
	if source.State == sessionlog.StateEnded {
		return result, endedError(sid, "the by-the-way question's source session has ended")
	}
	keep := p.Tools
	if keep == nil {
		keep = []string{}
	}
	fid, _, err := c.createFork(ctx, actor, source, p.Cursor, keep, source.Spec.Workspace, false, true, forkKey("btw", sid, p.DeliveryID))
	if err != nil {
		return result, err
	}
	delivery := p.DeliveryID
	if delivery == "" {
		delivery = "btw:" + fid.String()
	}
	in := event.Input{DeliveryID: delivery, Source: event.SourceACP, Wake: true, Items: []event.Item{event.Text(event.RoleUser, p.Question)}}
	// Once the fork exists, a lost connection must not leave it without either a question
	// or a close request. The request context still bounds how long the caller waits.
	appendCtx, cancelAppend := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	seq, _, err := c.appendRequestWithWait(appendCtx, appendCtx, fid, actor, event.KindInput, in, sessionlog.AppendOpts{})
	cancelAppend()
	if err != nil {
		// A conflicting delivery already has a question; do not close it on another relay's retry.
		if !errors.Is(err, sessionlog.ErrDeliveryTaken) && !errors.Is(err, sessionlog.ErrEnded) {
			if closeErr := c.closeBTW(ctx, fid, actor, "btw-failed:"+fid.String(), "the question could not be committed"); closeErr != nil {
				c.g.opts.Logger.Error("gateway: close a by-the-way fork after a refused question", "session", fid, "error", closeErr)
			}
		}
		return result, logError(fid, err)
	}
	var turns btwTurns
	var fault string
	var faultTurn int
	end, err := c.g.waitForEvent(waitCtx, fid, seq+1, func(e event.Event) bool {
		switch e.Kind {
		case event.KindTurnEnded:
			if turn, err := event.Decode[event.TurnEnded](e.Body); err == nil {
				turns.add(turn, seq)
			}
		case event.KindModelReply:
			r, err := event.Decode[event.ModelReply](e.Body)
			fault = ""
			if err == nil && r.Fault != nil {
				fault = r.Fault.Detail
				faultTurn = r.Turn
			}
		}
		return e.Kind == event.KindSessionEnded
	})
	if errors.Is(context.Cause(waitCtx), errBTWTimeout) && err != nil {
		if err := c.closeBTW(ctx, fid, actor, "btw-timeout:"+fid.String(), legionacp.ErrBTWTimeout); err != nil {
			return result, err
		}
		return result, parameterError(fid, legionacp.ErrBTWTimeout, errBTWTimeout.Error())
	}
	if err != nil {
		return result, logError(fid, err)
	}
	if !turns.matchesEnd() {
		return result, endedError(fid, "the by-the-way fork ended without a result for its own input")
	}
	turn := turns.matched
	body, err := event.Decode[event.SessionEnded](end.Body)
	if err != nil {
		return result, err
	}
	if turn.Code == event.CodeProviderError && faultTurn == turn.Turn && agentloop.ToolChangeUnsupportedText(fault) {
		return result, parameterError(fid, legionacp.ErrToolsUnsupported, fault)
	}
	var answer strings.Builder
	for _, item := range body.FinalMessage {
		if item.Type == event.ItemMessage {
			for _, part := range item.Content {
				answer.WriteString(partText(part))
			}
		}
	}
	return legionacp.BTWResult{
		SessionID: fid.String(), Seq: end.Seq, Answer: answer.String(), Code: string(body.Code),
		Usage: turnEndedNote(fid, end.Seq, turn).Usage,
	}, nil
}

func (c *conn) closeBTW(ctx context.Context, sid uuid.UUID, actor event.Actor, delivery, reason string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	ev, err := event.New(event.KindCloseRequested, event.AuthorGateway, event.CloseRequested{DeliveryID: delivery, Reason: reason})
	if err != nil {
		return err
	}
	if _, _, err := c.g.log.AppendInput(ctx, sid, actor, ev, sessionlog.AppendOpts{}); err != nil && !errors.Is(err, sessionlog.ErrEnded) {
		return logError(sid, err)
	}
	return nil
}
