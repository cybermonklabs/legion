//go:build natslive

package core_test

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nats-io/jwt/v2"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// These tests run the rendered callout block on the pinned NATS release, with an auth service
// of their own. It admits a client presenting
// sessionToken into the global account, $G, with one session's grant, and refuses every other.

const (
	// sessionToken is the one token the test's auth service admits.
	sessionToken = "example-session-token"
	// deliverS1 and deliverS2 are two sessions' delivery channels: the admitted client holds the
	// first and may not subscribe to the second.
	deliverS1 = "notifications.envoy.deliver.S1"
	deliverS2 = "notifications.envoy.deliver.S2"
	// exampleStream is the stream written before the callout is configured.
	exampleStream = "EXAMPLE"
	// streamMessages is how many messages the stream holds before the callout is configured.
	streamMessages = 51
)

type calloutRig struct {
	staticSeed, serviceSeed string
	issuer, curve           nkeys.KeyPair
	authorization           core.Authorization
	requests                atomic.Int64
}

func newCalloutRig(t *testing.T, session bool) *calloutRig {
	t.Helper()
	staticSeed, staticKey := testnats.User(t)
	serviceSeed, serviceKey := testnats.User(t)
	issuer, err := nkeys.CreateAccount()
	require.NoError(t, err)
	issuerKey, err := issuer.PublicKey()
	require.NoError(t, err)
	curve, err := nkeys.CreateCurveKeys()
	require.NoError(t, err)
	curveKey, err := curve.PublicKey()
	require.NoError(t, err)
	a := core.Authorization{
		Users: []core.User{
			{
				Name:      "example-static",
				NKey:      staticKey,
				Publish:   &core.Rules{Allow: []string{"$JS.API.>", "example.>", "notifications.envoy.deliver.>"}},
				Subscribe: &core.Rules{Allow: []string{"_INBOX.>"}},
				HasSeed:   true,
			},
			{
				Name:      "example-auth",
				NKey:      serviceKey,
				Publish:   &core.Rules{Allow: []string{"$SYS._INBOX.>"}},
				Subscribe: &core.Rules{Allow: []string{"$SYS.REQ.USER.AUTH"}},
				HasSeed:   true,
			},
		},
		Callout: &core.AuthCallout{Issuer: issuerKey, XKey: curveKey, ServiceUser: "example-auth"},
	}
	if session {
		_, sessionKey := testnats.User(t)
		a.Users = append(a.Users, core.User{
			Name:      "example-sessions",
			NKey:      sessionKey,
			Publish:   &core.Rules{Allow: []string{"sessions.>"}},
			Subscribe: &core.Rules{Allow: []string{"_INBOX.>", "sessions.>"}},
		})
		a.NoAuthUser = "example-sessions"
	}
	return &calloutRig{staticSeed: staticSeed, serviceSeed: serviceSeed, issuer: issuer, curve: curve, authorization: a}
}

func (r *calloutRig) render(t *testing.T, callout bool) string {
	t.Helper()
	a := r.authorization
	if !callout {
		a.Callout = nil
	}
	text, err := a.Render(header)
	require.NoError(t, err)
	return text
}

// startOn starts the pinned broker and connects the rig's auth service before any client
// that needs a callout can connect.
func (r *calloutRig) startOn(t *testing.T, config string) string {
	t.Helper()
	server := testnats.StartRelease(t, config, testnats.ReleaseOptions{})
	r.connectService(t, server.URL, "")
	return server.URL
}

// connectService connects the auth service's user directly (it is in auth_users), then
// subscribes to the authorization requests and flushes. An empty queue gives a plain
// subscription. The handler cleanup runs before the connection closes.
func (r *calloutRig) connectService(t *testing.T, uri, queue string, options ...natsgo.Option) {
	t.Helper()
	conn, _ := connect(t, uri, r.serviceSeed, options...)
	_, err := conn.QueueSubscribe(calloutSubject, queue, r.answering(t))
	require.NoError(t, err)
	require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
}

// answering waits for its active callbacks in cleanup: the server can finish a client's
// handshake before the handler returns, and nats.go's Close does not wait for it.
func (r *calloutRig) answering(t *testing.T) natsgo.MsgHandler {
	var mu sync.Mutex
	held, ending := 0, false
	t.Cleanup(func() {
		mu.Lock()
		ending = true
		mu.Unlock()
		testwait.Until(t, "the auth service's held callbacks to return", func() (int, bool) {
			mu.Lock()
			defer mu.Unlock()
			return held, held == 0
		})
	})
	return func(m *natsgo.Msg) {
		// Do not take a new callback once cleanup has begun.
		mu.Lock()
		if ending {
			mu.Unlock()
			return
		}
		held++
		mu.Unlock()
		defer func() {
			mu.Lock()
			held--
			mu.Unlock()
		}()
		sealed, err := r.prepareAnswer(m)
		if err != nil {
			t.Error(err)
			return
		}
		err = r.answer(m, sealed)
		if err != nil {
			t.Error(err)
		}
	}
}

