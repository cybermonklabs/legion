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
	parked, refreshes := s.parkedWakes()
	s.refreshGate.Correct(refreshes)
	refused, posted, credited := 0, 0, 0
	for _, row := range claims {
		if ctx.Err() != nil {
			break
		}
		c := row
		if m, supervised := s.supervisor.Machine(row.Token); supervised {
			c = withRowActivity(m.Published(), row)
		}
		if s.plan.pluginRelaunchable && parked[c.Token] {
			continue
		}
		if !s.laneTakes(c) {
			continue
		}
		if !s.plan.pluginRelaunchable {
			if trigger == "boot" {
				s.log.Error(supervise.NoPluginSourceMessage,
					"claim", c.Token, "incarnation", c.Locator.Incarnation, "pluginContract", c.PluginContract, "daemonApiVersion", api.DaemonAPIVersion())
			}
			continue
		}
		report := supervise.ActivityReport{At: c.ActivityAt, Background: c.ActivityBackground, Kinds: c.ActivityKinds}
		if claim.IsController(c.Role, c.Issue, c.Tree) || supervise.ReplacementHold(c, report, nil) != supervise.HoldNone {
			if s.supervisor.post(c.Token, supervise.StalePlugin{Claim: c.Token, Trigger: trigger}) {
				posted++
			}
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
			continue
		}
		posted++
		credited++
	}
	if refused > 0 {
		s.log.Info("supervise: the stale-plugin refresh gate is full; these claims are left to a later sweep",
			"claims", refused, "trigger", trigger)
	}
	if posted > 0 {
		s.log.Info("daemon: the stale-plugin pass posted its claims",
			"trigger", trigger, "posted", posted, "credited", credited, "uncredited", posted-credited)
	}
}

func (s *supervision) raiseStaleRefresh(_ context.Context, token claim.Token, trigger string) {
	if !s.plan.pluginRelaunchable {
		return
	}
	m, supervised := s.supervisor.Machine(token)
	if !supervised || !s.laneTakes(m.Published()) {
		return
	}
	s.supervisor.post(token, supervise.StalePlugin{Claim: token, Trigger: trigger})
}

func (s *supervision) laneTakes(c supervise.Claim) bool {
	return staleForTheLane(c, noPluginInstall(s.cfg))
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
	if caches, ok := s.runtime.(runtime.RepositoryCacheSweeper); ok {
		s.plan.release.sweep(func() { s.sweepRepositoryCaches(ctx, caches) })
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		s.sweepOnce(ctx)
	}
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
		s.refreshStalePlugins(ctx, claims, "sweep")
		s.tellHeldRefreshes(ctx, claims)
		s.reconcilePodUpdates(ctx, claims)
	})
	s.backstopStalledTurns(ctx, claims)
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
		claims = append(claims, supervise.Claim{
			Token: published.Token, Project: published.Project, Tree: published.Tree, Issue: published.Issue,
			Role: published.Role, Generation: published.Generation, State: supervise.StateQueued,
		})
	}
	slices.SortFunc(claims, func(a, b supervise.Claim) int { return strings.Compare(string(a.Token), string(b.Token)) })
	return claims, unread, nil
}
