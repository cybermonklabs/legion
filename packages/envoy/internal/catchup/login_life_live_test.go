//go:build natslive

package catchup_test

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/presence"
)

type authService struct {
	mu       sync.Mutex
	admitted map[string]int
	refusing int
}

func (a *authService) refuseNext(logins int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.refusing = logins
}

func (a *authService) refuses(user string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if user == string(sessionA) || a.refusing == 0 {
		a.admitted[user]++
		return false
	}
	a.refusing--
	return true
}

func (a *authService) refusalsLeft() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.refusing
}

func (a *authService) logins(user string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.admitted[user]
}

func startAuthService(t *testing.T, url string, keys testnats.CalloutKeys, serviceLife time.Duration) *authService {
	t.Helper()
	issuer, err := nkeys.FromSeed([]byte(keys.IssuerSeed))
	require.NoError(t, err)
	curve, err := nkeys.FromCurveSeed([]byte(keys.XKeySeed))
	require.NoError(t, err)
	grants := map[string]natsgrant.Permissions{
		natsgrant.KindCatchupAnswer: natsgrant.CatchupAnswer(),
		natsgrant.KindCatchupStore:  natsgrant.CatchupStore(),
		string(sessionA):            sessionGrant(t, sessionA),
	}
	a := &authService{admitted: map[string]int{}}
	conn, err := testnats.ConnectSeed(t, url, keys.ServiceSeed)
	require.NoError(t, err)
	t.Cleanup(func() {
		ended := make(chan struct{})
		conn.SetClosedHandler(func(*natsgo.Conn) { close(ended) })
		if err := conn.Drain(); err == nil {
			testwait.Receive(t, "the login service to give its last answers", ended)
		}
		conn.Close()
	})
	admit := func(m *natsgo.Msg) error {
		opened, err := curve.Open(m.Data, m.Header.Get("Nats-Server-Xkey"))
		if err != nil {
			return err
		}
		claims, err := jwt.DecodeAuthorizationRequestClaims(string(opened))
		if err != nil {
			return err
		}
		name := claims.ConnectOptions.Username
		user := jwt.NewUserClaims(claims.UserNkey)
		user.Audience, user.Name = "$G", name
		user.Pub.Allow, user.Sub.Allow = grants[name].Publish, grants[name].Subscribe
		if name != string(sessionA) {
			user.Expires = time.Now().Add(serviceLife).Unix()
		}
		response := jwt.NewAuthorizationResponseClaims(claims.UserNkey)
		response.Audience = claims.Server.ID
		if a.refuses(name) {
			response.Error = "refused by the test"
		} else if response.Jwt, err = user.Encode(issuer); err != nil {
			return err
		}
		token, err := response.Encode(issuer)
		if err != nil {
			return err
		}
		sealed, err := curve.Seal([]byte(token), claims.Server.XKey)
		if err != nil {
			return err
		}
		return m.Respond(sealed)
	}
	sub, err := conn.Subscribe("$SYS.REQ.USER.AUTH", func(m *natsgo.Msg) {
		if err := admit(m); err != nil {
			t.Errorf("admit a login: %v", err)
		}
	})
	require.NoError(t, err)
	closed := make(chan struct{})
	sub.SetClosedHandler(func(string) { close(closed) })
	t.Cleanup(func() {
		require.NoError(t, sub.Unsubscribe())
		testwait.ReceiveInCleanup(t, "the login in hand to be answered", closed)
	})
	require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
	return a
}

func startHubWithAuth(t *testing.T, serviceLife time.Duration) (*hub, *authService) {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	cluster := testnats.StartClusterWithCallout(t, 3, keys, testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}})
	admin, err := testnats.ConnectSeed(t, cluster.URL(), adminSeed)
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	testnats.CreateStreamOn(t, admin, bucketStream(3))
	return hubOf(t, cluster, admin), startAuthService(t, cluster.URL(), keys, serviceLife)
}

func TestHeartbeatsAndTheRecordGoOnAcrossTheEndOfEachLogin(t *testing.T) {
	t.Parallel()
	h, auth := startHubWithAuth(t, 3*time.Second)
	r := runReplicaWith(t, h.url, clocktest.New(time.Now()), tokenThatEnds(time.Now().Add(10*time.Minute)))
	r.awaitReady(t, http.StatusOK)
	tryAgain(t, attendsAfter, r)
	first := h.awaitRecord(t, "the first record", after(presence.ServiceRecord{}))
	session := h.signIn(t, sessionA)
	r.waits.limitBy(clock.Real())

	last := first
	for auth.logins(natsgrant.KindCatchupAnswer) < 4 || auth.logins(natsgrant.KindCatchupStore) < 4 {
		testwait.Until(t, "a heartbeat to stand", func() (native.HeartbeatAnswer, bool) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			answer, err := session.tryBeat(t, ctx, "a1")
			return answer, err == nil && answer.Presence == native.HeartbeatPresenceStands
		})
		last = testwait.Until(t, "the next record", func() (presence.ServiceRecord, bool) {
			letPass(t, recordAgain, r)
			record := h.record(t)
			return record, record.Revision > last.Revision
		})
		require.True(t, last.Since.Equal(first.Since), "the end of a login shows as a break: %+v after %+v", last, first)
	}
}
