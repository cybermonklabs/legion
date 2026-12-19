package core_test

import (
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnkeys"
	"github.com/sjawhar/envoy/topology"
)

// On a server whose authorization is the one this module renders, with the CI events stream as its
// topology row declares it, a workflow_job published directly on the CI lane is stored only under
// DispatchPermissions and WebhookListenerHostPermissions. ListenerPermissions,
// ListenerHostPermissions, EdgePermissions and HostPermissions each send the same publish and are
// refused it by name, and the host's subscription to notifications.ci.> is refused by name too.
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
	adminSeed, adminKey := testnkeys.User(t)
	everything := core.Rules{Allow: []string{">"}}
	rendered := []core.User{{Name: "example-admin", NKey: adminKey, Publish: &everything, Subscribe: &everything, HasSeed: true}}
	for _, u := range users {
		u.seed, u.public = testnkeys.User(t)
		rendered = append(rendered, core.User{Name: u.name, NKey: u.public, Publish: &u.grant.Publish, Subscribe: &u.grant.Subscribe, HasSeed: true})
	}
	config, err := core.Authorization{Users: rendered}.Render(nil)
	require.NoError(t, err)
	_, uri := testnats.StartConfig(t, config, []string{"-js"}, false)

	_, js, _ := connectGranted(t, uri, adminSeed, 10*time.Second)
	made := false
	for _, store := range topology.Declared() {
		if store.Name() != topology.CIEventsStream {
			continue
		}
		stream := store.Config()
		stream.Replicas, stream.MaxBytes = 1, 1<<20
		_, err := js.AddStream(&stream)
		require.NoError(t, err, "make %s", topology.CIEventsStream)
		made = true
	}
	require.True(t, made, "topology.Declared() holds no row of %s", topology.CIEventsStream)

	conns := make(map[string]*natsgo.Conn, len(users))
	refusals := make(map[string]<-chan error, len(users))
	for _, u := range users {
		conns[u.name], _, refusals[u.name] = connectGranted(t, uri, u.seed, time.Second)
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
		info, err := js.StreamInfo(topology.CIEventsStream)
		if err != nil {
			return nil, false
		}
		var held []string
		for seq := info.State.FirstSeq; seq <= info.State.LastSeq && info.State.Msgs > 0; seq++ {
			msg, err := js.GetMsg(topology.CIEventsStream, seq)
			if err != nil {
				return nil, false
			}
			held = append(held, string(msg.Data))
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

	host := conns["example-host-a"]
	_, err = host.SubscribeSync(contracts.CITopicPrefix + ">")
	require.NoError(t, err)
	require.NoError(t, host.Flush())
	requireSubscribeRefused(t, refusals["example-host-a"], contracts.CITopicPrefix+">")
}
