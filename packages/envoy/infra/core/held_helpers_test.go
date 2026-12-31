package core_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

const explicitDaemonDurable = "legion-go-PROJ-dispatch-server"

func explicitDaemonGrant() natsgrant.Permissions {
	grant := natsgrant.Daemon()
	grant.Publish = append(grant.Publish, "$JS.API.CONSUMER.DELETE."+bus.Stream+"."+explicitDaemonDurable)
	return grant
}

func wildcardGrant() natsgrant.Permissions {
	return natsgrant.Permissions{
		Publish: []string{">"}, PublishDeny: core.RequiredDenySubjects(),
		Subscribe: []string{">"}, SubscribeDeny: []string{"$SYS.>"},
	}
}

func permissionsUser(t *testing.T, name string, grant natsgrant.Permissions) (core.User, string) {
	t.Helper()
	seed, key := testnats.User(t)
	return core.User{
		Name: name, NKey: key, HasSeed: true, Kind: core.KindPermissions,
		Publish:   &core.Rules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: &core.Rules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}, seed
}

func clickHouseUser(t *testing.T, name string) core.User {
	t.Helper()
	_, key := testnats.User(t)
	grant := core.ClickHousePermissions()
	return core.User{Name: name, NKey: key, Publish: &grant.Publish, Subscribe: &grant.Subscribe, HasSeed: true, Kind: core.KindClickHouse}
}

func clickHouseInputUser(t *testing.T, name string) core.User {
	t.Helper()
	_, key := testnats.User(t)
	return core.User{Name: name, NKey: key, HasSeed: true, ClickHouse: true}
}
