package core_test

import (
	"encoding/json"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

// On a server whose authorization is the one this module renders, with the CI events stream as its
// topology row declares it, a workflow_job published directly on the CI lane is stored only under
// DispatchPermissions and WebhookListenerHostPermissions. ListenerPermissions,
// ListenerHostPermissions, EdgePermissions and HostPermissions each send the same publish and are
// refused it by name. Every one of those users, the two that publish there included, is refused an
// exact subscription to the subject by name, and the host its subscription to notifications.ci.>,
// so no rendered user can give a push consumer aimed at the lane a subscriber to deliver to.
// The refused users publish first, each flushed before the next user publishes, so a stream that
// holds more than the two accepted messages fails the test before it waits for any refusal.
func TestOnlyDispatchAndTheWebhookListenerHostPublishOnTheCILane(t *testing.T) {
	t.Parallel()
	subject := contracts.GithubCISubject("acme", "widgets", contracts.GithubWorkflowJob)
	edge, err := core.EdgePermissions("example-edge", []string{"PRIV"})
	require.NoError(t, err)
	type user struct {
		name         string
		grant        core.Permissions
		stored       bool
		seed, public string
	}
	users := []*user{
		{name: "example-listener", grant: core.ListenerPermissions("example-listener")},
		{name: "example-listener-host", grant: core.ListenerHostPermissions("example-listener-host")},
		{name: "example-edge", grant: edge},
		{name: "example-host-a", grant: core.HostPermissions("example-host-a")},
		{name: "example-webhook", grant: core.WebhookListenerHostPermissions("example-webhook"), stored: true},
		{name: "example-dispatch", grant: core.DispatchPermissions("example-dispatch"), stored: true},
	}
	adminSeed, adminKey := testnats.User(t)
	everything := core.Rules{Allow: []string{">"}}
	rendered := []core.User{{Name: "example-admin", NKey: adminKey, Publish: &everything, Subscribe: &everything, HasSeed: true}}
	for _, u := range users {
		u.seed, u.public = testnats.User(t)
		rendered = append(rendered, core.User{Name: u.name, NKey: u.public, Publish: &u.grant.Publish, Subscribe: &u.grant.Subscribe, HasSeed: true})
	}
	config, err := core.Authorization{Users: rendered}.Render(nil)
	require.NoError(t, err)
	_, uri := testnats.StartConfig(t, config, []string{"-js"}, false)

	admin, _ := connectGranted(t, uri, adminSeed)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	makeCIEventsStream(t, js)

	conns := make(map[string]*natsgo.Conn, len(users))
	refusals := make(map[string]<-chan error, len(users))
	for _, u := range users {
		conns[u.name], refusals[u.name] = connectGranted(t, uri, u.seed)
	}
	var want []string
	for _, u := range users {
		body := `{"from":"` + u.name + `"}`
		if u.stored {
			want = append(want, body)
		}
		require.NoError(t, conns[u.name].Publish(subject, []byte(body)), "%s: publish %s", u.name, subject)
		require.NoError(t, conns[u.name].Flush(), "%s: flush", u.name)
	}
	held := testwait.Until(t, "the CI events stream to hold Dispatch's and the webhook listener host's messages", func() ([]string, bool) {
		held, read := ciEventsBodies(js)
		if !read {
			return nil, false
		}
		for _, body := range want {
			if !slices.Contains(held, body) {
				return held, false
			}
		}
		return held, true
	})
	slices.Sort(held)
	require.Equal(t, slices.Sorted(slices.Values(want)), held, "the CI events stream holds a message of a user its rendered grant should refuse")
	for _, u := range users {
		if !u.stored {
			requirePublishRefused(t, refusals[u.name], subject)
		}
	}

	for _, u := range users {
		_, err := conns[u.name].SubscribeSync(subject)
		require.NoError(t, err)
		require.NoError(t, conns[u.name].Flush(), "%s: flush", u.name)
		requireSubscribeRefused(t, refusals[u.name], subject)
	}
	host := conns["example-host-a"]
	_, err = host.SubscribeSync(contracts.CITopicPrefix + ">")
	require.NoError(t, err)
	require.NoError(t, host.Flush())
	requireSubscribeRefused(t, refusals["example-host-a"], contracts.CITopicPrefix+">")
}

// makeCIEventsStream makes, through js, the CI events stream as its row of topology.Declared()
// declares it, on one replica and with a byte limit of 1 MiB, which a single test server takes.
func makeCIEventsStream(t *testing.T, js natsgo.JetStreamContext) {
	t.Helper()
	for _, store := range topology.Declared() {
		if store.Name() == topology.CIEventsStream {
			stream := store.Config()
			stream.Replicas, stream.MaxBytes = 1, 1<<20
			_, err := js.AddStream(&stream)
			require.NoError(t, err, "make %s", topology.CIEventsStream)
			return
		}
	}
	t.Fatalf("topology.Declared() holds no row of %s", topology.CIEventsStream)
}

// ciEventsBodies are the bodies the CI events stream holds, oldest first, as js reads them
// (testnats.StoredMessages), and whether the read answered.
func ciEventsBodies(js natsgo.JetStreamContext) ([]string, bool) {
	stored, err := testnats.StoredMessages(js, topology.CIEventsStream)
	if err != nil {
		return nil, false
	}
	var held []string
	for _, msg := range stored {
		held = append(held, string(msg.Data))
	}
	return held, true
}

// On a server whose authorization is the one this module renders, the user every session on a
// host shares (HostPermissions) is refused, by name, the update of the interest bucket's stream
// that adds a republish of its keys onto the CI lane, and the key it then writes, which that
// bucket stores, reaches no CI lane. The control is a listener's own user (ListenerPermissions),
// whose listener raises that bucket: its same update is answered, and the key it writes next is
// the one message the CI events stream holds, so the read sees a republish where one is made.
func TestTheRenderedHostUserCannotRepublishOntoTheCILane(t *testing.T) {
	t.Parallel()
	interests := "KV_" + bus.InterestBucket
	keys := "$KV." + bus.InterestBucket + "."
	adminSeed, adminKey := testnats.User(t)
	hostSeed, hostKey := testnats.User(t)
	listenerSeed, listenerKey := testnats.User(t)
	host, listener := core.HostPermissions("example-host-a"), core.ListenerPermissions("example-listener")
	everything := core.Rules{Allow: []string{">"}}
	config, err := core.Authorization{Users: []core.User{
		{Name: "example-admin", NKey: adminKey, Publish: &everything, Subscribe: &everything, HasSeed: true},
		{Name: "example-host-a", NKey: hostKey, Publish: &host.Publish, Subscribe: &host.Subscribe, HasSeed: true},
		{Name: "example-listener", NKey: listenerKey, Publish: &listener.Publish, Subscribe: &listener.Subscribe, HasSeed: true},
	}}.Render(nil)
	require.NoError(t, err)
	_, uri := testnats.StartConfig(t, config, []string{"-js"}, false)
	adminConn, _ := connectGranted(t, uri, adminSeed)
	admin, err := adminConn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	makeCIEventsStream(t, admin)
	_, err = admin.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.InterestBucket, Storage: natsgo.MemoryStorage})
	require.NoError(t, err, "make the interest bucket")
	info, err := admin.StreamInfo(interests)
	require.NoError(t, err)
	republishing := info.Config
	republishing.RePublish = &natsgo.RePublish{Source: keys + ">", Destination: contracts.CITopicPrefix + "workflow_job.>"}
	body, err := json.Marshal(republishing)
	require.NoError(t, err)

	hostConn, hostRefusals := connectGranted(t, uri, hostSeed)
	update := "$JS.API.STREAM.UPDATE." + interests
	require.NoError(t, hostConn.Publish(update, body))
	require.NoError(t, hostConn.Flush())
	requirePublishRefused(t, hostRefusals, update)
	require.NoError(t, hostConn.Publish(keys+"host", []byte("written-by-host")))
	require.NoError(t, hostConn.Flush())
	// A core publish is stored after Flush returns, so the read waits for it.
	testwait.Until(t, interests+" to hold the host's write, without which a republish would carry nothing", func() (struct{}, bool) {
		_, err := admin.GetLastMsg(interests, keys+"host")
		return struct{}{}, err == nil
	})

	listenerConn, _ := connectGranted(t, uri, listenerSeed)
	listenerJS, err := listenerConn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = listenerJS.UpdateStream(&republishing)
	require.NoError(t, err, "the listener's own user updates a bucket its listener raises")
	const control = "written-by-listener"
	require.NoError(t, listenerConn.Publish(keys+"listener", []byte(control)))
	require.NoError(t, listenerConn.Flush())
	held := testwait.Until(t, "the CI events stream to store the listener's republished key", func() ([]string, bool) {
		held, read := ciEventsBodies(admin)
		return held, read && slices.Contains(held, control)
	})
	require.Equal(t, []string{control}, held, "the CI events stream holds a republish of a user its rendered grant should refuse")
}
