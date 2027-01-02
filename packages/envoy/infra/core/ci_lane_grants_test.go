package core_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

type ciLaneUser struct {
	name   string
	grant  core.Permissions
	stored bool
	seed   string
}

func TestRenderedCILaneGrants(t *testing.T) {
	t.Parallel()
	listener := &ciLaneUser{name: "example-listener", grant: core.ListenerPermissions("example-listener")}
	host := &ciLaneUser{name: "example-host-a", grant: core.HostPermissions("example-host-a")}
	users := []*ciLaneUser{
		listener,
		host,
		{name: "example-webhook", grant: core.WebhookListenerPermissions("example-webhook"), stored: true},
		{name: "example-dispatch", grant: core.DispatchPermissions("example-dispatch"), stored: true},
	}
	adminSeed, adminKey := testnats.User(t)
	everything := core.Rules{Allow: []string{">"}}
	rendered := []core.User{{Name: "example-admin", NKey: adminKey, Publish: &everything, Subscribe: &everything, HasSeed: true}}
	for _, u := range users {
		seed, public := testnats.User(t)
		u.seed = seed
		rendered = append(rendered, core.User{Name: u.name, NKey: public, Publish: &u.grant.Publish, Subscribe: &u.grant.Subscribe, HasSeed: true})
	}
	config, err := core.Authorization{Users: rendered}.Render(nil)
	require.NoError(t, err)
	_, uri := testnats.StartConfig(t, config, []string{"-js"}, false)

	ctx := testnats.Context(t)
	admin, js, _ := connectGrantedWith(t, uri, adminSeed, testnats.MaxWait(t))
	t.Run("only Dispatch and the webhook listener publish on the CI lane", func(t *testing.T) {
		makeCIEventsStream(t, js)
		t.Cleanup(func() {
			require.NoError(t, js.DeleteStream(topology.CIEventsStream, natsgo.Context(ctx)))
		})
		checkCILanePublishes(t, uri, js, users)
	})
	t.Run("the host cannot republish onto the CI lane", func(t *testing.T) {
		makeCIEventsStream(t, js)
		checkCILaneRepublish(t, uri, admin, js, host.seed, listener.seed)
	})
}