// prepareAnswer opens and decodes a request sealed to the callout's xkey, signs the response, and
// seals it to the server's xkey without publishing or counting it. A client presenting sessionToken
// is admitted into $G, the user JWT's audience, which config mode reads as the account to place it
// in. Every other client is refused.
func (r *calloutRig) prepareAnswer(m *natsgo.Msg) ([]byte, error) {
	request, err := r.curve.Open(m.Data, m.Header.Get("Nats-Server-Xkey"))
	if err != nil {
		return nil, fmt.Errorf("open the sealed authorization request: %w", err)
	}
	claims, err := jwt.DecodeAuthorizationRequestClaims(string(request))
	if err != nil {
		return nil, fmt.Errorf("decode the authorization request: %w", err)
	}
	response := jwt.NewAuthorizationResponseClaims(claims.UserNkey)
	response.Audience = claims.Server.ID
	if claims.ConnectOptions.Token == sessionToken {
		user := jwt.NewUserClaims(claims.UserNkey)
		user.Audience = "$G"
		user.Pub.Allow.Add("_INBOX.>")
		user.Sub.Allow.Add("_INBOX.>", deliverS1)
		if response.Jwt, err = user.Encode(r.issuer); err != nil {
			return nil, fmt.Errorf("sign the user JWT: %w", err)
		}
	} else {
		response.Error = "example: no token this auth service admits"
	}
	token, err := response.Encode(r.issuer)
	if err != nil {
		return nil, fmt.Errorf("sign the authorization response: %w", err)
	}
	sealed, err := r.curve.Seal([]byte(token), claims.Server.XKey)
	if err != nil {
		return nil, fmt.Errorf("seal the authorization response: %w", err)
	}
	return sealed, nil
}

// answer queues a prepared response through Respond and counts the request only on success.
// That success is not server receipt.
func (r *calloutRig) answer(m *natsgo.Msg, sealed []byte) error {
	if err := m.Respond(sealed); err != nil {
		return fmt.Errorf("answer the authorization request: %w", err)
	}
	r.requests.Add(1)
	return nil
}

// awaitAnswers waits for the auth service to have answered at least want requests, failing with
// why when it never does, and returns that count. answer counts a request only after Respond
// queues its response successfully, and the server can finish the client's connection before
// that, so one read could come too early.
func (r *calloutRig) awaitAnswers(t testing.TB, want int64, why string) int64 {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("the auth service to answer at least %d requests (%s)", want, why), func() (int64, bool) {
		count := r.requests.Load()
		return count, count >= want
	})
}

// requireRequests requires that the auth service has answered want requests in all
// (awaitAnswers).
func (r *calloutRig) requireRequests(t *testing.T, want int64, why string) {
	t.Helper()
	require.Equal(t, want, r.awaitAnswers(t, want, why), why)
}

