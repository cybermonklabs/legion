//go:build natslive

package core_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	sessionToken   = "example-session-token"
	deliverS1      = "notifications.envoy.deliver.S1"
	deliverS2      = "notifications.envoy.deliver.S2"
	exampleStream  = "EXAMPLE"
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

var hubArgs = []string{"-js"}

func (r *calloutRig) startOn(t *testing.T, config string, answerDelay time.Duration) string {
	t.Helper()
	_, uri := testnats.StartImageReady(t, testnats.HubImage, config, hubArgs)
	r.serve(t, uri, answerDelay)
	return uri
}

func connectWhenUp(t *testing.T, server, seed string, options ...natsgo.Option) *natsgo.Conn {
	t.Helper()
	var conn *natsgo.Conn
	_ = testwait.Until(t, fmt.Sprintf("the NATS server at %s to accept the seed's user", server), func() (error, bool) {
		var err error
		conn, err = testnats.ConnectSeed(t, server, seed, options...)
		return err, err == nil
	})
	t.Cleanup(conn.Close)
	return conn
}

func (r *calloutRig) serve(t *testing.T, uri string, answerDelay time.Duration) {
	t.Helper()
	r.connectService(t, uri, "", answerDelay)
}

func (r *calloutRig) connectService(t *testing.T, server, queue string, answerDelay time.Duration, options ...natsgo.Option) {
	t.Helper()
	conn := connectWhenUp(t, server, r.serviceSeed, options...)
	_, err := conn.QueueSubscribe(calloutSubject, queue, r.answering(t, answerDelay))
	require.NoError(t, err)
	require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
}

func (r *calloutRig) answering(t *testing.T, answerDelay time.Duration) natsgo.MsgHandler {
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
		var callbackEntry time.Time
		if answerDelay > 0 {
			callbackEntry = time.Now()
		}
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
		var prepared time.Time
		if answerDelay > 0 {
			prepared = time.Now()
			time.Sleep(time.Until(callbackEntry.Add(answerDelay)))
		}
		err = r.answer(m, sealed)
		if answerDelay > 0 {
			publishReturned := time.Now()
			phase := "publish-queued"
			if err != nil {
				phase = "publish-failed"
			}
			t.Logf("callout answer phases: callback-entry=%s, prepared=+%s, %s=+%s, configured-target=+%s; publish-queued means Respond returned successfully, not that the server received the answer",
				callbackEntry.Format(time.RFC3339Nano), prepared.Sub(callbackEntry), phase, publishReturned.Sub(callbackEntry), answerDelay)
		}
		if err != nil {
			t.Error(err)
		}
	}
}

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

func (r *calloutRig) answer(m *natsgo.Msg, sealed []byte) error {
	if err := m.Respond(sealed); err != nil {
		return fmt.Errorf("answer the authorization request: %w", err)
	}
	r.requests.Add(1)
	return nil
}

func (r *calloutRig) awaitAnswers(t testing.TB, want int64, why string) int64 {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("the auth service to answer at least %d requests (%s)", want, why), func() (int64, bool) {
		count := r.requests.Load()
		return count, count >= want
	})
}

func (r *calloutRig) requireRequests(t *testing.T, want int64, why string) {
	t.Helper()
	require.Equal(t, want, r.awaitAnswers(t, want, why), why)
}

// TestTheRigCountsARequestOnlyAfterItsAnswer: calloutRig.answer counts a request only after
// Respond queues its prepared response successfully. Each row prepares a well-formed sealed
// request whose answer cannot be published (unboundAuthorizationRequest), from a client it admits
// and from one it refuses: answer returns that failure and counts nothing.
//
// Control: count the request before m.Respond; each row fails with "the rig counted a request it
// did not answer".
func TestTheRigCountsARequestOnlyAfterItsAnswer(t *testing.T) {
	t.Parallel()
	for name, token := range map[string]string{"an admitted client": sessionToken, "a refused client": "example-wrong-token"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCalloutRig(t, false)
			curveKey, err := rig.curve.PublicKey()
			require.NoError(t, err)
			issuerKey, err := rig.issuer.PublicKey()
			require.NoError(t, err)

			message := unboundAuthorizationRequest(t, issuerKey, curveKey, token)
			sealed, err := rig.prepareAnswer(message)
			require.NoError(t, err)
			err = rig.answer(message, sealed)

			require.EqualError(t, err, "answer the authorization request: "+natsgo.ErrMsgNotBound.Error(),
				"the rig opened, decoded, signed and sealed the request, and returned only the answer it could not send")
			require.Zero(t, rig.requests.Load(), "the rig counted a request it did not answer")
		})
	}
}

// The rendered callout block on the hub's image: the hub keeps its global account, so turning the
// callout on needs no move, and the server sends to the auth service exactly the clients that are
// not its static users.
func TestAuthCalloutOnTheHubServer(t *testing.T) {
	t.Parallel()
	t.Run("a stream written before the callout reads whole after it", func(t *testing.T) {
		t.Parallel()
		rig := newCalloutRig(t, false)
		store := testnats.ImageStore(t)
		ctr, uri := testnats.StartImageReady(t, testnats.HubImage, rig.render(t, false), hubArgs, store...)
		conn := connectWhenUp(t, uri, rig.staticSeed)
		js, err := conn.JetStream(testnats.MaxWait(t))
		require.NoError(t, err)
		_, err = js.AddStream(&natsgo.StreamConfig{Name: exampleStream, Subjects: []string{"example.>"}})
		require.NoError(t, err)
		for i := range streamMessages {
			_, err := js.Publish("example.message", []byte{byte(i)})
			require.NoError(t, err)
		}
		conn.Close()
		stop := 10 * time.Second
		require.NoError(t, ctr.Stop(context.Background(), &stop))

		_, uri = testnats.StartImageReady(t, testnats.HubImage, rig.render(t, true), hubArgs, store...)
		rig.serve(t, uri, 0)
		conn, err = testnats.ConnectSeed(t, uri, rig.staticSeed)
		require.NoError(t, err)
		t.Cleanup(conn.Close)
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
		uri := rig.startOn(t, rig.render(t, true), 0)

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

	t.Run("a keyed user left out of auth_users is sent to the callout and refused", func(t *testing.T) {
		t.Parallel()
		rig := newCalloutRig(t, false)
		staticKey := rig.authorization.Users[0].NKey
		text := rig.render(t, true)
		edited := strings.Replace(text, `auth_users: ["`+staticKey+`", `, `auth_users: [`, 1)
		require.NotEqual(t, text, edited, "the edit must take the static user's key out of auth_users")
		uri := rig.startOn(t, edited, 0)
		_, err := testnats.ConnectSeed(t, uri, rig.staticSeed)
		require.ErrorIs(t, err, natsgo.ErrAuthorization)
		rig.requireRequests(t, 1, "the static user was sent to the callout")
	})

	t.Run("with a noAuthUser, a client with no credential becomes it with no callout request", func(t *testing.T) {
		t.Parallel()
		rig := newCalloutRig(t, true)
		uri := rig.startOn(t, rig.render(t, true), 0)
		client, errs := connect(t, uri, "")
		require.NoError(t, client.Publish("sessions.allowed", nil))
		require.NoError(t, client.Publish("example.static-only", nil))
		requireViolation(t, client, errs, `Publish to "example.static-only"`)
		rig.requireRequests(t, 0, "the session user is in auth_users, so a client becoming it reaches no callout")
	})
}
