//go:build natslive

package core_test

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnkeys"
)

// The tests in this file start nats-server containers through testnats, so they run only under the
// natslive tag: a plain `go test ./...`, as a release job runs it, needs no Docker. CI runs them
// as //packages/envoy/infra/core:core_natslive_test, in a test leg of ci.yaml.

// liveUsers is an authorization in the placeholder's shape with fresh keys, whose seeds the
// real-server tests connect with; the fallback is grantable apart from everything else.
type liveUsers struct {
	listenerSeed, daemonSeed string
	authorization            core.Authorization
}

func newLiveUsers(t *testing.T, fallback bool) liveUsers {
	t.Helper()
	listenerSeed, listener := testnkeys.User(t)
	daemonSeed, daemon := testnkeys.User(t)
	_, fallbackKey := testnkeys.User(t)
	a := core.Authorization{Users: []core.User{
		{
			Name:      "example-listener",
			NKey:      listener,
			Publish:   &core.Rules{Allow: []string{"envoy.example.>"}, Deny: []string{"envoy.example.private"}},
			Subscribe: &core.Rules{Allow: []string{"_INBOX.>", "notifications.café.>"}},
			HasSeed:   true,
		},
		{
			Name:      "example-daemon",
			NKey:      daemon,
			Publish:   &core.Rules{Allow: []string{"$JS.API.>"}},
			Subscribe: &core.Rules{Allow: []string{"_INBOX.>", "legion.work workers"}},
			HasSeed:   true,
		},
		{
			Name:      "example-fallback",
			NKey:      fallbackKey,
			Publish:   &core.Rules{Allow: []string{"fallback.>"}},
			Subscribe: &core.Rules{Allow: []string{"_INBOX.>", "fallback.>"}},
		},
		{Name: "example-pending", HasSeed: true},
	}}
	if fallback {
		a.NoAuthUser = "example-fallback"
	}
	return liveUsers{listenerSeed: listenerSeed, daemonSeed: daemonSeed, authorization: a}
}

func (u liveUsers) render(t *testing.T) string {
	t.Helper()
	text, err := u.authorization.Render(header)
	require.NoError(t, err)
	return text
}

// connect connects to uri, as the user whose seed is seed when it is not empty, then opts, and
// returns the connection with the channel the server's asynchronous errors arrive on, in the order
// it sent them.
func connect(t *testing.T, uri, seed string, opts ...natsgo.Option) (*natsgo.Conn, <-chan error) {
	t.Helper()
	errs := make(chan error, 16)
	conn, err := testnats.ConnectSeed(t, uri, seed, append(opts,
		natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) { errs <- err }))...)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn, errs
}

// requireViolation requires the next error the server sent to be exactly its permissions violation
// for want ("Publish to …", "Subscription to …"), as nats.go reports it. The whole text is
// compared because the server's violations nest: a refused queue subscription is "Subscription to
// "s" using queue "q"", which holds the plain subscription's text. Every allowed operation a test
// makes comes before the refused one, so a violation for it would arrive first and fail here.
//
// The server sends the violation before the flush's PONG, and nats.go records it as the
// connection's last error as it reads it, before it queues the error callback (nats.go v1.55.0
// processTransientError). So once the flush returns, the last error says whether the violation
// came, and a grant that let the operation through fails here at once rather than at the test's
// deadline; the callback's delivery, which only a loaded machine delays, is then waited for.
func requireViolation(t *testing.T, conn *natsgo.Conn, errs <-chan error, want string) {
	t.Helper()
	require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
	text := "nats: permissions violation: Permissions Violation for " + want
	require.EqualError(t, conn.LastError(), text, "the server reported no permissions violation for %s by the flush's answer", want)
	err := testwait.Receive(t, "the error callback's delivery of the permissions violation for "+want, errs)
	require.ErrorIs(t, err, natsgo.ErrPermissionViolation)
	require.EqualError(t, err, text)
}