func checkCILanePublishes(t *testing.T, uri string, js natsgo.JetStreamContext, users []*ciLaneUser) {
	t.Helper()
	ctx := testnats.Context(t)
	conns := make(map[string]*natsgo.Conn, len(users))
	refusals := make(map[string]<-chan error, len(users))
	for _, u := range users {
		conns[u.name], refusals[u.name] = connectGranted(t, uri, u.seed)
	}
	subject := contracts.GithubCISubject("acme", "widgets", contracts.GithubWorkflowJob)
	var want []string
	for _, u := range users {
		body := `{"from":"` + u.name + `"}`
		if u.stored {
			want = append(want, body)
		}
		require.NoError(t, conns[u.name].Publish(subject, []byte(body)), "%s: publish %s", u.name, subject)
		require.NoError(t, conns[u.name].FlushWithContext(ctx), "%s: flush", u.name)
	}
	held := testwait.Until(t, "the CI events stream to hold Dispatch's and the webhook listener's messages", func() ([]string, bool) {
		held, read := ciEventsBodies(ctx, js)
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
		require.NoError(t, conns[u.name].FlushWithContext(ctx), "%s: flush", u.name)
		requireSubscribeRefused(t, refusals[u.name], subject)
	}
	host := conns["example-host-a"]
	_, err := host.SubscribeSync(contracts.CITopicPrefix + ">")
	require.NoError(t, err)
	require.NoError(t, host.FlushWithContext(ctx))
	requireSubscribeRefused(t, refusals["example-host-a"], contracts.CITopicPrefix+">")
}

func makeCIEventsStream(t *testing.T, js natsgo.JetStreamContext) {
	t.Helper()
	for _, store := range topology.Declared() {
		if store.Name() == topology.CIEventsStream {
			stream := store.Config()
			stream.Replicas, stream.MaxBytes = 1, 1<<20
			_, err := js.AddStream(&stream, natsgo.Context(testnats.Context(t)))
			require.NoError(t, err, "make %s", topology.CIEventsStream)
			return
		}
	}
	t.Fatalf("topology.Declared() holds no row of %s", topology.CIEventsStream)
}

func ciEventsBodies(ctx context.Context, js natsgo.JetStreamContext) ([]string, bool) {
	info, err := js.StreamInfo(topology.CIEventsStream, natsgo.Context(ctx))
	if err != nil || info.State.Msgs == 0 {
		return nil, err == nil
	}
	held := make([]string, 0, info.State.Msgs)
	for seq := info.State.FirstSeq; seq <= info.State.LastSeq; seq++ {
		msg, err := js.GetMsg(topology.CIEventsStream, seq, natsgo.Context(ctx))
		if err != nil {
			return nil, false
		}
		held = append(held, string(msg.Data))
	}
	return held, true
}

func checkCILaneRepublish(t *testing.T, uri string, adminConn *natsgo.Conn, admin natsgo.JetStreamContext, hostSeed, listenerSeed string) {
	t.Helper()
	ctx := testnats.Context(t)
	registry := "KV_" + bus.LegionAgentBucket
	keys := "$KV." + bus.LegionAgentBucket + "."
	buckets, err := jetstream.New(adminConn)
	require.NoError(t, err)
	_, err = buckets.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: bus.LegionAgentBucket, Storage: jetstream.MemoryStorage})
	require.NoError(t, err, "make the agents' bucket")
	info, err := admin.StreamInfo(registry, natsgo.Context(ctx))
	require.NoError(t, err)
	republishing := info.Config
	republishing.RePublish = &natsgo.RePublish{Source: keys + ">", Destination: contracts.CITopicPrefix + "workflow_job.>"}
	body, err := json.Marshal(republishing)
	require.NoError(t, err)

	hostConn, hostRefusals := connectGranted(t, uri, hostSeed)
	update := "$JS.API.STREAM.UPDATE." + registry
	require.NoError(t, hostConn.Publish(update, body))
	require.NoError(t, hostConn.FlushWithContext(ctx))
	requirePublishRefused(t, hostRefusals, update)

	listenerConn, listenerJS, _ := connectGrantedWith(t, uri, listenerSeed, testnats.MaxWait(t))
	_, err = listenerJS.UpdateStream(&republishing, natsgo.Context(ctx))
	require.NoError(t, err, "the listener's own user updates a bucket its listener raises")
	const control = "written-by-listener"
	require.NoError(t, listenerConn.Publish(keys+"listener", []byte(control)))
	require.NoError(t, listenerConn.FlushWithContext(ctx))
	held := testwait.Until(t, "the CI events stream to store the listener's republished key", func() ([]string, bool) {
		held, read := ciEventsBodies(ctx, admin)
		return held, read && slices.Contains(held, control)
	})
	require.Equal(t, []string{control}, held, "the CI events stream holds a republish of a user its rendered grant should refuse")
}

func requireSubscribeRefused(t *testing.T, errs <-chan error, subject string) {
	t.Helper()
	requireRefused(t, errs, "Subscription", subject)
}

func requirePublishRefused(t *testing.T, errs <-chan error, subject string) {
	t.Helper()
	requireRefused(t, errs, "Publish", subject)
}

func requireRefused(t *testing.T, errs <-chan error, call, subject string) {
	t.Helper()
	want := call + ` to "` + subject + `"`
	timeout := time.After(10 * time.Second)
	for {
		select {
		case err := <-errs:
			if errors.Is(err, natsgo.ErrPermissionViolation) && strings.Contains(err.Error(), want) {
				return
			}
			t.Logf("another asynchronous error: %v", err)
		case <-timeout:
			t.Fatalf("the server reported no permissions violation naming %s", want)
		}
	}
}
