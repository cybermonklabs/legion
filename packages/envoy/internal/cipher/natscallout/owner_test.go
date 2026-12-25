//go:build unix

package natscallout

import (
	"testing"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestTheOwnerCreatesPullsAndAcknowledgesItsWake(t *testing.T) {
	t.Parallel()
	const account = "system:serviceaccount:example-ns:example-watch"
	const stream = "ENVOY_NOTIFICATIONS"
	const durable = "ownerwake-theorem-session"
	const lane = "notifications.envoy.ownerwake.theorem-session"
	const inbox = "_INBOX_envoy.owner.theorem-session"
	ctx := testwait.Context(t)

	entries, err := config.ParseNATSServices("owner/-/*="+account, boot.Settings{})
	require.NoError(t, err)
	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	_, url := testnats.StartWithCalloutServer(t, keys, testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}})
	admin, err := testnats.ConnectSeed(t, url, adminSeed)
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	adminJS, err := jetstream.New(admin)
	require.NoError(t, err)
	_, err = adminJS.CreateStream(ctx, jetstream.StreamConfig{Name: stream, Subjects: []string{"notifications.>"}})
	require.NoError(t, err)

	settings := serviceSettings(t, url, keys)
	settings.Services = entries
	startServiceWith(t, settings, Deps{ServiceToken: readUnsignedToken}, Decide)
	owner := connectService(t, url, hourLong(account), inbox)
	ownerJS, err := jetstream.New(owner.Conn)
	require.NoError(t, err)
	cfg := natsgrant.OwnerWakeConsumer()
	require.Equal(t, jetstream.ConsumerConfig{Durable: durable, FilterSubject: lane, AckPolicy: jetstream.AckExplicitPolicy}, cfg)
	consumer, err := ownerJS.CreateConsumer(ctx, stream, cfg)
	require.NoError(t, err)
	_, err = adminJS.Publish(ctx, lane, []byte("wake"))
	require.NoError(t, err)
	wake, err := consumer.Next(jetstream.FetchContext(ctx))
	require.NoError(t, err)
	require.Equal(t, []byte("wake"), wake.Data())
	require.NoError(t, wake.DoubleAck(ctx))

	for _, verb := range []string{"PAUSE", "RESET", "DELETE"} {
		owner.refused(t, "$JS.API.CONSUMER."+verb+"."+stream+"."+durable, nil)
	}
	owner.refused(t, "$JS.API.CONSUMER.CREATE."+stream+"."+durable+".notifications.envoy.ownerwake.other", nil)
	owner.refused(t, "$KV.envoy_session_ends.end.theorem-session.ses_a.op", nil)
	_, err = owner.SubscribeSync(lane)
	require.NoError(t, err)
	require.NoError(t, owner.Flush())
	testwait.Eventually(t, "bare wake-lane subscription is refused", func() bool {
		return owner.errs.seen(`Permissions Violation for Subscription to "` + lane + `"`)
	})

	readback, err := adminJS.Consumer(ctx, stream, durable)
	require.NoError(t, err)
	require.Equal(t, uint64(1), readback.CachedInfo().AckFloor.Stream)
}