// The rendered callout block on the pinned NATS release: the hub keeps its global account,
// so turning the callout on needs no move. The server sends only clients that are not static
// users to the auth service.
func TestAuthCalloutOnTheHubServer(t *testing.T) {
	t.Parallel()
	// Turn on the callout over the same JetStream store by shutting down the original broker
	// before starting its replacement.
	t.Run("a stream written before the callout reads whole after it", func(t *testing.T) {
		t.Parallel()
		rig := newCalloutRig(t, false)
		options := testnats.ReleaseOptions{StoreDir: t.TempDir()}
		server := testnats.StartRelease(t, rig.render(t, false), options)
		conn, _ := connect(t, server.URL, rig.staticSeed)
		js, err := conn.JetStream(testnats.MaxWait(t))
		require.NoError(t, err)
		_, err = js.AddStream(&natsgo.StreamConfig{Name: exampleStream, Subjects: []string{"example.>"}})
		require.NoError(t, err)
		for i := range streamMessages {
			_, err := js.Publish("example.message", []byte{byte(i)})
			require.NoError(t, err)
		}
		conn.Close()
		server.Terminate(t)
		server.WaitExit(t, "SIGTERM")

		restarted := testnats.StartRelease(t, rig.render(t, true), options)
		rig.connectService(t, restarted.URL, "")
		conn, _ = connect(t, restarted.URL, rig.staticSeed)
		js, err = conn.JetStream(testnats.MaxWait(t))
		require.NoError(t, err)
		info, err := js.StreamInfo(exampleStream)
		require.NoError(t, err)
		require.Equal(t, uint64(streamMessages), info.State.Msgs)
		for seq := uint64(1); seq <= streamMessages; seq++ {
			msg, err := js.GetMsg(exampleStream, seq)
			require.NoError(t, err)
			require.Equal(t, []byte{byte(seq - 1)}, msg.Data)
		}
		rig.requireRequests(t, 0, "the static user is in auth_users, so its connections reach no callout")
	})

	t.Run("with the callout", func(t *testing.T) {
		t.Parallel()
		rig := newCalloutRig(t, false)
		uri := rig.startOn(t, rig.render(t, true))

		t.Run("a token client is placed in the global account and its grant holds", func(t *testing.T) {
			before := rig.requests.Load()
			client, errs := connect(t, uri, "", natsgo.Token(sessionToken))
			rig.requireRequests(t, before+1, "a client that is no static user is sent to the callout")
			sub, err := client.SubscribeSync(deliverS1)
			require.NoError(t, err)
			require.NoError(t, client.FlushWithContext(testnats.Context(t)))

			static, _ := connect(t, uri, rig.staticSeed)
			require.NoError(t, static.Publish(deliverS1, []byte("for S1")))
			require.NoError(t, static.FlushWithContext(testnats.Context(t)))
			msg, err := sub.NextMsgWithContext(testwait.Context(t))
			require.NoError(t, err, "the token client shares the static users' account, so it receives their messages")
			require.Equal(t, "for S1", string(msg.Data))

			_, err = client.SubscribeSync(deliverS2)
			require.NoError(t, err)
			requireViolation(t, client, errs, `Subscription to "`+deliverS2+`"`)
		})
		t.Run("a static user makes no callout request and keeps its static grant", func(t *testing.T) {
			before := rig.requests.Load()
			static, errs := connect(t, uri, rig.staticSeed)
			require.NoError(t, static.Publish("example.allowed", nil))
			require.NoError(t, static.Publish("outside.example", nil))
			requireViolation(t, static, errs, `Publish to "outside.example"`)
			rig.requireRequests(t, before, "a user listed in auth_users is admitted by its nkey alone")
		})
		t.Run("a wrong token is refused", func(t *testing.T) {
			before := rig.requests.Load()
			_, err := testnats.ConnectSeed(t, uri, "", natsgo.Token("example-wrong-token"))
			require.ErrorIs(t, err, natsgo.ErrAuthorization)
			rig.requireRequests(t, before+1, "the auth service refused it")
		})
		t.Run("a client with no credential is refused", func(t *testing.T) {
			before := rig.requests.Load()
			_, err := testnats.ConnectSeed(t, uri, "")
			require.ErrorIs(t, err, natsgo.ErrAuthorization)
			rig.requireRequests(t, before+1, "with no noAuthUser, a client with no credential is the auth service's to admit")
		})
	})

	// The control that auth_users must be derived from users: the same text with the static user's
	// key edited out of auth_users sends that user to the callout although its nkey signature is
	// valid, and the auth service, which knows no such client, refuses it.
	t.Run("a keyed user left out of auth_users is sent to the callout and refused", func(t *testing.T) {
		t.Parallel()
		rig := newCalloutRig(t, false)
		staticKey := rig.authorization.Users[0].NKey
		text := rig.render(t, true)
		edited := strings.Replace(text, `auth_users: ["`+staticKey+`", `, `auth_users: [`, 1)
		require.NotEqual(t, text, edited, "the edit must take the static user's key out of auth_users")
		uri := rig.startOn(t, edited)
		_, err := testnats.ConnectSeed(t, uri, rig.staticSeed)
		require.ErrorIs(t, err, natsgo.ErrAuthorization)
		rig.requireRequests(t, 1, "the static user was sent to the callout")
	})

	t.Run("with a noAuthUser, a client with no credential becomes it with no callout request", func(t *testing.T) {
		t.Parallel()
		rig := newCalloutRig(t, true)
		uri := rig.startOn(t, rig.render(t, true))
		client, errs := connect(t, uri, "")
		require.NoError(t, client.Publish("sessions.allowed", nil))
		require.NoError(t, client.Publish("example.static-only", nil))
		requireViolation(t, client, errs, `Publish to "example.static-only"`)
		rig.requireRequests(t, 0, "the session user is in auth_users, so a client becoming it reaches no callout")
	})
}
