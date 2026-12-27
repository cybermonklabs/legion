package catchup

import (
	"context"

	"github.com/sjawhar/envoy/internal/bus"
)

// sendCopy keeps lease selection, the send hold and the send lock before the final decision, so
// no lease change or hold can separate that decision from the send. A decision whose applied copy,
// or the newest read of the copies beside it, moved before it ended is made again.
func (s *Service) sendCopy(ctx context.Context, msg bus.SubjectWrite, decide func(passView) (bus.SubjectWrite, copyVerdict, error)) (copyVerdict, error) {
	return s.sendCopyUsing(ctx, msg, decide, false)
}

func (s *Service) sendAnswerCopy(ctx context.Context, msg bus.SubjectWrite, decide func(passView) (bus.SubjectWrite, copyVerdict, error)) (copyVerdict, error) {
	return s.sendCopyUsing(ctx, msg, decide, true)
}

func (s *Service) sendCopyUsing(ctx context.Context, msg bus.SubjectWrite, decide func(passView) (bus.SubjectWrite, copyVerdict, error), answer bool) (copyVerdict, error) {
	verdict := copyWait
	var view passView
	unchanged := func() bool {
		current := s.applied()
		return current.Identity == view.Identity && current.Seq == view.Seq && current.read == view.read
	}
	var afterCheck func() bool
	if answer {
		afterCheck = unchanged
	}
	_, err := s.sendSelected(ctx, msg, func() (bus.SubjectWrite, bool, error) {
		for {
			if err := ctx.Err(); err != nil {
				return bus.SubjectWrite{}, false, err
			}
			view = s.applied()
			write, decided, err := decide(view)
			if !unchanged() {
				continue
			}
			verdict = decided
			return write, err == nil && decided == copySend, err
		}
	}, afterCheck)
	return verdict, err
}
