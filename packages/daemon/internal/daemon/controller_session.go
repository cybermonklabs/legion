package daemon

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const controllerMovesLine = "controller: it runs another way than acp_roles says and is in no turn; restarting it in its session"

func (k *controllerKeeper) moveWay(ctx context.Context, m *supervise.Machine) error {
	c := m.Claim()
	if k.moves == nil || k.moved || c.Locator == nil || c.State == supervise.StateWorking || turnAboutToStart(c) {
		return nil
	}
	if paused := k.supervisor.deps.Paused; paused != nil {
		if _, held := paused(); held {
			return nil
		}
	}
	if wrong, err := k.moves(ctx, c); err != nil || !wrong {
		return err
	}
	k.moved = true
	k.log.Info(controllerMovesLine,
		"claim", c.Token, "generation", c.Generation)
	return m.Handle(ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *c.Locator, Kind: runtime.StaleAddress, At: k.now(), AfterTurn: true,
		Detail: "the controller runs another way than acp_roles says",
	}})
}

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
