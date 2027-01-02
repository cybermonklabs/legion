package cipherclient

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/http/httpproxy"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherfake/accountsession"
	"github.com/sjawhar/envoy/internal/testwait"
)

const sessionAccount = "account-session@example.iam.gserviceaccount.com"

func newAccountSession(t *testing.T, rig *accountsession.Rig) *AccountSession {
	t.Helper()
	session, err := NewAccountSession(AccountSessionConfig{
		Broker: cipheraddr.New(rig.BrokerURL + "/"), Account: sessionAccount, Session: "account-session-test",
		Reason: "the account session's test asks for this name", IAMCredentialsURL: rig.IAMURL, Getenv: os.Getenv,
	})
	require.NoError(t, err)
	return session
}

func renewalDue(session *AccountSession) {
	session.mu.Lock()
	defer session.mu.Unlock()
	session.current.renewAt = time.Time{}
}

func TestAnAccountSessionRefusesAPlainHTTPBrokerOnTheNetwork(t *testing.T) {
	t.Parallel()
	for broker, refused := range map[string]bool{
		"http://secrets.example": true, "http://10.0.0.7:8443": true,
		"http://127.0.0.1:8443": false, "http://[::1]:8443": false, "http://localhost:8443": false, "https://secrets.example": false,
	} {
		_, err := NewAccountSession(AccountSessionConfig{Broker: cipheraddr.New(broker), Account: sessionAccount, Session: "s", Reason: "r", Getenv: os.Getenv})
		if refused {
			require.Error(t, err, broker)
		} else {
			require.NoError(t, err, broker)
		}
	}
}

