package daemon

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// mind is the keeper's look at a controller that runs: ready, working or idle. A working claim's
// turn open longer than turnBound is ended (TurnPastBound, dispatch://INFRA-2045 R2), through the
// machine's own row for it; the rule is off at 0. The keeper stops no live controller for any
// other reason: a session older than `controller_session_max_age_hours` is replaced inside the
// next relaunch the daemon makes anyway (supervise's replaceAgedSession, R3), never by the keeper.
//
// First a legacy running generation is scheduled for a rebuilt relaunch where the runtime keeps
// no record of its own (compareProfile).
func (k *controllerKeeper) mind(ctx context.Context, m *supervise.Machine) error {
	if err := k.compareProfile(ctx, m); err != nil {
		return err
	}
	c := m.Claim()
	if c.State != supervise.StateWorking || k.turnBound <= 0 {
		return nil
	}
	// The machine is asked only about a turn the claim's times show open (Claim.OpenTurn): a claim
	// working for a compaction with no turn under it has its turn closed (compactStart), and is
	// asked nothing at each look of the compaction. Whether the turn is the one read here is the
	// machine's to say (supervise's Machine.endTurnPastBound).
	start, open := c.OpenTurn()
	if !open || !start.Add(k.turnBound).Before(k.now()) {
		return nil
	}
	return m.Handle(ctx, supervise.TurnPastBound{Claim: c.Token, Bound: k.turnBound, TurnStart: start})
}

// compareProfile is the comparison the Sandbox runtime makes of the controller's address record
// (sandbox's movedEnvironment), made by the keeper where the runtime keeps no record of its own
// (tmux, launchProfile non-nil): the role profile the running generation's claim_launches row
// names, with a missing value read as legacy, against rebuilt. A legacy generation is reported
// as StaleAddress with AfterTurn, so it relaunches in its session once its turn ends, charged
// nothing (supervise's repoint). A generation that already names rebuilt is read once.
func (k *controllerKeeper) compareProfile(ctx context.Context, m *supervise.Machine) error {
	if k.launchProfile == nil {
		return nil
	}
	c := m.Claim()
	if c.Locator == nil || c.Generation == 0 || c.Generation == k.sameProfile {
		return nil
	}
	held, err := k.launchProfile(ctx, c.Token, c.Generation)
	if err != nil {
		return fmt.Errorf("read the role profile of the controller's generation %d: %w", c.Generation, err)
	}
	if held == "" {
		held = runtime.LegacyRoleProfile
	}
	want := runtime.RebuiltRoleProfile
	if held == want {
		k.sameProfile = c.Generation
		return nil
	}
	return m.Handle(ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *c.Locator, Kind: runtime.StaleAddress, At: k.now(), AfterTurn: true,
		Detail: fmt.Sprintf("the controller's generation %d was launched on %s %s, now %s", c.Generation, runtime.RoleProfileVariable, held, want),
	}})
}
