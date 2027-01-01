//go:build testhooks

package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (r *sidesRig) serve(t *testing.T, small, rest roles.Group) {
	t.Helper()
	before := r.deps.sides.now()
	rolestoretest.Serve(t, r.admin, small, rest)
	testwait.Eventually(t, "the listener to follow the new records of both groups", func() bool {
		now := r.deps.sides.now()
		return now.small.group.Number > before.small.group.Number && now.rest.group.Number > before.rest.group.Number &&
			now.small.group.Side == small.Side && now.rest.group.Side == rest.Side
	})
}

// serveAtOnce has the service read the records again too, which it does by itself within ten seconds.
func (r *sidesRig) serveAtOnce(t *testing.T, small, rest roles.Group) {
	t.Helper()
	r.serve(t, small, rest)
	r.stop()
	r.startService(t)
	r.deps.lists.forget()
}

func (r *sidesRig) listedRoles(t *testing.T, token, session string) []string {
	t.Helper()
	row := listed(t, r.call(t, http.MethodGet, token, "/v1/sessions?ids="+session, ""))[session]
	return slices.Sorted(slices.Values(row.Roles))
}

func TestTheListOfASessionsRolesHoldsTheRolesOfBothSides(t *testing.T) {
	t.Parallel()
	both := []string{sidesRole, sidesSmall}
	small, rest := onListener(sidesSmall), onService()
	rig := newSidesRig(t, small, rest)
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	for _, role := range both {
		requireStatus(t, rig.claimRole(t, token, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": role}), http.StatusOK, "the claim of "+role)
	}
	require := func(when string, want ...string) {
		t.Helper()
		if got := rig.listedRoles(t, token, sidesHolder); !slices.Equal(got, want) {
			t.Errorf("%s the list names %v, want %v\n%s", when, got, want, rig.serviceLogs)
		}
		rig.deps.lists.forget()
		calls := rig.watchCalls(t)
		if got := rig.heartbeat(t, token, sidesHolder, "epoch-1"); !slices.Equal(got, want) {
			t.Errorf("%s the heartbeat names %v, want %v", when, got, want)
		}
		rig.heardNothing(t, when+" the heartbeat", calls)
	}
	require("with one group on each side", both...)

	rig.serveAtOnce(t, small, movingFrom(roles.GroupService))
	require("while a group leaves the service", both...)

	rig.serveAtOnce(t, movingFrom(roles.GroupListener, sidesSmall), onService())
	require("while a group leaves the listener", both...)

	rig.serveAtOnce(t, small, rest)
	for _, change := range []struct{ small, rest roles.Group }{
		{small, movingFrom(roles.GroupService)},
		{movingFrom(roles.GroupListener, sidesSmall), rest},
	} {
		rig.serveAtOnce(t, small, rest)
		inner, listing, moved := *rig.readKeys.Load(), atomic.Bool{}, atomic.Bool{}
		changing := readKey(func(ctx context.Context, key string) (rolestore.GroupRead, error) {
			if listing.Load() && moved.CompareAndSwap(false, true) {
				rolestoretest.Serve(t, rig.admin, change.small, change.rest)
			}
			return inner(ctx, key)
		})
		rig.readKeys.Store(&changing)
		listing.Store(true)
		between := rig.call(t, http.MethodGet, token, "/v1/sessions?ids="+sidesHolder, "")
		listing.Store(false)
		if !moved.Load() {
			t.Fatal("UNKNOWN: the list read no record again, so nothing changed between its halves")
		}
		if between.Code != http.StatusOK {
			requireTryAgain(t, between, "a list whose group changes its record between the two halves", listenerwire.CodeBusUnanswered, "the role service", "changed their side")
		} else if got := slices.Sorted(slices.Values(listed(t, between)[sidesHolder].Roles)); !slices.Equal(got, both) {
			t.Errorf("where a group changes its record between the two halves the list names %v, want %v", got, both)
		}
		rig.serveAtOnce(t, change.small, change.rest)
		require("once both sides go by the new record", both...)
	}

	other := "INFRA.fresh"
	rig.serveAtOnce(t, small, rest)
	keep := func(want ...string) {
		t.Helper()
		if got := rig.listedRoles(t, token, sidesHolder); !slices.Equal(got, want) {
			t.Fatalf("the list to keep names %v, want %v", got, want)
		}
	}
	keep(both...)
	requireStatus(t, rig.claimRole(t, token, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": other}), http.StatusOK, "the claim of "+other)
	require("right after a claim that was passed on", other, sidesRole, sidesSmall)
	keep(other, sidesRole, sidesSmall)
	requireStatus(t, rig.claimRole(t, token, "/v1/interests/unsubscribe", map[string]any{
		"session_id": sidesHolder, "topics": []string{"notifications.role." + other}, "client_instance_id": "epoch-1",
	}), http.StatusOK, "the release of "+other)
	require("right after a release that was passed on", both...)

	keep(both...)
	requireStatus(t, rig.release(t, token, sidesHolder, "epoch-1", sidesSmall), http.StatusOK, "the release of "+sidesSmall)
	require("right after a release on the listener's own side", sidesRole)
	keep(sidesRole)
	rig.takes(t, token, sidesHolder, sidesSmall)
	require("right after a claim on the listener's own side", both...)
}

func TestTheListOfRolesAsksTheServiceNothingWhileTheListenerServesEveryRole(t *testing.T) {
	t.Parallel()
	rig := newSidesRig(t, onListener(sidesSmall), onListener())
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	both := []string{sidesRole, sidesSmall}
	for _, role := range both {
		rig.takes(t, token, sidesHolder, role)
	}
	calls := rig.watchCalls(t)
	if got := rig.listedRoles(t, token, sidesHolder); !slices.Equal(got, both) {
		t.Errorf("the list names %v, want %v", got, both)
	}
	rig.heardNothing(t, "the list", calls)
	rig.stopService(t)
	if got := rig.listedRoles(t, token, sidesHolder); !slices.Equal(got, both) {
		t.Errorf("with no service running the list names %v, want %v", got, both)
	}
}

func TestAListOfRolesNeverShortensWhereTheServiceDoesNotAnswer(t *testing.T) {
	t.Parallel()
	rig := newSidesRig(t, onListener(sidesSmall), onService())
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	requireStatus(t, rig.claimRole(t, token, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": sidesRole}), http.StatusOK, "the claim")
	rig.stopService(t)
	rig.deps.lists.forget()
	answer := rig.call(t, http.MethodGet, token, "/v1/sessions?ids="+sidesHolder, "")
	requireTryAgain(t, answer, "a list whose half at the service is not read", listenerwire.CodeBusUnanswered, "the role service", "did not say who holds its roles")
	rig.serve(t, onListener(sidesSmall), onListener())
	if got := rig.listedRoles(t, token, sidesHolder); len(got) != 0 {
		t.Errorf("with both groups on the listener the list names %v, want the listener's own claims alone, and those are none", got)
	}
}

func TestAListShowsNoRoleOfAProjectThatItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	const private = "PRIV.reviewer"
	rig := newSidesRig(t, onListener(sidesSmall), onService())
	owner := rig.registerAs(t, sidesHolder, sidesPerson, native.TokenMemberFull, "INFRA", "PRIV")
	reader := rig.register(t, sidesOther, "epoch-1", "INFRA")
	for _, role := range []string{sidesRole, private} {
		requireStatus(t, rig.claimRole(t, owner, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": role}), http.StatusOK, "the claim of "+role)
	}
	rig.makePrivate(t, "PRIV")
	if got := rig.listedRoles(t, owner, sidesHolder); !slices.Equal(got, []string{sidesRole, private}) {
		t.Errorf("the owner reads %v, want both roles", got)
	}
	for _, path := range []string{"/v1/sessions", "/v1/sessions?ids=" + sidesHolder} {
		answer := rig.call(t, http.MethodGet, reader, path, "")
		if got := listed(t, answer)[sidesHolder].Roles; !slices.Equal(got, []string{sidesRole}) || strings.Contains(answer.Body.String(), private) {
			t.Errorf("%s tells a reader with no right to PRIV %s, want %s as the one role of %s", path, answer.Body, sidesRole, sidesHolder)
		}
	}
	for _, act := range []struct{ name, method, path, body string }{
		{"a lookup", http.MethodGet, "/v1/roles/" + private, ""},
		{"a claim", http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, sidesOther, private)},
	} {
		if answer := rig.call(t, act.method, reader, act.path, act.body); answer.Code != http.StatusForbidden || strings.Contains(answer.Body.String(), "no holder") {
			t.Errorf("%s of a role of a private project answered %d %s, want it refused and nothing said about a holder", act.name, answer.Code, answer.Body)
		}
	}
}

func TestARefusalNamesTheRolesOfTheSameNameOnWhicheverSideTheyAreHeld(t *testing.T) {
	t.Parallel()
	rig := newSidesRig(t, onListener(sidesSmall), onListener())
	holder := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	refused := func(held string) {
		t.Helper()
		requireBareRoleRefusal(t, rig.daemonSends(t, "reviewer", map[string]any{"keep": false}), held)
	}
	const named = "; a role of this name is held as notifications.role." + sidesRole
	refused("")
	rig.takes(t, holder, sidesHolder, sidesRole)
	refused(named)
	rig.serveAtOnce(t, onListener(sidesSmall), onService())
	refused("")
	rig.takes(t, holder, sidesHolder, sidesRole)
	refused(named)
}

func TestAClaimWhoseAnswerIsLostEndsTheKeptListOfRoles(t *testing.T) {
	t.Parallel()
	rig := newSidesRig(t, onListener(sidesSmall), onService())
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	if before := rig.listedRoles(t, token, sidesHolder); len(before) != 0 {
		t.Fatalf("before the claim the list names %v, want no role", before)
	}
	deaf := &atomic.Bool{}
	conn, err := natsgo.Connect(rig.url, natsgo.SetCustomDialer(deafDialer{deaf}), natsgo.NoReconnect())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	service := rig.deps.sides.service
	hears := service.conn
	service.conn = func() *natsgo.Conn { return conn }
	rig.atCall(2, func() { deaf.Store(true) })
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- rig.claimRole(t, token, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": sidesRole})
	}()
	testwait.Eventually(t, "the service to grant the claim whose answer is lost", func() bool { return rig.lease(t, sidesRole).Holder != nil })
	rig.harness.sessionClock.Advance(listenerSendRequestBudget)
	requireLostClaim(t, testwait.Receive(t, "the claim to end with its caller's time", answered), "a claim whose answer is lost")
	service.conn = hears
	if after := rig.listedRoles(t, token, sidesHolder); !slices.Equal(after, []string{sidesRole}) {
		t.Errorf("after the claim that the service granted the list names %v, want %s", after, sidesRole)
	}
}
