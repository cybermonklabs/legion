package driver

import (
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

// A rewind can win the log's row lock before an emitted StartTurn. Only a committed
// turn_started takes its inputs; leave the speculative turn's inputs for the rewind to copy.
func discardUncommittedStart(st core.State, e core.Event) core.State {
	if _, ok := e.(core.RewindRequested); ok && st.Phase == core.Starting &&
		st.Session == core.SessionOpen && st.Parent == "" && !st.OneTurn {
		st.Turn--
		st.Phase = core.Idle
		st.Waiting = slices.Concat(st.Started, st.Waiting)
		st.Started = nil
	}
	return st
}

func (s *session) rewind(e core.Rewind) error {
	ctx, log := s.ctx(), s.log()
	children, err := log.OpenChildren(ctx, s.id)
	if err != nil {
		return fmt.Errorf("read open children for rewind %d: %w", e.Request, err)
	}
	closed := []uuid.UUID{}
	if len(children) != 0 {
		line, err := log.Line(ctx, s.id, e.To)
		if err != nil {
			return fmt.Errorf("read the line at %d: %w", e.To, err)
		}
		for _, child := range children {
			if child.ParentSeq != 0 && !sessionlog.OnLine(line, child.ParentSeq) {
				closed = append(closed, child.ID)
			}
		}
	}
	at, err := reqctx.WindowAt(ctx, log, s.id, e.To, reqctx.AtOptions{})
	if err != nil {
		return fmt.Errorf("read the window at %d: %w", e.To, err)
	}
	state, f := s.at(s.fed)
	rw := event.RewindRef{RequestSeq: e.Request, ToSeq: e.To, ClosedChildren: closed, ClearedInputs: seqs(e.Cleared)}
	ev, err := reqctx.RewindCheckpoint(at, rw, s.fed, core.EncodeState(state), s.base)
	if err != nil {
		return err
	}
	cp, err := event.Decode[event.Checkpoint](ev.Body)
	if err != nil {
		return err
	}
	cp.Totals = f.totals
	if cp.Totals.ChangedFiles == nil {
		cp.Totals.ChangedFiles = []string{}
	}
	if f.turn.Turn > 0 {
		cp.Turn = &f.turn
	}
	checkpoint, err := event.New(event.KindCheckpoint, event.AuthorDriver, cp)
	if err != nil {
		return err
	}
	checkpoint.Raw = ev.Raw
	if err := s.writeEvent(checkpoint); err != nil {
		return err
	}
	return s.sendRewindCloses(rw.RequestSeq, rw.ToSeq, rw.ClosedChildren)
}

func (s *session) resumeRewindCloses() error {
	cp, err := s.log().NewestRewind(s.ctx(), s.id)
	if err != nil {
		return fmt.Errorf("find the last rewind: %w", err)
	}
	if cp == nil {
		return nil
	}
	return s.sendRewindCloses(cp.RewindRequest, cp.RewindTo, cp.ClosedChildren)
}

func (s *session) sendRewindCloses(request, to int64, children []uuid.UUID) error {
	if len(children) == 0 {
		return nil
	}
	actor := event.SessionActor(s.id)
	req, err := event.New(event.KindCloseRequested, event.AuthorDriver, event.CloseRequested{
		DeliveryID: sessionlog.RewindCloseDeliveryID(s.id, request),
		Reason:     fmt.Sprintf("the parent session %s was rewound to event %d", s.id, to),
	})
	if err != nil {
		return err
	}
	for _, child := range children {
		if _, _, err := s.log().AppendInput(s.ctx(), child, actor, req, sessionlog.AppendOpts{}); err != nil && !errors.Is(err, sessionlog.ErrEnded) {
			return fmt.Errorf("close child %s after rewind %d: %w", child, request, err)
		}
	}
	return nil
}
