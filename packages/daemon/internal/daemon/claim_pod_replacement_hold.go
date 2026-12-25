package daemon

import (
	"context"
	"errors"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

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
	name := c.Locator.Sandbox.Name
	if c.UpdateRound == supervise.PodRound(hold.PodUID) && c.UpdateSandbox != "" {
		name = c.UpdateSandbox
	}
	err := reader.ReadAct(ctx, c.Issue, name, runtime.PodAct(hold.PodUID), func(ctx context.Context, state runtime.ActState) error {
		if state == runtime.ActNotMade {
			return s.releasePodReplacementHold(ctx, c.Token, hold)
		}
		return nil
	})
	if err != nil && !errors.Is(err, runtime.ErrTurnBusy) && ctx.Err() == nil {
		s.log.Error("supervise: reconcile the pod replacement preparation", "claim", c.Token, "operation", hold.Operation, "pod", hold.PodUID, "error", err)
	}
}
