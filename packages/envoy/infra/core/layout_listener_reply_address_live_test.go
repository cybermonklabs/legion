package core_test

import (
	"testing"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

func TestAListenersReadPutsNoMessageOfItsOwnOnGitHubsLane(t *testing.T) {
	t.Parallel()
	const key, lane = "$KV." + bus.LegionAgentBucket + ".forged", "notifications.github.acme.widgets.push"
	get := "$JS.API.DIRECT.GET." + kvStream(bus.LegionAgentBucket) + "." + key
	for _, row := range []struct {
		name string
		gets []string
		lane uint64
	}{
		{"as granted", nil, 0},
		{"control: with a direct get", []string{"$JS.API.DIRECT.GET." + kvStream(bus.LegionAgentBucket) + ".>"}, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			grant, ok := core.KindGrant(core.KindListener, rigListener, false)
			require.True(t, ok)
			user := &rigStatic{name: "fixture-listener", grant: natsgrant.Permissions{
				Publish: append(grant.Publish.Allow, row.gets...), PublishDeny: grant.Publish.Deny,
				Subscribe: grant.Subscribe.Allow, SubscribeDeny: grant.Subscribe.Deny,
			}}
			h, admin := newRigHub(t, natslayout.StepNone), adminIn("")
			s := startRigServer(t, "layout-reply-address", "", withStatic(t, h.text(t, natslayout.Layout{}), admin, user))
			store := static(t, s.url, admin.name, admin.seed)
			log := createIn(t, store.Conn, bus.Stream, bus.StreamCarriedSubjects()...)
			_, err := rigJetStream(t, store.Conn).CreateStream(rigContext(t), jetstream.StreamConfig{
				Name: kvStream(bus.LegionAgentBucket), Subjects: []string{"$KV." + bus.LegionAgentBucket + ".>"},
				Storage: jetstream.MemoryStorage, AllowDirect: true,
			})
			require.NoError(t, err)

			listener := static(t, s.url, user.name, user.seed)
			requireRefusedPublish(t, listener, lane, "", []byte("forged"))
			requireAPIAnswer(t, listener.Conn, key, []byte("forged"))
			if row.gets == nil {
				requireRefusedPublish(t, listener, get, lane, nil)
			} else {
				require.NoError(t, listener.PublishRequest(get, lane, nil))
				require.Equal(t, "forged", string(requireAPIAnswer(t, listener.Conn, get, nil).Data))
			}
			storeOn(t, store.Conn, "notifications.agent.p1.s1", "stored after the answer")
			info, err := log.Info(rigContext(t), jetstream.WithSubjectFilter(lane))
			require.NoError(t, err)
			require.Equal(t, row.lane, info.State.Subjects[lane], "the messages on %s", lane)
		})
	}
}
