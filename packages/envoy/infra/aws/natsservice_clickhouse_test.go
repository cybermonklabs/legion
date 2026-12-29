package aws_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	envoyaws "github.com/cybermonklabs/legion/packages/envoy/infra/aws"
	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
)

const exampleEventStoreKey = "UD466L6EBCM3YY5HEGHJANNTN4LSKTSUXTH7RILHCKEQMQHTBNLHJJXT"

func TestNatsServiceStartsAClickHouseUserWithItsGrant(t *testing.T) {
	args := exampleArgs()
	args.Authorization.Users = append(args.Authorization.Users,
		envoyaws.UserArgs{Name: "example-event-store", NKey: exampleEventStoreKey, ClickHouse: true, HasSeed: true})
	_, children := runNats(t, args)
	command := containerDefinitions(t, children, "example-nats-task")[0]["command"]

	grant := core.ClickHousePermissions()
	byHand := core.Authorization{NoAuthUser: args.Authorization.NoAuthUser}
	for _, u := range args.Authorization.Users {
		user := core.User{Name: u.Name, NKey: u.NKey, Publish: u.Publish.Core(), Subscribe: u.Subscribe.Core(), HasSeed: u.HasSeed}
		if u.ClickHouse {
			user.Publish, user.Subscribe = &grant.Publish, &grant.Subscribe
		}
		byHand.Users = append(byHand.Users, user)
	}
	want, err := byHand.StartScript(args.ConfigHeader, args.ServerArgs, *args.ConfigPath)
	require.NoError(t, err)
	require.Equal(t, []any{want}, command)
}
