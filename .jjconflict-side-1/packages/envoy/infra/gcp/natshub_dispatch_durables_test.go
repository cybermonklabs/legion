package gcp

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
)

// The hub's duplicate-durable check reserves for one Dispatch user every fixed durable Dispatch
// binds: the ones its grant may delete (core.DispatchDurables) and the two it binds and never
// deletes, the CI intake's and the merge bot's runner durable.
func TestTheDispatchUserReservesEveryDurableDispatchBinds(t *testing.T) {
	t.Parallel()
	id := "example-dispatch"
	for _, kind := range userKinds(NATSUserArgs{DispatchMachineID: &id}) {
		if kind.input != "dispatchMachineId" {
			continue
		}
		require.Subset(t, kind.fixed, core.DispatchDurables())
		require.Contains(t, kind.fixed, bus.DispatchCIDurable)
		require.Contains(t, kind.fixed, bus.DispatchMergeBotRunnerDurable)
		require.NotContains(t, core.DispatchDurables(), bus.DispatchCIDurable)
		require.NotContains(t, core.DispatchDurables(), bus.DispatchMergeBotRunnerDurable)
		return
	}
	t.Fatal("userKinds holds no dispatchMachineId kind")
}
