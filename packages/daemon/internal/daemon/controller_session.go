package daemon

import (
	"context"
	"fmt"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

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
