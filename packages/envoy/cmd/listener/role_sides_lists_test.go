//go:build testhooks

package main

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testwait"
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
	}
	require("with one group on each side", both...)

	rig.serve(t, small, movingFrom(roles.GroupService))
	rig.deps.lists.forget()
	require("while a group leaves the service", both...)

	rig.serve(t, movingFrom(roles.GroupListener, sidesSmall), onService())
	rig.deps.lists.forget()
	require("while a group leaves the listener", both...)

	rig.serve(t, small, rest)
	rig.deps.lists.forget()
	inner, moved := *rig.readKeys.Load(), atomic.Bool{}
	var listing atomic.Bool
	between := readKey(func(ctx context.Context, key string) (rolestore.GroupRead, error) {
		if listing.Load() && moved.CompareAndSwap(false, true) {
			rolestoretest.Serve(t, rig.admin, small, movingFrom(roles.GroupService))
		}
		return inner(ctx, key)
	})
	rig.readKeys.Store(&between)
	listing.Store(true)
	require("where a group changes its record between the two halves", both...)
	if !moved.Load() {
		t.Fatal("UNKNOWN: the list read no record again, so nothing changed between its halves")
	}

	other := "INFRA.fresh"
	rig.serve(t, small, rest)
	require("before a claim", both...)
	requireStatus(t, rig.claimRole(t, token, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": other}), http.StatusOK, "the claim of "+other)
	require("right after a claim that was passed on", other, sidesRole, sidesSmall)
	requireStatus(t, rig.claimRole(t, token, "/v1/interests/unsubscribe", map[string]any{
		"session_id": sidesHolder, "topics": []string{"notifications.role." + other}, "client_instance_id": "epoch-1",
	}), http.StatusOK, "the release of "+other)
	require("right after a release that was passed on", both...)
}

func TestAListOfRolesNeverShortensWhereTheServiceDoesNotAnswer(t *testing.T) {
	t.Parallel()
	rig := newSidesRig(t, onListener(sidesSmall), onService())
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	requireStatus(t, rig.claimRole(t, token, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": sidesRole}), http.StatusOK, "the claim")
	rig.stopService(t)
	rig.deps.lists.forget()
	answer := rig.call(t, http.MethodGet, token, "/v1/sessions?ids="+sidesHolder, "")
	requireStatus(t, answer, http.StatusServiceUnavailable, "a list whose half at the service is not read")
	rig.serve(t, onListener(sidesSmall), onListener())
	if got := rig.listedRoles(t, token, sidesHolder); len(got) != 0 {
		t.Errorf("with both groups on the listener the list names %v, want the listener's own claims alone, and those are none", got)
	}
}

func TestAListShowsNoRoleOfAProjectThatItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	const private = "PRIV.reviewer"
	rig := newSidesRig(t, onListener(sidesSmall), onService())
	owner := rig.register(t, sidesHolder, "epoch-1", "INFRA", "PRIV")
	reader := rig.register(t, sidesOther, "epoch-1", "INFRA")
	for _, role := range []string{sidesRole, private} {
		requireStatus(t, rig.claimRole(t, owner, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": role}), http.StatusOK, "the claim of "+role)
	}
	rig.makePrivate(t, "PRIV")
	if got := rig.listedRoles(t, owner, sidesHolder); !slices.Equal(got, []string{sidesRole, private}) {
		t.Errorf("the owner reads %v, want both roles", got)
	}
	if body := rig.call(t, http.MethodGet, reader, "/v1/sessions?ids="+sidesHolder, "").Body.String(); strings.Contains(body, private) {
		t.Errorf("a reader with no right to PRIV is told %s", body)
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
