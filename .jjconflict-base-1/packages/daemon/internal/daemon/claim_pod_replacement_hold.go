package daemon

import (
	"context"
	"errors"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A successful replacement can delete its notice record before shutdown frames arrive.
// Recovery therefore reads preparations independently of those records, including a memory
// hold whose release committed but whose acknowledgement was lost.
func (s *supervision) reconcilePodReplacementHolds(ctx context.Context, claims []supervise.Claim) {
	reader, ok := s.runtime.(runtime.ActReader)
	if !ok {
		return
	}
	for i := range claims {
		c := &claims[i]
		s.reconcilePodReplacementHold(ctx, reader, c)
		if m, ok := s.supervisor.Machine(c.Token); ok {
			view := m.Published()
			if view.PodReplacement != c.PodReplacement {
				s.reconcilePodReplacementHold(ctx, reader, &view)
			}
		}
	}
}

func (s *supervision) reconcilePodReplacementHold(ctx context.Context, reader runtime.ActReader, c *supervise.Claim) {
	hold := c.PodReplacement
	if !hold.Matches(c.Locator) {
		return
	}
	err := reader.ReadAct(ctx, c.Issue, runtime.PodAct(hold.PodUID), func(ctx context.Context, state runtime.ActState) error {
		if state == runtime.ActNotMade {
			return s.releasePodReplacementHold(ctx, c.Token, hold)
		}
		return nil
	})
	if err != nil && !errors.Is(err, runtime.ErrTurnBusy) && ctx.Err() == nil {
		s.log.Error("supervise: reconcile the pod replacement preparation", "claim", c.Token, "operation", hold.Operation, "pod", hold.PodUID, "error", err)
	}
}
