package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// reachKeeperFor uses the listener credential's own transport, so broker-token deployments
// read the session list exactly as they publish and clean-stop sessions.
func (s *supervision) reachKeeperFor(boot time.Time, credential listenerCredential) (*reachKeeper, error) {
	o := reachKeeperOptions{
		log: s.log, project: s.cfg.Project, boot: boot, daemonController: s.cfg.ControllerLaunch == config.ControllerLaunchDaemon,
		heartbeatContract: s.supervisor.deps.TurnActivityHeartbeatContract, now: s.plan.clock.Now,
		put: s.supervisor.store.PutClaimReach, operatorHolds: s.operatorHolds, paused: s.projectPaused, alerts: s.alerts,
		relaunch: s.relaunchByDaemon, step: s.supervisor.store.ClaimStep, view: s.relaunchView, reconcile: s.reconcileRelaunch,
	}
	if s.cfg.EnvoyURL != "" { o.list = credential.publisher(s.cfg.EnvoyURL).ListSessions }
	return newReachKeeper(o)
}

// operatorHolds reads the published view because an operator hold may be held for a turn and
// therefore exist only in the machine's memory.
func (s *supervision) operatorHolds(token claim.Token) bool {
	m, ok := s.supervisor.Machine(token)
	return ok && m.View().Claim.Holder() == supervise.SuspendedByOperator
}

func (s *supervision) projectPaused() bool {
	if s.supervisor.deps.Paused == nil { return false }
	_, paused := s.supervisor.deps.Paused()
	return paused
}

// relaunchView falls back to the store only when no machine owns the claim's coherent view.
func (s *supervision) relaunchView(ctx context.Context, token claim.Token) (supervise.RelaunchView, error) {
	if m, ok := s.supervisor.Machine(token); ok { return m.RelaunchView(ctx) }
	c, ok, err := s.supervisor.store.ReadClaim(ctx, token)
	if err != nil { return supervise.RelaunchView{}, err }
	if !ok { return supervise.RelaunchView{}, fmt.Errorf("the claim %s is not stored", token) }
	return supervise.RelaunchView{Claim:c, LastRelaunch:c.LastRelaunch, LastRelaunchGeneration:c.LastRelaunchGeneration, Attempt:c.RelaunchAttempt}, nil
}

func (s *supervision) reconcileRelaunch(ctx context.Context, token claim.Token) error {
	m, ok := s.supervisor.Machine(token)
	if !ok { return fmt.Errorf("the claim %s is not supervised", token) }
	return m.ReconcileRelaunch(store.ForConcurrentWorker(ctx))
}

// relaunchByDaemon lets only the controller replace its pod; a workflow pod's siblings remain
// another role's work.
func (s *supervision) relaunchByDaemon(ctx context.Context, c supervise.Claim, at time.Time) (supervise.Claim, error) {
	m, ok := s.supervisor.Machine(c.Token)
	if !ok { return supervise.Claim{}, fmt.Errorf("the claim %s is not supervised", c.Token) }
	step, err := s.supervisor.store.ClaimStep(ctx, c.Token)
	if err != nil { return supervise.Claim{}, err }
	err = m.Handle(store.ForConcurrentWorker(ctx), supervise.RequestRelaunch{Claim:c.Token, Step:step, Cause:relaunchedByDaemon, MayReplacePod:c.Role == claim.RoleController, At:at})
	if err != nil { return supervise.Claim{}, err }
	view, err := m.RelaunchView(ctx)
	if err != nil { return supervise.Claim{}, err }
	c = view.Claim
	c.LastRelaunch, c.LastRelaunchGeneration, c.RelaunchAttempt = view.LastRelaunch, view.LastRelaunchGeneration, view.Attempt
	return c, nil
}
