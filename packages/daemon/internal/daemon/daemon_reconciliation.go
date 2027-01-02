package daemon

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (s *supervision) waitingWakes() []supervise.WaitingWake {
	if s.supervisor == nil {
		return nil
	}
	var waiting []supervise.WaitingWake
	for _, m := range s.supervisor.supervised() {
		if wake := m.WaitingWake(); wake != nil {
			waiting = append(waiting, *wake)
		}
	}
	return waiting
}

func (s *supervision) reconcileBootOrphans(ctx context.Context) bool {
	for attempt := 1; attempt <= bootOrphanReconcileAttempts; attempt++ {
		claims, err := s.supervisor.LiveClaims(ctx)
		if err == nil {
			err = s.runtime.ReconcileOrphans(ctx, knownClaims(claims, nil), 0)
		}
		if err == nil {
			return true
		}
		if attempt == bootOrphanReconcileAttempts {
			s.log.Warn("reconcile orphans at boot left panes uncertain", "attempts", attempt, "error", err)
			return false
		}
		if ctx.Err() != nil {
			return false
		}
		s.log.Warn("reconcile orphans at boot failed; retrying", "attempt", attempt, "error", err)
		timer := time.NewTimer(bootOrphanReconcileRetryDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
	}
	return false
}

func (s *supervision) reconcileOrphans(ctx context.Context) {
	ticker := time.NewTicker(s.plan.orphanSweep)
	defer ticker.Stop()
	if caches, ok := s.runtime.(runtime.RepositoryCacheSweeper); ok {
		s.plan.release.sweep(func() { s.sweepRepositoryCaches(ctx, caches) })
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-s.supervisor.podRounds:
			s.podRoundPass(ctx)
			continue
		}
		s.sweepOnce(ctx)
	}
}

// podRoundPass walks the pod updates between sweeps, when a start waits for its pod's round, a round opened or
// a worker answered one, so that the round opens or completes at once rather than at the next tick.
func (s *supervision) podRoundPass(ctx context.Context) {
	claims, _, err := s.sweepClaims(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read the claims for a pod update walk between sweeps", "error", err)
		}
		return
	}
	s.plan.release.sweep(func() { s.reconcilePodUpdates(ctx, claims) })
}

func (s *supervision) sweepOnce(ctx context.Context) {
	claims, unread, err := s.sweepClaims(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("reconcile orphans: read the claims", "error", err)
		}
		return
	}
	s.plan.release.sweep(func() {
		if err := s.runtime.ReconcileOrphans(ctx, knownClaims(claims, unread), orphanGrace); err != nil && ctx.Err() == nil {
			s.log.Error("reconcile orphans", "error", err)
		}
		if caches, hasCaches := s.runtime.(runtime.RepositoryCacheSweeper); hasCaches {
			s.sweepRepositoryCaches(ctx, caches)
		}
		s.reconcilePodReplacementHolds(ctx, claims)
		s.reconcilePodUpdates(ctx, claims)
	})
}

func (s *supervision) sweepRepositoryCaches(ctx context.Context, caches runtime.RepositoryCacheSweeper) {
	pass, cancel := context.WithTimeout(ctx, s.plan.orphanSweep)
	defer cancel()
	if err := caches.SweepRepositoryCaches(pass); err != nil && ctx.Err() == nil {
		s.log.Error("reconcile orphans: the repository cache pass ran out of its bound",
			"bound", s.plan.orphanSweep, "error", err)
	}
}

func (s *supervision) sweepClaims(ctx context.Context) ([]supervise.Claim, map[claim.Token]bool, error) {
	live, err := s.supervisor.LiveClaims(ctx)
	if err != nil {
		return nil, nil, err
	}
	machines := s.supervisor.supervised()
	listed := make(map[claim.Token]struct{}, len(live)+len(machines))
	for _, c := range live {
		listed[c.Token] = struct{}{}
	}
	unread := map[claim.Token]bool{}
	claims := slices.Grow(live, max(0, len(machines)-len(live)))
	for _, m := range machines {
		published := m.Published()
		if _, held := listed[published.Token]; held {
			continue
		}
		listed[published.Token] = struct{}{}
		unread[published.Token] = true
		if pod, _ := m.AwaitsPod(); pod != nil {
			claims = append(claims, m.View().Claim)
			continue
		}
		claims = append(claims, supervise.Claim{
			Token: published.Token, Project: published.Project, Tree: published.Tree, Issue: published.Issue,
			Role: published.Role, Generation: published.Generation, State: supervise.StateQueued,
		})
	}
	slices.SortFunc(claims, func(a, b supervise.Claim) int { return strings.Compare(string(a.Token), string(b.Token)) })
	return claims, unread, nil
}
