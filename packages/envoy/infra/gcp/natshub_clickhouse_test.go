package gcp_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

// A clickHouse user, the event store's NATS reader, is rendered by both hubs, with and without the
// auth service's callout, as an nkey user holding exactly the reader's grant: natsgrant.ClickHouse's
// publish allow list, the reply inboxes as its one subscribe, and no deny list. Beside the callout
// its key is in auth_users with every other user's, so the reader connects by its seed and never
// reaches the auth service.
func TestBothHubsRenderAClickHouseUserWithTheReadersGrant(t *testing.T) {
	t.Parallel()
	_, readerKey := testnats.User(t)
	reader := gcp.NATSUserArgs{Name: "clickhouse", NKey: readerKey, ClickHouse: true}
	vm := func(args *gcp.NatsHubArgs) string {
		args.Users = append(args.Users, reader)
		conf, err := gcp.NatsHubAuthConf(args)
		require.NoError(t, err)
		return conf
	}
	clustered := func(args *gcp.ClusteredNatsHubArgs) string {
		args.Users = append(args.Users, reader)
		s, err := gcp.ResolveClusteredNatsHub(args)
		require.NoError(t, err)
		return s.AuthConf
	}
	for _, row := range []struct {
		name    string
		conf    string
		callout bool
	}{
		{"gcp:NatsHub", vm(exampleArgs()), false},
		{"gcp:NatsHub with authCallout", vm(calloutNatsHub()), true},
		{"gcp:ClusteredNatsHub", clustered(clusteredArgs()), false},
		{"gcp:ClusteredNatsHub with authCallout", clustered(calloutClusteredHub()), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			publish, subscribe := renderedRulesOf(t, row.conf, readerKey)
			require.Equal(t, core.Rules{Allow: natsgrant.ClickHouse().Publish}, publish)
			require.Equal(t, core.Rules{Allow: []string{"_INBOX.>"}}, subscribe)
			if row.callout {
				require.Contains(t, row.conf, calloutBlock(keyA, keyB, keyC, keyD, keyAuth, readerKey, keySessions),
					"auth_users lists the reader's key beside every other user's")
			}
		})
	}
}

// renderedRulesOf returns the publish and subscribe rules of the user of key nkey in a rendered
// authorization.
func renderedRulesOf(t *testing.T, conf, nkey string) (publish, subscribe core.Rules) {
	t.Helper()
	for _, line := range strings.Split(conf, "\n") {
		if strings.Contains(line, `"nkey": "`+nkey+`"`) {
			var user struct {
				Permissions struct{ Publish, Subscribe core.Rules }
			}
			require.NoError(t, json.Unmarshal([]byte(strings.TrimSpace(line)), &user), line)
			return user.Permissions.Publish, user.Permissions.Subscribe
		}
	}
	t.Fatalf("the rendered authorization holds no user of key %s:\n%s", nkey, conf)
	return core.Rules{}, core.Rules{}
}

// The reader's user is a client whose seed the reader stores, so privateProjects refuses it named
// as the auth service's user, as it refuses every kind but permissions, on both hubs.
func TestPrivateProjectsRefuseAClickHouseUserAsTheAuthServicesUser(t *testing.T) {
	t.Parallel()
	row := privateProjectsRefusal{
		who:  `the clickHouse user "example-auth" as the auth service's user`,
		want: `privateProjects: authCallout.serviceUser "example-auth" names users[0], a clickHouse user, whose seed its client stores; the auth service connects as a permissions user of its own`,
	}
	service := gcp.NATSUserArgs{Name: "example-auth", NKey: keyAuth, ClickHouse: true}
	t.Run("gcp:NatsHub", func(t *testing.T) {
		args := privateNatsHub()
		args.Users = []gcp.NATSUserArgs{service}
		requirePrivateProjectsRefusal(t, row, gcp.ResolveNatsHub(args))
	})
	t.Run("gcp:ClusteredNatsHub", func(t *testing.T) {
		args := privateClusteredHub()
		args.Users = []gcp.NATSUserArgs{service}
		_, err := gcp.ResolveClusteredNatsHub(args)
		requirePrivateProjectsRefusal(t, row, err)
	})
}
