package catchup

import (
	"context"

	"github.com/sjawhar/envoy/internal/bus"
)

// sendCopy keeps lease selection, the send hold and the send lock before the final decision, so
// no lease change or hold can separate that decision from the send.
func (s *Service) sendCopy(ctx context.Context, msg bus.SubjectWrite, decide func(passView) (bus.SubjectWrite, copyVerdict, error)) (copyVerdict, error) {
	verdict := copyWait
	_, err := s.sendDecided(ctx, msg, func() (bus.SubjectWrite, bool, error) {
		for {
			if err := ctx.Err(); err != nil {
				return bus.SubjectWrite{}, false, err
			}
			view := s.applied()
			write, decided, err := decide(view)
			current := s.applied()
			if current.Identity != view.Identity || current.Seq != view.Seq {
				continue
			}
			verdict = decided
			return write, err == nil && decided == copySend, err
		}
	})
	return verdict, err
}
