package gcp

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
)

func TestTwoStaticDispatchUsersCannotClaimTheSameDurables(t *testing.T) {
	t.Parallel()
	first := protectedHubUser(t, "dispatch-one")
	second := protectedHubUser(t, "dispatch-two")
	firstID, secondID := "example-dispatch-one", "example-dispatch-two"
	first.DispatchMachineID, second.DispatchMachineID = &firstID, &secondID
	_, err := authorization([]NATSUserArgs{first, second}, nil, nil, protectedHubCallout(), false, nil, nil)
	var refused *core.InputError
	require.ErrorAs(t, err, &refused)
	require.Equal(t, "users[1].dispatchMachineId", refused.Input)
	require.ErrorContains(t, err, "users[1]: dispatchMachineId gives the same durable name as users[0].dispatchMachineId")

	second.DispatchMachineID, second.MachineID = nil, &secondID
	_, err = authorization([]NATSUserArgs{first, second}, nil, nil, protectedHubCallout(), false, nil, nil)
	require.NoError(t, err)
}
