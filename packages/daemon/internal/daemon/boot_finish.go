package daemon

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

func (s *supervision) bootRelaunch(unfinished, deaths []claim.Token, reconciled bool) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.finishReplacementsAtBoot(pg.Worker(s.supervisor.ctx, pg.ClassSupervise))
		s.relaunchUnfinished(unfinished, deaths, reconciled)
	}()
}

func (s *supervision) finishReplacementsAtBoot(ctx context.Context) {
	s.plan.release.sweep(func() {
		claims, _, err := s.sweepClaims(ctx)
		if err != nil {
			if ctx.Err() == nil {
				s.log.Error("supervise: the boot read the claims to finish the records of the replacements of issue pods; the round sweep finishes them",
					"error", err)
			}
			return
		}
		turn := s.podUpdateWalkTurn()
		turn <- struct{}{}
		defer func() { <-turn }()
		if _, err := s.finishReplacements(ctx, claims); err != nil && ctx.Err() == nil {
			s.log.Error("supervise: the boot read the records of the replacements of issue pods; the round sweep finishes them",
				"error", err)
		}
	})
}
