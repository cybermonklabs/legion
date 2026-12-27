package driver

import (
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

func (s *session) admitAutomaticCompaction(c *compaction) (bool, error) {
	window := sessionlog.AutomaticWindow{
		HeadSeq:     s.fed,
		CoversToSeq: c.e.CoversTo,
		Methods:     c.order,
		Digest:      c.head.Digest,
	}
	reserved, err := s.log().ReserveAutomaticCompaction(s.ctx(), s.id, s.lease.epoch, window)
	switch {
	case err == nil:
		c.options.reservation = reserved.ID
		return true, nil
	case errors.Is(err, sessionlog.ErrRecapture), errors.Is(err, sessionlog.ErrHeadMoved),
		errors.Is(err, sessionlog.ErrStopping), errors.Is(err, sessionlog.ErrCompactionBusy):
		return false, s.rollBackAutomaticCompaction()
	}
	return false, fmt.Errorf("reserve automatic compaction: %w", err)
}

func (s *session) rollBackAutomaticCompaction() error {
	s.recaptured = true
	for _, eff := range s.apply(core.CompactFailed{Interrupted: true}) {
		if err := s.do(eff); err != nil {
			return err
		}
	}
	return s.catchUp()
}

func (s *session) writeAutomaticOutcome(reservation uuid.UUID, ev event.Event) error {
	seq, err := s.log().CommitAutomaticCompaction(s.ctx(), s.id, s.lease.epoch, reservation, ev)
	for errors.Is(err, sessionlog.ErrCommitOutcomeUnknown) {
		if s.lease.isLost() || s.ctx().Err() != nil {
			return err
		}
		seq, err = s.log().CommitAutomaticCompaction(s.ctx(), s.id, s.lease.epoch, reservation, ev)
	}
	if err != nil {
		return fmt.Errorf("commit %s for the automatic compaction: %w", ev.Kind, err)
	}
	s.fed = max(s.fed, seq)
	return s.catchUp()
}