// The rendered block, as a server's whole configuration, on both the plain image and the hub's.
func TestRenderedAuthorizationOnRealServers(t *testing.T) {
	t.Parallel()
	for _, image := range testnats.Images {
		t.Run(image.Name, func(t *testing.T) {
			t.Parallel()
			t.Run("without a fallback", func(t *testing.T) {
				t.Parallel()
				users := newLiveUsers(t, false)
				_, uri := testnats.StartImageConfig(t, image.Ref, users.render(t), []string{"-js"}, false)

				t.Run("a client with its user's seed connects", func(t *testing.T) {
					conn, _ := connect(t, uri, users.listenerSeed)
					require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
				})
				t.Run("a client with no credential is refused", func(t *testing.T) {
					_, err := testnats.ConnectSeed(t, uri, "")
					require.ErrorIs(t, err, natsgo.ErrAuthorization)
				})
				t.Run("a publish outside the user's grant is a permissions violation", func(t *testing.T) {
					conn, errs := connect(t, uri, users.listenerSeed)
					require.NoError(t, conn.Publish("envoy.example.allowed", nil))
					require.NoError(t, conn.Publish("outside.example", nil))
					requireViolation(t, conn, errs, `Publish to "outside.example"`)
					require.NoError(t, conn.Publish("envoy.example.private", nil))
					requireViolation(t, conn, errs, `Publish to "envoy.example.private"`)
				})
				t.Run("the subscribe grant holds the non-ASCII subject as written", func(t *testing.T) {
					conn, errs := connect(t, uri, users.listenerSeed)
					_, err := conn.SubscribeSync("notifications.café.x")
					require.NoError(t, err)
					_, err = conn.SubscribeSync("notifications.cafe.x")
					require.NoError(t, err)
					requireViolation(t, conn, errs, `Subscription to "notifications.cafe.x"`)
				})
				t.Run("the queue-scoped entry admits only its queue group", func(t *testing.T) {
					conn, errs := connect(t, uri, users.daemonSeed)
					_, err := conn.QueueSubscribeSync("legion.work", "workers")
					require.NoError(t, err)
					_, err = conn.SubscribeSync("legion.work")
					require.NoError(t, err)
					requireViolation(t, conn, errs, `Subscription to "legion.work"`)
				})
			})
			t.Run("with a fallback, a client with no credential has the fallback's grant", func(t *testing.T) {
				t.Parallel()
				users := newLiveUsers(t, true)
				_, uri := testnats.StartImageConfig(t, image.Ref, users.render(t), []string{"-js"}, true)
				conn, errs := connect(t, uri, "")
				require.NoError(t, conn.Publish("fallback.allowed", nil))
				require.NoError(t, conn.Publish("envoy.example.listener-only", nil))
				requireViolation(t, conn, errs, `Publish to "envoy.example.listener-only"`)
			})
		})
	}
}

// A subscribe deny, on both images: the plain form Validate accepts refuses a queue subscription
// and a plain one to a subject it covers, and neither receives a message published there, while an
// allowed subscription does. The queue-scoped form, which nats-server before 2.15 enforces more
// loosely than it reads, never reaches a server: Render refuses it.
func TestSubscribeDenyOnRealServers(t *testing.T) {
	t.Parallel()
	subscriberSeed, subscriber := testnkeys.User(t)
	publisherSeed, publisher := testnkeys.User(t)
	authorization := func(deny ...string) core.Authorization {
		return core.Authorization{Users: []core.User{
			{
				Name: "example-subscriber", NKey: subscriber, HasSeed: true,
				Publish:   &core.Rules{Allow: []string{"_INBOX.>"}},
				Subscribe: &core.Rules{Allow: []string{">"}, Deny: deny},
			},
			{
				Name: "example-publisher", NKey: publisher, HasSeed: true,
				Publish:   &core.Rules{Allow: []string{">"}},
				Subscribe: &core.Rules{Allow: []string{"_INBOX.>"}},
			},
		}}
	}
	_, err := authorization("secret.>", "secret.x q1").Render(header)
	require.ErrorContains(t, err, `users[0] "example-subscriber": subscribe.deny[1] "secret.x q1" names a queue group`)
	_, err = authorization("secret.x q1").Render(header)
	require.ErrorContains(t, err, `users[0] "example-subscriber": subscribe.deny[0] "secret.x q1" names a queue group`)

	config, err := authorization("secret.>").Render(header)
	require.NoError(t, err)
	for _, image := range testnats.Images {
		t.Run(image.Name, func(t *testing.T) {
			t.Parallel()
			_, uri := testnats.StartImageConfig(t, image.Ref, config, []string{"-js"}, false)
			conn, errs := connect(t, uri, subscriberSeed)
			allowed, err := conn.SubscribeSync("public.x")
			require.NoError(t, err)
			queued, err := conn.QueueSubscribeSync("secret.x", "q2")
			require.NoError(t, err)
			requireViolation(t, conn, errs, `Subscription to "secret.x" using queue "q2"`)
			plain, err := conn.SubscribeSync("secret.x")
			require.NoError(t, err)
			requireViolation(t, conn, errs, `Subscription to "secret.x"`)

			pub, _ := connect(t, uri, publisherSeed)
			require.NoError(t, pub.Publish("secret.x", []byte("denied")))
			require.NoError(t, pub.Publish("public.x", []byte("allowed")))
			require.NoError(t, pub.FlushWithContext(testnats.Context(t)))
			msg, err := allowed.NextMsgWithContext(testwait.Context(t))
			require.NoError(t, err, "the allowed subscription receives what the publisher sent")
			require.Equal(t, "allowed", string(msg.Data))
			// The server refused both subscribes (requireViolation above), so it holds neither and
			// delivers them nothing. The read needs no wait: secret.x was published before
			// public.x on one connection, so a delivery of it would have reached the subscriber's
			// connection, and nats.go's one reader, before the message allowed returned.
			for _, sub := range []*natsgo.Subscription{queued, plain} {
				pending, _, err := sub.Pending()
				require.NoError(t, err)
				require.Zero(t, pending, "a denied subscription to %q receives nothing", sub.Subject)
			}
		})
	}
}
