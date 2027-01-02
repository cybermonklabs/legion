//go:build testhooks

package main

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	sidesPrivate      = "legion-priv-priv-7-reviewer"
	sidesPublic       = "legion-infra-infra-7-reviewer"
	sidesPrivateSmall = "PRIV.small"
)

func TestADispatchAtItsListenerHearsTryAgainForEachRoleThatTheListenerDoesNotServe(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		held, asked roles.Group
		why         string
		cause       roleAway
	}{
		{"listener", onListener(), onListener(), "", roleDispatchLate},
		{"service", onService(), onService(), "Dispatch asks the listener for it", roleDispatchLate},
		{"moving", onService(), movingFrom(roles.GroupService), saysThatItMove, roleMoves},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			small := onListener(sidesSmall, sidesPrivateSmall)
			rig := newSidesRig(t, small, row.held)
			owner, other := rig.register(t, sidesHolder, "epoch-1", "PRIV"), rig.register(t, sidesOther, "epoch-1", "INFRA")
			for _, role := range []string{sidesPrivate, sidesPrivateSmall} {
				rig.takes(t, owner, sidesHolder, role)
			}
			for _, role := range []string{sidesPublic, sidesSmall} {
				rig.takes(t, other, sidesOther, role)
			}
			rig.makePrivate(t, "PRIV")
			if row.asked.Side != row.held.Side {
				rig.serve(t, small, row.asked)
			}
			calls := rig.watchCalls(t)

			for role, holder := range map[string]string{sidesPrivate: sidesHolder, sidesPublic: sidesOther} {
				lookup := rig.callDispatch(t, http.MethodGet, "/v1/roles/"+role, "")
				send := rig.callDispatch(t, http.MethodPost, "/v1/messages/publish", fmt.Sprintf(
					`{"topic":%q,"source":"dispatch","message":"from Dispatch","dispatch_post":{"kind":"comment","id":"9b2f7a54-3f4e-4b58-8c57-0d6f1a2b3c4d"}}`, contracts.RoleTopicPrefix+role))
				marked := rig.callDispatch(t, http.MethodPost, "/v1/messages/send", fmt.Sprintf(`{"target_session":%q,"role":%q,"source":"dispatch","message":"from Dispatch"}`, holder, role))
				if row.asked.Side == roles.GroupListener {
					requireStatus(t, marked, http.StatusOK, "Dispatch's send to the session that holds "+role)
					for what, answer := range map[string]string{"lookup": lookup.Body.String(), "send": send.Body.String()} {
						if !strings.Contains(answer, fmt.Sprintf(`"holder":%q`, holder)) {
							t.Errorf("Dispatch's %s for %s answered %s, want the holder %s", what, role, answer, holder)
						}
					}
					continue
				}
				requireTryAgain(t, lookup, "Dispatch's lookup of "+role, listenerwire.CodeBusUnanswered, "", row.why)
				requireTryAgain(t, send, "Dispatch's send to "+role, listenerwire.CodeNotSent, notSentPrefix, row.why)
				requireTryAgain(t, marked, "Dispatch's send to the session that held "+role, listenerwire.CodeNotSent, notSentPrefix, row.why)
			}

			want := map[string][]string{sidesHolder: {sidesPrivateSmall}, sidesOther: {sidesSmall}}
			if row.held.Side == roles.GroupListener {
				want = map[string][]string{sidesHolder: {sidesPrivateSmall, sidesPrivate}, sidesOther: {sidesSmall, sidesPublic}}
			}
			for _, path := range []string{"/v1/sessions", "/v1/sessions?ids=" + sidesHolder + "," + sidesOther} {
				byRoute := map[string][]string{}
				for id, session := range listed(t, rig.callDispatch(t, http.MethodGet, path, "")) {
					byRoute[id] = slices.Sorted(slices.Values(session.Roles))
				}
				if !maps.EqualFunc(byRoute, want, slices.Equal) {
					t.Errorf("Dispatch's %s names %v, want %v", path, byRoute, want)
				}
			}
			byEndpoint := map[string][]string{}
			_, answer, err := sessionRoles(t.Context(), rig.deps, listenerwire.SessionsRolesRequest{RequestID: "row-23"})
			if err != nil {
				t.Fatal(err)
			}
			for _, session := range answer.(listenerwire.SessionsRolesAnswer).Registered {
				byEndpoint[session.SessionID] = slices.Sorted(slices.Values(session.Roles))
			}
			if !maps.EqualFunc(byEndpoint, want, slices.Equal) {
				t.Errorf("the endpoint of the sessions' roles names %v, want %v", byEndpoint, want)
			}

			rig.heardNothing(t, "a call of Dispatch", calls)
			if counted := strings.Contains(registryBody(t, rig.met), fmt.Sprintf("envoy_listener_role_try_again_total{cause=%q} 6", row.cause)); counted == (row.asked.Side == roles.GroupListener) {
				t.Errorf("the metrics count six calls of Dispatch under their own cause: %t\n%s", counted, registryBody(t, rig.met))
			}
		})
	}
}

func TestARegistrationSucceedsBesideARoleThatTheSessionMayNoLongerHoldAndTheListenerDoesNotServe(t *testing.T) {
	t.Parallel()
	for _, then := range []roles.Group{onService(), movingFrom(roles.GroupService), movingFrom(roles.GroupListener)} {
		t.Run(string(then.Side)+" from "+string(then.From), func(t *testing.T) {
			t.Parallel()
			before := onService()
			if then.From == roles.GroupListener {
				before = onListener()
			}
			rig := newSidesRig(t, onListener(sidesSmall), before)
			token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
			rig.takes(t, token, sidesHolder, sidesPrivate)
			if then.Side != before.Side {
				rig.serve(t, onListener(sidesSmall), then)
			}
			rig.makePrivate(t, "PRIV")
			at := rig.streams(t)
			refused := rig.claimRole(t, token, "/v1/interests/subscribe", map[string]any{
				"session_id": sidesHolder, "client_instance_id": "epoch-1", "self_subscribed": true, "delivery": map[string]any{"consumer": true, "epoch": "epoch-1"},
				"topics": []string{"notifications.dispatch.issue.PRIV.PRIV-2.comment.created"},
			})
			requireStatus(t, refused, http.StatusForbidden, "a registration for a topic of the private project")
			rig.register(t, sidesHolder, "epoch-1", "INFRA")
			if now := rig.streams(t); now.claims != at.claims || now.leases != at.leases {
				t.Errorf("the registration moved the claims and the leases from %+v to %+v, want neither written", at, now)
			}
		})
	}
}
