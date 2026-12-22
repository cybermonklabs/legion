package gateway

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

var errBTWTimeout = errors.New("the by-the-way question did not finish before its deadline")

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
	keep := p.Tools
	if keep == nil {
		keep = []string{}
	}
	fork, err := c.createFork(ctx, actor, source, p.Cursor, keep, source.Spec.Workspace, true, forkKey("btw", sid, p.DeliveryID))
	if err != nil {
		return result, err
	}
	delivery := p.DeliveryID
	if delivery == "" {
		delivery = "btw:" + fork.ID.String()
	}
	in, err := promptInput([]acp.ContentBlock{acp.TextBlock(p.Question)}, delivery, nil, "")
	if err != nil {
		return result, err
	}
	seq, _, err := c.appendRequest(ctx, fork.ID, actor, event.KindInput, in, sessionlog.AppendOpts{})
	if err != nil {
		return result, err
	}
	var turn event.TurnEnded
	var fault string
	end, err := c.g.waitForEvent(waitCtx, fork.ID, seq+1, func(e event.Event) bool {
		switch e.Kind {
		case event.KindTurnEnded:
			turn, _ = event.Decode[event.TurnEnded](e.Body)
		case event.KindModelReply:
			r, err := event.Decode[event.ModelReply](e.Body)
			fault = ""
			if err == nil && r.Fault != nil {
				fault = r.Fault.Detail
			}
		}
		return e.Kind == event.KindSessionEnded
	})
	if errors.Is(context.Cause(waitCtx), errBTWTimeout) && err != nil {
		closeCtx, cancel := context.WithTimeout(c.ctx, 5*time.Second)
		defer cancel()
		close, closeErr := event.New(event.KindCloseRequested, event.AuthorGateway,
			event.CloseRequested{DeliveryID: "btw-timeout:" + fork.ID.String(), Reason: legionacp.ErrBTWTimeout})
		if closeErr != nil {
			return result, closeErr
		}
		if _, _, err := c.g.log.AppendInput(closeCtx, fork.ID, actor, close, sessionlog.AppendOpts{}); err != nil && !errors.Is(err, sessionlog.ErrEnded) {
			return result, logError(fork.ID, err)
		}
		return result, parameterError(fork.ID, legionacp.ErrBTWTimeout, errBTWTimeout.Error())
	}
	if err != nil {
		return result, logError(fork.ID, err)
	}
	body, err := event.Decode[event.SessionEnded](end.Body)
	if err != nil {
		return result, err
	}
	if turn.Code == event.CodeProviderError && unsupportedTools(fault) {
		return result, parameterError(fork.ID, legionacp.ErrToolsUnsupported, fault)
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
		SessionID: fork.ID.String(), Seq: end.Seq, Answer: answer.String(), Code: string(body.Code),
		Usage: turnEndedNote(fork.ID, end.Seq, turn).Usage,
	}, nil
}

func unsupportedTools(detail string) bool {
	// The recorded fault holds the provider-facing text, not the Go error chain.
	return strings.Contains(detail, agentloop.ErrToolChangeUnsupported.Error()) ||
		strings.Contains(detail, " has neither mid-conversation tool changes nor allowed tools, so it cannot limit its tools to ") &&
			strings.Contains(detail, " without changing the tools array")
}
