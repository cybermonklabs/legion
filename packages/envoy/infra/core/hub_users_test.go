package core

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDispatchHubUserCannotClaimAnOccupiedDurable(t *testing.T) {
	t.Parallel()
	machine := "dispatch-one"
	user := HubUser{User: User{Name: "dispatch-one", NKey: "UCNPQVMRWOOJWCD7XDVLH6MEOVFBMTV4LAQSKZYROSETYJVFAWDMNKVA"}, DispatchMachineID: &machine}
	for _, durable := range []string{
		"delivery-events", "delivery-authority", "delivery-jobs", "legion-state-events", "dispatch-ci",
		"dispatch-ci-notifications", "merge-bot-runner-events",
	} {
		t.Run(durable, func(t *testing.T) {
			_, err := (HubAuthorization{}).staticUser(user, "users[1]", map[string]string{durable: "existing Dispatch"}, nil)
			require.ErrorContains(t, err, "same durable name as existing Dispatch")
		})
	}
	_, err := (HubAuthorization{}).staticUser(user, "users[1]", map[string]string{"an-unrelated-durable": "other"}, nil)
	require.NoError(t, err)
}
