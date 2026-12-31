package rendering_test

import (
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/aws/rendering"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/nats"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRenderedDaemonCannotCreateAnotherListenersDurable(t *testing.T) {
	t.Parallel()
	const rate = "notifications.envoy.github_rate._none.trial"
	const protected = "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.listener-other"
	seed, key := testnats.User(t)
	observerSeed, observerKey := testnats.User(t)
	args := rendering.AuthorizationArgs{
		Users: []rendering.UserArgs{
			{Name: "trial-daemon", NKey: key, Daemon: true},
			{
				Name: "trial-observer", NKey: observerKey, HasSeed: true,
				Publish:   &nats.RulesArgs{Allow: []string{rate}},
				Subscribe: &nats.RulesArgs{Allow: []string{rate, protected}},
			},
		},
		ProtectedConsumers: &rendering.ProtectedConsumersArgs{Projects: []string{"INFRA"}, ListenerMachineIDs: []string{"other"}},
	}
	auth, err := args.Core()
	require.NoError(t, err)
	t.Run("the same request is admitted when the protected deny is absent", func(t *testing.T) {
		broken := *auth
		broken.Users = slices.Clone(auth.Users)
		broken.Users[0].Publish = &core.Rules{Allow: auth.Users[0].Publish.Allow}
		address := startAuthorizationServer(t, broken, observerSeed)
		observer := listenForSubjects(t, address, observerSeed, protected)
		daemon := dialWithSeed(t, address, seed)
		require.NoError(t, daemon.Publish(protected, []byte("control")))
		msg := testwait.Receive(t, "the observed control request", observer)
		require.Equal(t, protected, msg.Subject)
	})
	t.Run("the rendered grant sends rate events and refuses the protected request", func(t *testing.T) {
		address := startAuthorizationServer(t, *auth, observerSeed)
		observed := listenForSubjects(t, address, observerSeed, rate, protected)
		refusals := make(chan error, 2)
		daemon := dialWithSeed(t, address, seed, natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
			refusals <- err
		}))
		require.NoError(t, daemon.Publish(rate, []byte("control")))
		msg := testwait.Receive(t, "the daemon's allowed rate publication", observed)
		require.Equal(t, rate, msg.Subject)
		require.Equal(t, "control", string(msg.Data))

		require.NoError(t, daemon.Publish(protected, nil))
		err := testwait.Receive(t, "the server's refusal of the protected consumer request", refusals)
		require.ErrorIs(t, err, natsgo.ErrPermissionViolation)
		require.ErrorContains(t, err, protected)
	})
}

func startAuthorizationServer(t *testing.T, auth core.Authorization, seed string) string {
	t.Helper()
	config, err := auth.AWSConfig(nil)
	require.NoError(t, err)
	_, address := testnats.StartConfig(t, config, nil, false, testnats.AwaitSeed(seed))
	return address
}

func listenForSubjects(t *testing.T, address, seed string, subjects ...string) <-chan *natsgo.Msg {
	t.Helper()
	observed := make(chan *natsgo.Msg, len(subjects))
	observer := dialWithSeed(t, address, seed)
	for _, subject := range subjects {
		_, err := observer.ChanSubscribe(subject, observed)
		require.NoError(t, err)
	}
	require.NoError(t, observer.FlushWithContext(testnats.Context(t)))
	return observed
}

func dialWithSeed(t *testing.T, address, seed string, options ...natsgo.Option) *natsgo.Conn {
	t.Helper()
	conn, err := testnats.AwaitConnectSeed(t, address, seed, options...)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn
}
