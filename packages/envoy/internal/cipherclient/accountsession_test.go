package cipherclient

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipherclient/accountsessiontest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// sessionAccount is the account the rig's broker maps to accountsessiontest.WriterService.
const sessionAccount = "account-session@example.iam.gserviceaccount.com"

func newAccountSession(t *testing.T, rig *accountsessiontest.Rig) *AccountSession {
	t.Helper()
	session, err := NewAccountSession(AccountSessionConfig{
		Broker: cipheraddr.New(rig.BrokerURL + "/"), Account: sessionAccount, Session: "account-session-test",
		Reason: "the account session's test asks for this name", IAMCredentialsURL: rig.IAMURL,
	})
	require.NoError(t, err)
	return session
}

// renewalDue makes session's next call renew its session first, as one does once half its lease
// has passed.
func renewalDue(session *AccountSession) {
	session.mu.Lock()
	defer session.mu.Unlock()
	session.current.renewAt = time.Time{}
}

// The session sends the account's identity token to the broker and takes a grant's placeholder and
// the proxy's password back, so a broker URL in plain http is taken on a loopback host alone.
func TestAnAccountSessionRefusesAPlainHTTPBrokerOnTheNetwork(t *testing.T) {
	t.Parallel()
	for broker, refused := range map[string]bool{
		"http://secrets.example": true, "http://10.0.0.7:8443": true,
		"http://127.0.0.1:8443": false, "http://[::1]:8443": false, "http://localhost:8443": false, "https://secrets.example": false,
	} {
		_, err := NewAccountSession(AccountSessionConfig{Broker: cipheraddr.New(broker), Account: sessionAccount, Session: "s", Reason: "r"})
		if refused {
			require.ErrorContains(t, err, "an https URL, or http on a loopback host", broker)
		} else {
			require.NoError(t, err, broker)
		}
	}
}

// A release says Registered where its call registered the session: the first call, and the first
// after the broker ended the session, whether the request or the renewal found that out, and
// beside the error of a request that failed on the new session. A release from the live session
// does not say it, renewed or not.
func TestAnAccountSessionReleaseSaysWhetherItRegisteredTheSession(t *testing.T) {
	// Not parallel: t.Setenv of GCE_METADATA_HOST through accountsessiontest.NewRig
	const name = "PROFILE_A"
	rig := accountsessiontest.NewRig(t, sessionAccount)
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

// The credential a trade mints ends with the Google identity token it was traded for, while the
// session it enrolled stays live until its lease lapses: the broker refuses that session's renewal
// ENROLLMENT_NOT_LIVE, and every trade of the account answers the same credential, under which
// it refuses a new key ALREADY_ENROLLED for a runtime whose enrollment is still live. So the grant
// after the credential ended registers a session under a runtime of its own, and is released.
func TestAnAccountSessionRegistersAgainOnceItsCredentialEnds(t *testing.T) {
	// Not parallel: t.Setenv of GCE_METADATA_HOST through accountsessiontest.NewRig
	const name = "PROFILE_A"
	rig := accountsessiontest.NewRig(t, sessionAccount)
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

// A request the broker holds for an approver is cancelled by the session that made it, and the
// grant is an error saying so; a request the broker grants is not cancelled.
func TestAnAccountSessionCancelsARequestTheBrokerHoldsForAnApprover(t *testing.T) {
	// Not parallel: t.Setenv of GCE_METADATA_HOST through accountsessiontest.NewRig
	rig := accountsessiontest.NewRig(t, sessionAccount)
	rig.Hold("PROFILE_HELD")
	session := newAccountSession(t, rig)
	_, err := session.AirlockGrant(t.Context(), "PROFILE_GRANTED")
	require.NoError(t, err)
	held, err := session.AirlockGrant(t.Context(), "PROFILE_HELD")
	require.EqualError(t, err, "the broker held the request for an approver, so it was cancelled")
	require.Empty(t, held.Placeholder)
	requests := rig.Requests()
	require.Len(t, requests, 2)
	require.Equal(t, []string{"PROFILE_GRANTED"}, requests[0].Profiles)
	require.False(t, requests[0].Cancelled, "a granted request is not cancelled")
	require.Equal(t, []string{"PROFILE_HELD"}, requests[1].Profiles)
	require.Equal(t, requests[0].Enrollment, requests[1].Enrollment)
	require.True(t, requests[1].Cancelled, "the held request was cancelled by the session that made it")
}

// A call waits for the session, which another call holds through a trade, only while its own
// context lives: once that ends it answers its context's error, holding nothing, long before the
// holder's trade could give up (tradeTimeout), and the call that holds the session is released
// once the broker answers its trade.
func TestAnAccountSessionWaiterGivesUpWithItsContext(t *testing.T) {
	// Not parallel: t.Setenv of GCE_METADATA_HOST through accountsessiontest.NewRig
	rig := accountsessiontest.NewRig(t, sessionAccount)
	session := newAccountSession(t, rig)
	taken, resume := rig.StallTrades()
	holder := make(chan error, 1)
	go func() {
		_, err := session.AirlockGrant(t.Context(), "PROFILE_A")
		holder <- err
	}()
	testwait.Receive(t, "the broker taking the holder's trade", taken)

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	waiter := make(chan error, 1)
	began := time.Now()
	go func() {
		_, err := session.AirlockGrant(ctx, "PROFILE_B")
		waiter <- err
	}()
	err := testwait.Receive(t, "the waiter's answer once its own context ended", waiter)
	require.Less(t, time.Since(began), tradeTimeout/3, "the waiter answered at its own context's end, not once the holder's trade gave up")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Empty(t, rig.Requests(), "the waiter asked for nothing")

	resume()
	require.NoError(t, testwait.Receive(t, "the holder's grant once its trade was answered", holder))
	require.Equal(t, 1, rig.Trades())
}
