package driver

import (
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

type manualCompaction struct {
	seq       int64
	method    event.Method
	cancelled bool
	recovered bool
	deferTurn int64
}

func (s *session) setManualCompaction(ev event.Event) error {
	req, err := event.Decode[event.CompactRequested](ev.Body)
	if err != nil {
		return fmt.Errorf("decode compact request %d: %w", ev.Seq, err)
	}
	s.manual = manualCompaction{seq: ev.Seq, method: req.Method}
	return nil
}

func (s *session) restoreManualCompaction() error {
	if !s.head.CompactPending {
		return nil
	}
	if s.head.CompactSeq <= 0 {
		return fmt.Errorf("%w: pending manual compaction has no request sequence", sessionlog.ErrHistory)
	}
	seq := s.head.CompactSeq
	events, err := s.log().Range(s.ctx(), s.id, seq, seq)
	if err != nil {
		return err
	}
	if len(events) != 1 || events[0].Seq != seq || events[0].Kind != event.KindCompactRequested {
		return fmt.Errorf("%w: pending compaction %d has no request", sessionlog.ErrHistory, seq)
	}
	if err := s.setManualCompaction(events[0]); err != nil {
		return err
	}
	if seq < s.fed {
		events, err := s.log().Range(s.ctx(), s.id, seq+1, s.fed)
		if err != nil {
			return err
		}
		for _, ev := range events {
			if ev.Kind == event.KindCancelRequested {
				s.manual.cancelled = true
			}
		}
	}
	s.manual.recovered = true
	return nil
}

func (s *session) observeManualCompaction(ev event.Event, live bool) error {
	if live && ev.Kind == event.KindCompactRequested {
		return s.setManualCompaction(ev)
	}
	if s.manual.seq == 0 || ev.Seq <= s.manual.seq {
		return nil
	}
	switch ev.Kind {
	case event.KindCancelRequested:
		s.manual.cancelled = true
	case event.KindCheckpoint, event.KindCompactionFailed:
		b, err := event.Decode[struct {
			RequestSeq int64 `json:"request_seq"`
		}](ev.Body)
		if err != nil {
			return err
		}
		if b.RequestSeq == s.manual.seq {
			s.manual = manualCompaction{}
		}
	}
	return nil
}

func (s *session) startManualCompaction() (bool, error) {
	req := s.manual
	if req.seq == 0 || s.model != nil || s.state.Compacting {
		return false, nil
	}
	fail := func(reason string) error {
		return s.write(event.KindCompactionFailed, event.CompactionFailed{
			RequestSeq: req.seq, Order: []event.Method{}, Attempts: []event.Attempt{}, Reason: reason,
		})
	}
	if len(s.state.Stops) != 0 || len(s.state.Held) != 0 {
		return true, fail(event.ReasonStopping)
	}
	if req.cancelled {
		return true, fail("the compaction was cancelled before it started")
	}
	if req.deferTurn != 0 && req.deferTurn == s.state.Turn && s.state.Phase != core.Idle {
		return false, nil
	}
	boundary, reason := core.CompactionBoundary(s.state)
	if reason != "" {
		if reason == core.ReasonNothingToCompact && req.recovered && s.state.Phase == core.Running &&
			s.state.Calling && len(s.state.Started) > 0 && s.state.Started[0] < req.seq {
			s.manual.deferTurn = s.state.Turn
			return false, nil
		}
		return true, fail(reason)
	}
	return true, s.compactWithOptions(core.Compact{Method: string(req.method), CoversTo: boundary}, compactionOptions{requestSeq: req.seq})
}
