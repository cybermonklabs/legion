package core

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHubAuthorizationWithoutTheAuthServiceIsRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		input string
		names HubInputNames
	}{
		{"authCallout", HubInputNames{}},
		{"callout", HubInputNames{Callout: "callout", UserPublishSubscribe: true, NoListener: true}},
	} {
		t.Run(row.input, func(t *testing.T) {
			t.Parallel()
			args := HubAuthorization{Names: row.names, Users: []HubUser{{User: User{
				Name: "example-auth", NKey: "UCNPQVMRWOOJWCD7XDVLH6MEOVFBMTV4LAQSKZYROSETYJVFAWDMNKVA",
				Publish: &Rules{Allow: []string{"$SYS._INBOX.>"}}, Subscribe: &Rules{Allow: []string{"$SYS.REQ.USER.AUTH"}},
			}}}}
			_, err := args.Build()
			var refusal *InputError
			require.ErrorAs(t, err, &refusal)
			require.Equal(t, row.input, refusal.Input)
			require.ErrorContains(t, err, row.input+" is required: a session gets its messages only through a login that the auth service gives it")

			args.Callout = &AuthCallout{
				Issuer:      "AB2TCXFBYSIN24KFPVJARBN5CHCL4ZCV5SBWSONTZ2WYXS3XTAEK6S3G",
				XKey:        "XBVCTZK3PV5Y7TBIVYTDZBP3O2YGHUUL7MMENN4DTZIREJCPGLTAF6EL",
				ServiceUser: "example-auth",
			}
			auth, err := args.Build()
			require.NoError(t, err, "control: the same hub with the auth service")
			require.Equal(t, args.Callout, auth.Callout)
		})
	}
}

func TestDispatchHubUserCannotClaimAnOccupiedDurable(t *testing.T) {
	t.Parallel()
	machine := "dispatch-one"
	user := HubUser{User: User{Name: "dispatch-one", NKey: "UCNPQVMRWOOJWCD7XDVLH6MEOVFBMTV4LAQSKZYROSETYJVFAWDMNKVA"}, DispatchMachineID: &machine}
	for _, durable := range []string{
		"delivery-events", "delivery-jobs", "legion-state-events", "dispatch-ci",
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
