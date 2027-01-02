package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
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

func (s *supervision) endPluginRounds(claims []supervise.Claim) {
	found := 0
	for _, c := range claims {
		if !c.InPluginRound() {
			continue
		}
		found++
		s.supervisor.post(c.Token, supervise.PodUpdateEnded{Claim: c.Token, Round: c.UpdateRound})
	}
	if found > 0 {
		s.log.Info("supervise: an earlier daemon left these claims in a plugin update round; this boot takes each of them out of it",
			"claims", found)
	}
}

func (s *supervision) refreshStalePlugins(ctx context.Context, claims []supervise.Claim, trigger string) {
	noInstall := noPluginInstallWithAdmission(s.cfg, s.plan.codexIssues)
	parked, refreshes := s.parkedWakes()
	s.refreshGate.Correct(refreshes)
	refused := 0
	for _, c := range claims {
		if ctx.Err() != nil {
			break
		}
		if m, supervised := s.supervisor.Machine(c.Token); supervised {
			c = m.Published()
		}
		if s.plan.pluginRelaunchable && parked[c.Token] {
			continue
		}
		if !staleForTheLane(c, noInstall) {
			continue
		}
		if !s.plan.pluginRelaunchable {
			if trigger == "boot" {
				s.log.Error(supervise.NoPluginSourceMessage,
					"claim", c.Token, "incarnation", c.Locator.Incarnation, "pluginContract", c.PluginContract, "daemonApiVersion", api.DaemonAPIVersion())
			}
			continue
		}
		if claim.IsController(c.Role, c.Issue, c.Tree) || c.State == supervise.StateWorking {
			s.supervisor.post(c.Token, supervise.StalePlugin{Claim: c.Token, Trigger: trigger})
			continue
		}
		credit := s.refreshGate.Admit()
		if credit == nil {
			refused++
			continue
		}
		if s.afterRefreshAdmit != nil {
			s.afterRefreshAdmit(c.Token, credit)
		}
		if !s.supervisor.post(c.Token, supervise.StalePlugin{Claim: c.Token, Trigger: trigger, Credit: credit}) {
			credit.Release()
		}
	}
	if refused > 0 {
		s.log.Info("supervise: the stale-plugin refresh gate is full; these claims are left to a later sweep",
			"claims", refused, "trigger", trigger)
	}
}

// staleForTheLane says whether the stale-plugin lane moves c to this daemon's plugin: its process
// speaks another contract and owes work it has not taken. A process that owes none stays as it is.
func staleForTheLane(c supervise.Claim, noPluginInstall func(supervise.Claim) bool) bool {
	if c.Session == "" || c.PluginContract == api.DaemonAPIVersion() || !supervise.HoldsCapability(c.State) || c.InPodRound() ||
		!supervise.PluginWorkOwed(c) {
		return false
	}
	return supervise.InstallsPlugin(c, noPluginInstall)
}

func claimsToRefresh(claims []supervise.Claim, noPluginInstall func(supervise.Claim) bool) int {
	left := 0
	for _, c := range claims {
		if staleForTheLane(c, noPluginInstall) {
			left++
		}
	}
	return left
}

func (s *supervision) parkedWakes() (map[claim.Token]bool, int) {
	parked := map[claim.Token]bool{}
	refreshes := 0
	for _, wake := range s.waitingWakes() {
		parked[wake.Claim] = true
		if wake.Kind == supervise.WakePluginRefresh {
			refreshes++
		}
	}
	return parked, refreshes
}

func (s *supervision) reconcileBootOrphans(ctx context.Context) bool {
	for attempt := 1; attempt <= bootOrphanReconcileAttempts; attempt++ {
		claims, err := s.supervisor.LiveClaims(ctx)
		if err == nil {
			err = s.reconcileScopeInventory(ctx, knownClaims(claims, nil), 0)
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
		if err := s.reconcileScopeInventory(ctx, knownClaims(claims, unread), orphanGrace); err != nil && ctx.Err() == nil {
			s.log.Error("reconcile orphans", "error", err)
		}
		if caches, hasCaches := s.runtime.(runtime.RepositoryCacheSweeper); hasCaches {
			s.sweepRepositoryCaches(ctx, caches)
		}
		s.reconcilePodReplacementHolds(ctx, claims)
		s.refreshStalePlugins(ctx, claims, "sweep")
		s.reconcilePodUpdates(ctx, claims)
	})
}

func (s *supervision) reconcileScopeInventory(ctx context.Context, known []runtime.Known, grace time.Duration) error {
	scopes, err := s.supervisor.store.UnresolvedProjectScopes(ctx, s.supervisor.project)
	if err != nil {
		return err
	}
	reader, canVerify := s.runtime.(runtime.ExecutionScopeEndReader)
	var recoveryErr error
	protected := make([]runtime.Known, 0, len(scopes)+len(known))
	for _, scope := range scopes {
		if canVerify && scope.Locator != nil {
			kind, err := reader.ExecutionScopeEnd(ctx, *scope.Locator, scope.Generation)
			if err == nil && kind != "" {
				err = s.supervisor.store.ResolveExecutionScope(ctx, runtime.ExecutionScopeEnd{
					Claim: scope.Claim, Generation: scope.Generation, StartBinding: scope.StartBinding,
					Locator: scope.Locator, Kind: kind, At: s.supervisor.deps.Clock.Now(),
				})
				if err == nil {
					continue
				}
			}
			if err != nil && ctx.Err() == nil {
				s.log.Debug("reconcile execution scope: proof unavailable", "claim", scope.Claim, "generation", scope.Generation, "error", err)
			}
		}
		if scope.Locator != nil && !scope.StopRequestedAt.IsZero() {
			if _, _, _, _, err := s.supervisor.acquire(ctx, scope.Claim, nil, true); err != nil {
				recoveryErr = errors.Join(recoveryErr, err)
			}
		}
		protected = append(protected, runtime.Known{
			Claim: scope.Claim, Generation: scope.Generation, Locator: scope.Locator, UnresolvedScope: true,
		})
	}
	return errors.Join(recoveryErr, s.runtime.ReconcileOrphans(ctx, append(protected, known...), grace))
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
