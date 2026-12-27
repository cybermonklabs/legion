package core_test

import (
	"testing"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

// The held render's helpers, which both its render tests and its live tests take.

// explicitDaemonDurable is the consumer of the notification stream whose delete a daemon user
// configured through explicit permissions adds for its project, as the hub's docs permit
// (nats-hub.md, daemon).
const explicitDaemonDurable = "legion-go-PROJ-dispatch-server"

// explicitDaemonGrant is that daemon's grant: Daemon()'s rules and its project's consumer delete.
func explicitDaemonGrant() natsgrant.Permissions {
	grant := natsgrant.Daemon()
	grant.Publish = append(grant.Publish, "$JS.API.CONSUMER.DELETE."+bus.Stream+"."+explicitDaemonDurable)
	return grant
}

// wildcardGrant publishes every subject but the four every static user of a hub is refused: the
// least a hub renders for a user that publishes > (nats-hub.md's example-operator denies more).
func wildcardGrant() natsgrant.Permissions {
	return natsgrant.Permissions{
		Publish: []string{">"}, PublishDeny: core.RequiredDenySubjects(),
		Subscribe: []string{">"}, SubscribeDeny: []string{"$SYS.>"},
	}
}

// permissionsUser is an explicit permissions user named name under grant, with a fresh key, and
// its seed.
func permissionsUser(t *testing.T, name string, grant natsgrant.Permissions) (core.User, string) {
	t.Helper()
	seed, key := testnats.User(t)
	return core.User{
		Name: name, NKey: key, HasSeed: true, Kind: core.KindPermissions,
		Publish:   &core.Rules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: &core.Rules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}, seed
}

// clickHouseUser is a static clickHouse user named name, the event store's reader under
// core.ClickHousePermissions(), with a fresh key.
func clickHouseUser(t *testing.T, name string) core.User {
	t.Helper()
	_, key := testnats.User(t)
	grant := core.ClickHousePermissions()
	return core.User{Name: name, NKey: key, Publish: &grant.Publish, Subscribe: &grant.Subscribe, HasSeed: true, Kind: core.KindClickHouse}
}

// clickHouseInputUser is clickHouseUser's reader named name as the clickHouse input alone marks it
// (core.User.ClickHouse): no rules and no kind of its own, with a fresh key.
func clickHouseInputUser(t *testing.T, name string) core.User {
	t.Helper()
	_, key := testnats.User(t)
	return core.User{Name: name, NKey: key, HasSeed: true, ClickHouse: true}
}
