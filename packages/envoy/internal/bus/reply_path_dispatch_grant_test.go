package bus_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/testnatscallout"
)

func TestTheFirstConfirmationSettlesBeforeDialReturns(t *testing.T) {
	t.Parallel()
	const machine = "host-1"
	seed, public := testnats.User(t)
	dispatch := natsgrant.FamilyDeny(natsgrant.Dispatch(machine, natslayout.StoreAccountWords()), natsgrant.FamilyGrantListener)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: dispatch.Publish, Deny: dispatch.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: dispatch.Subscribe, Deny: dispatch.SubscribeDeny},
	}})
	rp, err := bus.DialReplyPath([]string{server.URL()}, natsgrant.DispatchOutboxInbox(machine), nil,
		bus.WithEnvironment(testnats.SeedOnly(seed)), bus.WithName(t.Name()), bus.WithConnectInBackground())
	if err != nil {
		t.Fatalf("dial the reply path: %v", err)
	}
	t.Cleanup(rp.Close)
	status := rp.Status()
	if _, settled := status.Settled.(bus.ConfirmedOutcome); !settled || status.State != bus.ReplyConfirmed || !status.Up || !status.Ready() || !rp.Connected() {
		t.Fatalf("under Dispatch's grant the reply path reads %+v, fence %t, once DialReplyPath returned; want ConfirmedOutcome settled in a live, confirmed life with the fence open", status, rp.Connected())
	}
}

func TestARefusedInboxIsConfirmedOnceTheBrokerGrantsItAtTheNextSignIn(t *testing.T) {
	t.Parallel()
	const (
		account    = "system:serviceaccount:example-ns:example-service"
		machine    = "example-dispatch"
		probeEvery = 2 * time.Second
	)
	issued := time.Now().Truncate(time.Second)
	token, tokenFile := testnatscallout.ServiceToken(t, account, issued)
	var grants atomic.Bool
	withoutInbox := testnatscallout.WithoutSubscription(natsgrant.DispatchReplyPrefix(machine) + ".>")
	hub := testnatscallout.StartDeciding(t, "dispatch/"+machine+"/*="+account,
		func(_ context.Context, raw string) (string, bool, time.Time, time.Time, error) {
			if raw != token {
				return "", false, time.Time{}, time.Time{}, errors.New("not the token of the hub's one service")
			}
			return account, false, issued, issued.Add(50 * time.Minute), nil
		},
		func(ctx context.Context, deps natscallout.Deps, services []config.NATSService, request natscallout.Request) (natscallout.Decision, error) {
			if grants.Load() {
				return natscallout.Decide(ctx, deps, services, request)
			}
			return withoutInbox(ctx, deps, services, request)
		})
	fake := clocktest.New(time.Now())
	probes := make(chan struct{}, 64)
	rp, err := bus.DialReplyPath([]string{hub.URL()}, natsgrant.DispatchOutboxInbox(machine), nil,
		bus.WithEnvironment(lookupOf(map[string]string{bus.ServiceTokenFileEnvVar: tokenFile})), bus.WithName(t.Name()),
		bus.WithConnectInBackground(), bus.WithClock(fake),
		bus.WithReplyPathHooks(bus.ReplyPathHooks{ConfirmationStarts: func() { probes <- struct{}{} }}))
	require.NoError(t, err)
	t.Cleanup(rp.Close)
	await := func(what string, want bus.ReplyPathState) {
		t.Helper()
		testwait.UntilChanged(t, what, func() (bus.ReplyPathStatus, bool, <-chan struct{}) {
			changed := rp.ConnectionChanged()
			status := rp.Status()
			return status, status.State == want, changed
		})
	}
	testwait.Receive(t, "the first sign-in's probe", probes)
	await("the inbox refused under a grant without it", bus.ReplyRefused)
	require.False(t, rp.Status().Ready(), "a reply path that was never confirmed is ready while its inbox is refused")

	grants.Store(true)
	for probed := probeEvery; probed <= 28*time.Second; probed += probeEvery {
		fake.Advance(probeEvery)
		testwait.Receive(t, "the probe of the refused inbox at "+probed.String(), probes)
		require.Equal(t, bus.ReplyRefused, rp.Status().State, "the state at %s, on a sign-in from before the grant", probed)
	}
	require.Len(t, hub.Tokens(), 1, "the sign-ins 28 s after the refusal")

	fake.Advance(probeEvery)
	testwait.Receive(t, "the next probe, 30 s after the refusal", probes)
	require.Len(t, hub.Tokens(), 2, "the sign-ins 30 s after the refusal: the first one keeps the grant that it began with, so only another can take the inbox")
	await("the inbox confirmed at the second sign-in", bus.ReplyConfirmed)
	require.True(t, rp.Connected(), "the fence is shut on a confirmed inbox")
	require.True(t, rp.Status().Ready(), "a reply path whose inbox is confirmed is not ready")
}
