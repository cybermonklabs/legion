package requestkit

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
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func requireClosedByTheHeartbeatAfter(t *testing.T, fake *clocktest.Fake, client *api.SocketClient, next time.Time, heartbeat time.Duration, what string) {
	t.Helper()
	for _, at := range []time.Time{next, next.Add(heartbeat)} {
		fake.Set(at)
		after := at.Add(heartbeat)
		testwait.Until(t, what+": the socket's end, or its heartbeat armed for "+after.Format(time.RFC3339Nano), func() ([]time.Time, bool) {
			armed := fake.ArmedChannelTimers()
			return armed, !client.Open() || slices.ContainsFunc(armed, after.Equal)
		})
		if !client.Open() {
			break
		}
	}
	if client.Open() {
		t.Fatalf("%s stayed open through its heartbeat at %s, the first after its person was held, want it closed with 1008", what, next.Format(time.RFC3339Nano))
	}
	// A held person signs in again: the socket closes (1008), and is not rotated, as an expired
	// credential is (4001, which the page answers by reopening it at once through her credential).
	switch code, _ := client.CloseCode(t); code {
	case gws.ClosePolicyViolation:
	case contracts.LiveSocketMaxAgeClose:
		t.Fatalf("%s was rotated (%d) once its person was held, want it closed with 1008", what, code)
	default:
		t.Fatalf("%s closed with %d once its person was held, want 1008", what, code)
	}
}

func TestALiveSocketOfAHeldPersonCloses(t *testing.T) {
	t.Parallel()
	api.RequireHoldDatabase(t)
	t.Run("a personal token's socket", func(t *testing.T) {
		t.Parallel()
		resolutions := clocktest.New(time.Now())
		opened := resolutions.Now()
		rig := api.NewLiveSocketRig(t, api.TestServerOptions{Clock: resolutions, LiveSocketClock: clocktest.Held(), Standing: api.StandingAnswers{}})
		heartbeat := rig.Served.Deps.CredentialCheck
		token := api.PersonalTokenOwnedBy(t, rig.Database, "alice", model.ScopePerson)
		client := rig.Dial(t, api.WithBearer(token))

		next := api.DriveHeartbeats(t, rig.Served, resolutions, opened.Add(heartbeat), 3, heartbeat, 1)
		client.SentNothingUnread(t, "the socket of alice's personal token while she is not held")
		api.HoldPerson(t, rig.Database, "alice", "")
		rig.Served.Deps.IdentityCache.ForgetLogin("alice")
		requireClosedByTheHeartbeatAfter(t, resolutions, client, next, heartbeat, "the socket of alice's personal token")
	})
	t.Run("a broker token's socket, held through introspection alone", func(t *testing.T) {
		t.Parallel()
		answer := api.LiveNamedTokenAt("", time.Now())
		heartbeat, err := ciphertoken.ValidFor(answer)
		if err != nil {
			t.Fatal(err)
		}
		fake := clocktest.New(time.Now())
		opened := fake.Now()
		broker := ciphertokentest.NewStubBroker(t)
		rig := api.NewLiveSocketRig(t, api.TestServerOptions{
			Clock: fake, LiveSocketClock: clocktest.Held(), LiveSocketPingClock: clocktest.Held(), CredentialCheck: heartbeat,
			BrokerTokens: api.StubBrokerTokens(t, broker, func(options *ciphertoken.Options) { options.Now = fake.Now }),
			Standing:     api.StandingAnswers{},
		})
		caller := api.NewBrokerCaller(t)
		const token = "alices-broker-token-holding-the-socket-open"
		broker.Says(token, api.LiveNamedTokenAt(caller.Jkt, opened))
		client := rig.Dial(t, api.PresentedHeaders(caller.Presenting(t, http.MethodGet, "/ws/live", token, nil)))

		next := api.DriveHeartbeats(t, rig.Served, fake, opened.Add(heartbeat), 3, heartbeat, 1)
		client.SentNothingUnread(t, "the socket of alice's broker token while the broker answers her not held")
		held := api.LiveNamedTokenAt(caller.Jkt, opened)
		held.Held = true
		broker.Says(token, held)
		requireClosedByTheHeartbeatAfter(t, fake, client, next, heartbeat, "the socket of alice's broker token")
		var recorded bool
		if err := rig.Database.Pool.QueryRow(context.Background(), `select coalesce(held_since > signed_in_at, false) from people where email = 'alice'`).Scan(&recorded); err != nil || recorded {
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
			hold := api.NewGoogleHold(t)
			const person = "ada@" + api.HoldDomainOfTheseTests
			hold.SignIn(person, "g-ada")
			fake := clocktest.New(time.Now())
			cache := identity.NewCache(fake)
			hold.Membership.Cache = cache
			if !sameProcess {
				hold.Membership.Cache = identity.NewCache(fake)
			}
			rig := api.NewLiveSocketRig(t, api.TestServerOptions{
				Store: hold.Database, Standing: hold.Membership, IdentityCache: cache, Clock: fake,
				LiveSocketClock: clocktest.Held(), LiveSocketPingClock: clocktest.Held(),
			})
			check := rig.Served.Deps.CredentialCheck
			if budget := identity.IdentityCacheTTL + check + DefaultSocketCheckBound; budget > 9*time.Second {
				t.Fatalf("credential cache + next check + check time = %s, want at most 9s", budget)
			}
			token := api.PersonalTokenOwnedBy(t, hold.Database, person, model.ScopePerson)
			client := rig.Dial(t, api.WithBearer(token))
			heldAt := fake.Now()
			first := heldAt.Add(check)
			api.AwaitArmedAt(t, fake, "the first credential check", first)
			hold.Google.RefuseRefreshOf(person)
			hold.ConfirmedAgo(person, 2*identity.MembershipMaxAge)
			if _, err := hold.Membership.Confirm(t.Context(), person); !errors.Is(err, identity.ErrEndedHeld) || !hold.RecordsAHold(person) {
				t.Fatalf("refresh did not commit the hold: %v", err)
			}
			next := first
			if !sameProcess {
				for next.Before(heldAt.Add(identity.IdentityCacheTTL)) {
					next = api.DriveHeartbeats(t, rig.Served, fake, next, 1, check, 1)
				}
			}
			fake.Set(next.Add(-time.Nanosecond))
			if !client.Open() {
				t.Fatal("the socket closed before the first check that could see the hold")
			}
			api.AwaitArmedAt(t, fake, "the first credential check that can see the hold", next)
			fake.Set(next)
			if _, ended := testwait.Within(client.Ended, 9*time.Second-next.Sub(heldAt)); !ended {
				t.Fatal("the socket remained open at the nine-second hold bound")
			}
			if code, _ := client.CloseCode(t); code != gws.ClosePolicyViolation {
				t.Fatalf("the first check that could see the hold closed with %d, want 1008", code)
			}
			if elapsed := next.Sub(heldAt) + DefaultSocketCheckBound; elapsed > 9*time.Second {
				t.Fatalf("close-check bound after the hold = %s, want at most 9s", elapsed)
			}
		})
	}
}
