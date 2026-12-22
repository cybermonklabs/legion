package gateway

import (
	"context"
	"errors"
	"fmt"
	"slices"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

func (c *conn) rewind(ctx context.Context, actor event.Actor, p legionacp.RewindParams, meta acp.Meta) (legionacp.RewindResult, error) {
	var result legionacp.RewindResult
	sid, err := sessionID(acp.SessionId(p.SessionID))
	if err != nil {
		return result, err
	}
	var headSeq int64
	if err := metaValue(meta, legionacp.KeyHeadSeq, &headSeq); err != nil {
		return result, err
	}
	if err := c.g.log.Permit(ctx, sid, actor, access.Rewind); err != nil {
		return result, logError(sid, err)
	}
	head, err := c.g.log.Head(ctx, sid)
	if err != nil {
		return result, logError(sid, err)
	}
	if headSeq < 1 || headSeq > head.HeadSeq {
		return result, invalidParams("_meta %s must be an integer from 1 through %d", legionacp.KeyHeadSeq, head.HeadSeq)
	}
	point, err := c.cursorPoint(ctx, sid, p.CursorID, headSeq, sessionlog.ErrRewindPoint)
	if err != nil {
		return result, err
	}
	ev, err := event.New(event.KindRewindRequested, event.AuthorGateway, event.RewindRequested{ToSeq: point, HeadSeq: headSeq})
	if err != nil {
		return result, err
	}
	request, _, err := c.g.log.AppendInput(ctx, sid, actor, ev, sessionlog.AppendOpts{})
	switch {
	case errors.Is(err, sessionlog.ErrHeadMoved):
		now, err := c.g.log.Head(ctx, sid)
		if err != nil {
			return result, logError(sid, err)
		}
		return result, acp.NewInvalidParams(legionacp.ErrorData{Code: legionacp.ErrHeadMoved, SessionID: sid.String(), HeadSeq: now.HeadSeq, Detail: sessionlog.ErrHeadMoved.Error()})
	case errors.Is(err, sessionlog.ErrEnded):
		return result, parameterError(sid, legionacp.ErrSessionEnded, err.Error())
	case err != nil:
		return result, logError(sid, err)
	}
	outcome, err := c.g.waitForEvent(ctx, sid, request+1, func(ev event.Event) bool {
		if ev.Kind == event.KindSessionEnded {
			return true
		}
		r := rewindRef(ev)
		return r != nil && r.RequestSeq == request
	})
	if err != nil {
		return result, logError(sid, err)
	}
	if outcome.Kind == event.KindSessionEnded {
		body, err := event.Decode[struct {
			RefusedRewinds []int64 `json:"refused_rewinds"`
		}](outcome.Body)
		if err == nil && slices.Contains(body.RefusedRewinds, request) {
			return legionacp.RewindResult{Reason: "the session closed before the rewind ran"}, nil
		}
		return result, acp.NewInternalError(legionacp.ErrorData{
			Code: legionacp.ErrInternal, SessionID: sid.String(),
			Detail: fmt.Sprintf("session ended without an outcome for rewind request %d", request),
		})
	}
	confirmed, err := c.g.log.ConfirmRewound(ctx, sid, request)
	if err != nil {
		return result, logError(sid, err)
	}
	if confirmed != outcome.Seq {
		return result, fmt.Errorf("rewind request %d committed checkpoint %d but confirmation returned %d", request, outcome.Seq, confirmed)
	}
	return legionacp.RewindResult{Rewound: true}, nil
}

// Decode just the rewind reference: checkpoint windows can be large and this path does not use them.
func rewindRef(ev event.Event) *event.RewindRef {
	if ev.Kind != event.KindCheckpoint {
		return nil
	}
	cp, err := event.Decode[struct {
		Rewind *event.RewindRef `json:"rewind"`
	}](ev.Body)
	if err != nil {
		return nil
	}
	return cp.Rewind
}

func (c *conn) waitForRewinds(ctx context.Context, sid uuid.UUID) error {
	return c.g.waitOnSession(ctx, sid, func() (bool, error) {
		head, err := c.g.log.Head(ctx, sid)
		if err != nil {
			return false, err
		}
		return len(head.PendingRewinds) == 0 || head.State == sessionlog.StateEnded, nil
	})
}
