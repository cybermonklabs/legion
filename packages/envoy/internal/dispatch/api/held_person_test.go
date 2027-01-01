package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func requireClosedByTheHeartbeatAfter(t *testing.T, fake *clocktest.Fake, client *socketClient, next time.Time, heartbeat time.Duration, what string) {
	t.Helper()
	for _, at := range []time.Time{next, next.Add(heartbeat)} {
		fake.Set(at)
		after := at.Add(heartbeat)
		testwait.Until(t, what+": the socket's end, or its heartbeat armed for "+after.Format(time.RFC3339Nano), func() ([]time.Time, bool) {
			armed := fake.ArmedChannelTimers()
			return armed, !client.open() || slices.ContainsFunc(armed, after.Equal)
		})
		if !client.open() {
			break
		}
	}
	if client.open() {
		t.Fatalf("%s stayed open through its heartbeat at %s, the first after its person was held, want it closed with 1008", what, next.Format(time.RFC3339Nano))
	}
	// A held person signs in again: the socket closes (1008), and is not rotated, as an expired
	// credential is (4001, which the page answers by reopening it at once through her credential).
	switch code, _ := client.closeCode(t); code {
	case gws.ClosePolicyViolation:
	case contracts.LiveSocketMaxAgeClose:
		t.Fatalf("%s was rotated (%d) once its person was held, want it closed with 1008", what, code)
	default:
		t.Fatalf("%s closed with %d once its person was held, want 1008", what, code)
	}
}

func TestALiveSocketOfAHeldPersonCloses(t *testing.T) {
	t.Parallel()
	requireHoldDatabase(t)
	t.Run("a personal token's socket", func(t *testing.T) {
		t.Parallel()
		resolutions := clocktest.New(time.Now())
		opened := resolutions.Now()
		rig := newLiveSocketRig(t, testServerOptions{clock: resolutions, liveSocketClock: clocktest.Held(), standing: standingAnswers{}})
		heartbeat := rig.served.Deps.CredentialCheck
		token := personalTokenOwnedBy(t, rig.database, "alice", model.ScopePerson)
		client := rig.dial(t, withBearer(token))

		next := driveHeartbeats(t, rig.served, resolutions, opened.Add(heartbeat), 3, heartbeat, 1)
		client.sentNothingUnread(t, "the socket of alice's personal token while she is not held")
		holdPerson(t, rig.database, "alice", "")
		rig.served.Deps.IdentityCache.ForgetLogin("alice")
		requireClosedByTheHeartbeatAfter(t, resolutions, client, next, heartbeat, "the socket of alice's personal token")
	})
	t.Run("a broker token's socket, held through introspection alone", func(t *testing.T) {
		t.Parallel()
		answer := liveNamedTokenAt("", time.Now())
		heartbeat, err := ciphertoken.ValidFor(answer)
		if err != nil {
			t.Fatal(err)
		}
		fake := clocktest.New(time.Now())
		opened := fake.Now()
		broker := ciphertokentest.NewStubBroker(t)
		rig := newLiveSocketRig(t, testServerOptions{
			clock: fake, liveSocketClock: clocktest.Held(), liveSocketPingClock: clocktest.Held(), credentialCheck: heartbeat,
			brokerTokens: stubBrokerTokens(t, broker, func(options *ciphertoken.Options) { options.Now = fake.Now }),
			standing:     standingAnswers{},
		})
		caller := newBrokerCaller(t)
		const token = "alices-broker-token-holding-the-socket-open"
		broker.Says(token, liveNamedTokenAt(caller.jkt, opened))
		client := rig.dial(t, presentedHeaders(caller.presenting(t, http.MethodGet, "/ws/live", token, nil)))

		next := driveHeartbeats(t, rig.served, fake, opened.Add(heartbeat), 3, heartbeat, 1)
		client.sentNothingUnread(t, "the socket of alice's broker token while the broker answers her not held")
		held := liveNamedTokenAt(caller.jkt, opened)
		held.Held = true
		broker.Says(token, held)
		requireClosedByTheHeartbeatAfter(t, fake, client, next, heartbeat, "the socket of alice's broker token")
		var recorded bool
		if err := rig.database.Pool.QueryRow(context.Background(), `select coalesce(held_since > signed_in_at, false) from people where email = 'alice'`).Scan(&recorded); err != nil || recorded {
			t.Fatalf("alice's row records a hold (%t, %v): the socket was to close on the broker's answer alone", recorded, err)
		}
	})
}

func TestAPersonalTokenSocketClosesWithinNineSecondsOfAHold(t *testing.T) {
	for _, sameProcess := range []bool{true, false} {
		name := "second process reaches the cache deadline"
		if sameProcess {
			name = "writing process drops before the next check"
		}
		t.Run(name, func(t *testing.T) {
			hold := newGoogleHold(t)
			const person = "ada@" + holdDomainOfTheseTests
			hold.signIn(person, "g-ada")
			fake := clocktest.New(time.Now())
			cache := identity.NewCache(fake)
			hold.membership.Cache = cache
			if !sameProcess {
				hold.membership.Cache = identity.NewCache(fake)
			}
			rig := newLiveSocketRig(t, testServerOptions{
				store: hold.database, standing: hold.membership, identityCache: cache, clock: fake,
				liveSocketClock: clocktest.Held(), liveSocketPingClock: clocktest.Held(),
			})
			check := rig.served.Deps.CredentialCheck
			if budget := identity.IdentityCacheTTL + check + defaultSocketCheckBound; budget > 9*time.Second {
				t.Fatalf("credential cache + next check + check time = %s, want at most 9s", budget)
			}
			token := personalTokenOwnedBy(t, hold.database, person, model.ScopePerson)
			client := rig.dial(t, withBearer(token))
			heldAt := fake.Now()
			first := heldAt.Add(check)
			awaitArmedAt(t, fake, "the first credential check", first)
			hold.google.RefuseRefreshOf(person)
			hold.confirmedAgo(person, 2*identity.MembershipMaxAge)
			if _, err := hold.membership.Confirm(t.Context(), person); !errors.Is(err, identity.ErrEndedHeld) || !hold.recordsAHold(person) {
				t.Fatalf("refresh did not commit the hold: %v", err)
			}
			next := first
			if !sameProcess {
				for next.Before(heldAt.Add(identity.IdentityCacheTTL)) {
					next = driveHeartbeats(t, rig.served, fake, next, 1, check, 1)
				}
			}
			fake.Set(next.Add(-time.Nanosecond))
			if !client.open() {
				t.Fatal("the socket closed before the first check that could see the hold")
			}
			awaitArmedAt(t, fake, "the first credential check that can see the hold", next)
			fake.Set(next)
			if _, ended := testwait.Within(client.ended, 9*time.Second-next.Sub(heldAt)); !ended {
				t.Fatal("the socket remained open at the nine-second hold bound")
			}
			if code, _ := client.closeCode(t); code != gws.ClosePolicyViolation {
				t.Fatalf("the first check that could see the hold closed with %d, want 1008", code)
			}
			if elapsed := next.Sub(heldAt) + defaultSocketCheckBound; elapsed > 9*time.Second {
				t.Fatalf("close-check bound after the hold = %s, want at most 9s", elapsed)
			}
		})
	}
}