func TestAnHTTPLocalhostInCapitalsIsRefusedBeforeHTTPProxyGetsACredential(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, names string
		send        func(t *testing.T, client *http.Client, address string) error
	}{
		{"an account session's broker", "", func(t *testing.T, client *http.Client, address string) error {
			token := filepath.Join(t.TempDir(), "token")
			require.NoError(t, os.WriteFile(token, []byte("eyJhbGciOiJSUzI1NiJ9."+
				base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"system:serviceaccount:example:example","kubernetes.io":{"pod":{"uid":"example-uid"}}}`))+".c2ln"), 0o600))
			session, err := NewAccountSession(AccountSessionConfig{Broker: cipheraddr.New(address), HTTP: client, Reason: "r", Getenv: os.Getenv,
				PodToken: ProjectedToken{Path: token}, PodService: "example-service"})
			if err == nil {
				_, err = session.AirlockGrant(t.Context(), "PROFILE_A")
			}
			return err
		}},
		{"the URL GitHub Actions gives", ActionsIDTokenRequestURLVar, func(t *testing.T, client *http.Client, address string) error {
			identity := &GitHubActionsIdentity{RequestURL: address + "/idtoken", RequestToken: actionsRequestToken, Audience: "https://broker.example", HTTP: client}
			_, _, err := identity.Token(t.Context())
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for address, reaches := range map[string]bool{"http://LOCALHOST:8443": false, "control: https://LOCALHOST:8443": true} {
				var received atomic.Int64
				proxy := newRawServer(t, func(w http.ResponseWriter, _ *http.Request) {
					received.Add(1)
					w.WriteHeader(http.StatusBadGateway)
				})
				proxyFor := (&httpproxy.Config{HTTPProxy: proxy, HTTPSProxy: proxy}).ProxyFunc()
				transport := ownTransport(t)
				transport.Proxy = func(r *http.Request) (*url.URL, error) { return proxyFor(r.URL) }
				err := row.send(t, &http.Client{Transport: transport}, strings.TrimPrefix(address, "control: "))
				require.Error(t, err, address)
				if reaches {
					require.NotZero(t, received.Load(), "%s: the proxy saw no request, so it cannot show that the refused address would have reached it", address)
					continue
				}
				require.Zero(t, received.Load(), "HTTP_PROXY received a request meant for a loopback host")
				if row.names != "" {
					require.ErrorContains(t, err, row.names)
				}
			}
		})
	}
}

//nolint:paralleltest // t.Setenv of GCE_METADATA_HOST through accountsession.NewRig
func TestAnAccountSessionReleaseSaysWhetherItRegisteredTheSession(t *testing.T) {
	const name = "PROFILE_A"
	rig := accountsession.NewRig(t, sessionAccount)
	session := newAccountSession(t, rig)

	first, err := session.AirlockGrant(t.Context(), name)
	require.NoError(t, err)
	require.True(t, first.Registered, "the first release registered the session")
	require.NotEmpty(t, first.Placeholder)
	require.NotEmpty(t, first.ProxyPassword)
	live, err := session.AirlockGrant(t.Context(), name)
	require.NoError(t, err)
	require.False(t, live.Registered, "a release from the live session")
	renewalDue(session)
	renewed, err := session.AirlockGrant(t.Context(), name)
	require.NoError(t, err)
	require.False(t, renewed.Registered, "a release from the live session, renewed first")
	require.Equal(t, 1, rig.Trades())

	rig.EndSessions()
	afterRequest, err := session.AirlockGrant(t.Context(), name)
	require.NoError(t, err)
	require.True(t, afterRequest.Registered, "the release after the request found the session ended")
	rig.EndSessions()
	renewalDue(session)
	afterRenewal, err := session.AirlockGrant(t.Context(), name)
	require.NoError(t, err)
	require.True(t, afterRenewal.Registered, "the release after the renewal found the session ended")
	require.Equal(t, 3, rig.Trades())

	rig.EndSessions()
	rig.Refuse(name, "requester-not-listed")
	refused, err := session.AirlockGrant(t.Context(), name)
	require.ErrorContains(t, err, name+": requester-not-listed")
	require.True(t, refused.Registered, "the refusal of a request on a session registered for it")
	require.Equal(t, 4, rig.Trades())

	requests := rig.Requests()
	require.Len(t, requests, 6)
	enrollments := make([]string, len(requests))
	for i, request := range requests {
		enrollments[i] = request.Enrollment
	}
	require.Equal(t, []string{enrollments[0], enrollments[0], enrollments[0]}, enrollments[:3], "the live session's requests")
	require.Len(t, slices.Compact(enrollments), 4, "each later request on a session registered for it")
}

//nolint:paralleltest // t.Setenv of GCE_METADATA_HOST through accountsession.NewRig
func TestAnAccountSessionRegistersAgainOnceItsCredentialEnds(t *testing.T) {
	const name = "PROFILE_A"
	rig := accountsession.NewRig(t, sessionAccount)
	session := newAccountSession(t, rig)
	first, err := session.AirlockGrant(t.Context(), name)
	require.NoError(t, err)
	require.True(t, first.Registered)

	rig.ExpireCredential(sessionAccount)
	renewalDue(session)
	again, err := session.AirlockGrant(t.Context(), name)
	require.NoError(t, err, "the grant after the session's credential ended")
	require.True(t, again.Registered, "the renewal refused ENROLLMENT_NOT_LIVE registered the session again")
	require.NotEmpty(t, again.Placeholder)
	require.Equal(t, 2, rig.Trades())
	requests := rig.Requests()
	require.Len(t, requests, 2)
	require.NotEqual(t, requests[0].Enrollment, requests[1].Enrollment, "the second request is on the new session")
}

//nolint:paralleltest // t.Setenv of GCE_METADATA_HOST through accountsession.NewRig
func TestAnAccountSessionCancelsARequestTheBrokerHoldsForAnApprover(t *testing.T) {
	rig := accountsession.NewRig(t, sessionAccount)
	rig.Hold("PROFILE_HELD")
	session := newAccountSession(t, rig)
	_, err := session.AirlockGrant(t.Context(), "PROFILE_GRANTED")
	require.NoError(t, err)
	held, err := session.AirlockGrant(t.Context(), "PROFILE_HELD")
	require.Error(t, err)
	require.Nil(t, errors.Unwrap(err), "the refusal %q wraps a cause, as a failed cancel would", err)
	require.Empty(t, held.Placeholder)
	requests := rig.Requests()
	require.Len(t, requests, 2)
	require.Equal(t, []string{"PROFILE_GRANTED"}, requests[0].Profiles)
	require.False(t, requests[0].Cancelled, "a granted request is not cancelled")
	require.Equal(t, []string{"PROFILE_HELD"}, requests[1].Profiles)
	require.Equal(t, requests[0].Enrollment, requests[1].Enrollment)
	require.True(t, requests[1].Cancelled, "the held request was cancelled by the session that made it")
}

//nolint:paralleltest // t.Setenv of GCE_METADATA_HOST through accountsession.NewRig
func TestAnAccountSessionWaiterGivesUpWithItsContext(t *testing.T) {
	rig := accountsession.NewRig(t, sessionAccount)
	session := newAccountSession(t, rig)
	taken, resume := rig.StallTrades()
	holder := make(chan error, 1)
	go func() {
		_, err := session.AirlockGrant(t.Context(), "PROFILE_A")
		holder <- err
	}()
	testwait.Receive(t, "the broker taking the holder's trade", taken)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	waiting := &waitContext{Context: ctx, waiting: make(chan struct{})}
	waiter := make(chan error, 1)
	go func() {
		_, err := session.AirlockGrant(waiting, "PROFILE_B")
		waiter <- err
	}()
	testwait.Receive(t, "the waiter to reach the held lock", waiting.waiting)
	cancel()
	err := testwait.Receive(t, "the waiter's answer while the broker still holds the trade", waiter)
	require.ErrorIs(t, err, context.Canceled)
	require.Empty(t, rig.Requests(), "the waiter asked for nothing")

	resume()
	require.NoError(t, testwait.Receive(t, "the holder's grant once its trade was answered", holder))
	require.Equal(t, 1, rig.Trades())
}

type waitContext struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

func (c *waitContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}
