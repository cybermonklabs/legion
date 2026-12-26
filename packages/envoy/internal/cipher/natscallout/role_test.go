//go:build unix

package natscallout

import (
	"context"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestRoleProfilesSelectExactGrantsWithoutUnion(t *testing.T) {
	t.Parallel()
	const account = "system:serviceaccount:example-ns:role-service"
	listed, err := config.ParseNATSServices("role-service-rpc/-/*="+account+" role-service-storage/-/*="+account, boot.Settings{})
	require.NoError(t, err)
	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	server, url := testnats.StartWithCalloutServer(t, keys, testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}})
	admin, err := testnats.ConnectSeed(t, url, adminSeed)
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	answered := make(chan Decision, 4)
	settings := serviceSettings(t, url, keys)
	settings.Services = listed
	service := startServiceWith(t, settings, Deps{ServiceToken: readUnsignedToken}, func(ctx context.Context, deps Deps, services []config.NATSService, req Request) (Decision, error) {
		decision, err := Decide(ctx, deps, services, req)
		if err == nil {
			answered <- decision
		}
		return decision, err
	})
	defer service.Close()
	for _, row := range []struct {
		name, user string
		make       func(natscred.TokenReader) (nats.Option, natscred.Keeper)
		want       natsgrant.Permissions
	}{
		{"rpc", "role-rpc", natscred.RoleRPC, natsgrant.RoleRPC()},
		{"storage", "role-storage", natscred.RoleStorage, natsgrant.RoleStorage()},
	} {
		t.Run(row.name, func(t *testing.T) {
			option, _ := row.make(hourLong(account))
			client := connectWith(t, url, option, "_INBOX_envoy."+row.user+".service")
			defer client.Close()
			decision := testwait.Receive(t, "the "+row.name+" answer", answered)
			require.Equal(t, row.want, decision.Grant)
			require.Equal(t, "role-service-"+row.name+"/"+account, decision.Name)
			cid, err := client.GetClientID()
			require.NoError(t, err)
			require.Equal(t, decision.Name, authorizedUser(t, server, cid))
		})
	}
}
