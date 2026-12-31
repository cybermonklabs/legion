package gcp

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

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
