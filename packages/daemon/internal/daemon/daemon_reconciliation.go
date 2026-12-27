package daemon

import (
	"context"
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
	noInstall := noPluginInstall(s.cfg)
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

func staleForTheLane(c supervise.Claim, noPluginInstall func(supervise.Claim) bool) bool {
	if c.Session == "" || c.PluginContract == api.DaemonAPIVersion() || !supervise.HoldsCapability(c.State) || c.InPodRound() {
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
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if !s.sweepOnce(ctx) {
			return
		}
	}
}

func (s *supervision) sweepOnce(ctx context.Context) bool {
	started := time.Now()
	claims, unread, err := s.sweepClaims(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("reconcile orphans: read the claims", "error", err)
		}
		return true
	}
	claimsSeconds := time.Since(started).Seconds()
	var orphans, holds, plugins float64
	s.plan.release.sweep(func() {
		step := time.Now()
		if err := s.runtime.ReconcileOrphans(ctx, knownClaims(claims, unread), orphanGrace); err != nil && ctx.Err() == nil {
			s.log.Error("reconcile orphans", "error", err)
		}
		orphans = time.Since(step).Seconds()
		step = time.Now()
		s.reconcilePodReplacementHolds(ctx, claims)
		holds = time.Since(step).Seconds()
		step = time.Now()
		s.refreshStalePlugins(ctx, claims, "sweep")
		plugins = time.Since(step).Seconds()
	})
	step := time.Now()
	s.backstopStalledTurns(ctx, claims)
	if ctx.Err() != nil {
		return false
	}
	completed := time.Now()
	s.log.Info("supervise: orphan sweep completed",
		"startedAt", started.UTC(), "completedAt", completed.UTC(), "seconds", completed.Sub(started).Seconds(),
		"claimsSeconds", claimsSeconds, "orphansSeconds", orphans,
		"replacementHoldsSeconds", holds, "pluginRefreshSeconds", plugins, "backstopSeconds", completed.Sub(step).Seconds())
	return true
}

func (s *supervision) reconcileRepositoryCaches(ctx context.Context) {
	caches, ok := s.runtime.(runtime.RepositoryCacheSweeper)
	if !ok {
		return
	}
	ticker := time.NewTicker(s.plan.orphanSweep)
	defer ticker.Stop()
	for {
		s.plan.release.cachePass(func() { s.sweepRepositoryCaches(ctx, caches) })
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *supervision) sweepRepositoryCaches(ctx context.Context, caches runtime.RepositoryCacheSweeper) {
	started := time.Now()
	pass, cancel := context.WithTimeout(ctx, s.plan.orphanSweep)
	defer cancel()
	err := caches.SweepRepositoryCaches(pass)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		s.log.Error("supervise: the repository cache pass ran out of its bound", "bound", s.plan.orphanSweep, "error", err)
	}
	completed := time.Now()
	s.log.Info("supervise: repository cache pass completed",
		"startedAt", started.UTC(), "completedAt", completed.UTC(), "seconds", completed.Sub(started).Seconds())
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
		claims = append(claims, supervise.Claim{
			Token: published.Token, Project: published.Project, Tree: published.Tree, Issue: published.Issue,
			Role: published.Role, Generation: published.Generation, State: supervise.StateQueued,
		})
	}
	slices.SortFunc(claims, func(a, b supervise.Claim) int { return strings.Compare(string(a.Token), string(b.Token)) })
	return claims, unread, nil
}
