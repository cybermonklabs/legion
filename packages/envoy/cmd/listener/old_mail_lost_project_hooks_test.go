//go:build testhooks

package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnAgentThatLostItsProjectTakesAPublicRoleWithoutTheKnownSessions(t *testing.T) {
	t.Parallel()
	for _, told := range []bool{false, true} {
		t.Run(fmt.Sprintf("the entry holds Dispatch's no %t", told), func(t *testing.T) {
			t.Parallel()
			r := newCipherMailRig(t)
			const id, role = "ses_mail_lost_unrecorded", "mail-lost-unrecorded"
			token := r.mint(t, id, true)
			r.register(t, id, token)
			r.loseProject(t)
			if told {
				r.register(t, id, token)
				r.requireCheckedNow(t, id)
			}
			mailAuthorizationKnownStore(t, r.privateRig, knownStoreNotOpen)
			requireStatus(t, r.claimAs(t, token, id, role), http.StatusOK, "the claim of a public role while the known sessions cannot be read")
			if holder := r.holder(t, role); holder != id {
				t.Errorf("%s is held by %q, want %s", role, holder, id)
			}
		})
	}
}

func TestAnOutsiderNeitherLearnsOfNorStopsAnAgentThatLostItsProject(t *testing.T) {
	t.Parallel()
	r := newCipherMailRig(t)
	const id, role, outsider, instance, unknown = "ses_mail_lost_target", "mail-lost-target", "ses_mail_lost_caller", "authorization", "ses_mail_lost_unknown"
	register := func(sessionID, token string) {
		requireStatus(t, r.call(t, http.MethodPost, token, subscribeRoute, marshalled(t, map[string]any{
			"session_id": sessionID, "title": agentTitle(sessionID), "dir": agentFolder(sessionID), "client_instance_id": instance,
			"topics": []string{issueWild, "notifications.team.authorization"}, "delivery": map[string]any{"consumer": true, "epoch": "epoch-1"},
		})), http.StatusOK, sessionID+"'s registration")
	}
	mutations := authorizationMutations()
	targets := []string{id}
	for i := range mutations {
		targets = append(targets, fmt.Sprintf("%s_%d", id, i))
	}
	stand := startSessionStandIn(t, r.url, id, answerDone)
	tokens := map[string]string{}
	for _, target := range targets {
		tokens[target] = r.mint(t, target, true)
		register(target, tokens[target])
	}
	requireStatus(t, r.claimAs(t, tokens[id], id, role), http.StatusOK, "the agent's claim of its public role")
	r.loseProject(t)
	for _, target := range targets {
		register(target, tokens[target])
		r.requireCheckedNow(t, target)
	}
	services := r.services(t)
	for _, caller := range []agentReader{
		{"a caller with no token", outsider + "_open", services["open loopback"]},
		{"the shared key", outsider + "_shared", services["the shared bearer"]},
		r.tokenReader(t, "a token for INFRA", outsider, r.mintOutsider(t, outsider, "INFRA")),
	} {
		name := caller.name
		requireStatus(t, caller.call(http.MethodPost, subscribeRoute, consumerRegistration(caller.session, "epoch-1")), http.StatusOK, name+"'s own registration")
		tellsNothing := func(what string, answer *httptest.ResponseRecorder) {
			t.Helper()
			for _, text := range []string{id, agentTitle(id), agentFolder(id)} {
				if strings.Contains(answer.Body.String(), text) {
					t.Errorf("%s reads %q in the answer to %s: %s", name, text, what, answer.Body)
				}
			}
		}
		sent := caller.call(http.MethodPost, publishRoute, marshalled(t, map[string]any{
			"topic": contracts.RoleTopicPrefix + role, "source": "agent", "source_session": caller.session, "message": "for a public role",
		}))
		requireStatus(t, sent, http.StatusOK, name+"'s message to the agent's public role")
		tellsNothing("its message to the role", sent)
		if got := stand.receive(t, 1)[0].item.EventID; !strings.Contains(sent.Body.String(), got) {
			t.Errorf("the agent received %s after %s's message to its role, which answered %s", got, name, sent.Body)
		}
		claimed := caller.call(http.MethodPost, "/v1/roles/set", marshalled(t, map[string]any{"session_id": caller.session, "role": role, "soft": true}))
		requireStatus(t, claimed, http.StatusConflict, name+"'s soft claim of the agent's public role")
		tellsNothing("its soft claim", claimed)
	}
	for i, mutation := range mutations {
		t.Run(mutation.name, func(t *testing.T) {
			target := targets[i+1]
			before, filters := mailAuthorizationState(t, r.privateRig, target), mailAuthorizationFilters(t, r.privateRig, target)
			never := r.callShared(t, mutation.method, mutation.path(unknown), mutation.body(unknown))
			hidden := r.callShared(t, mutation.method, mutation.path(target), mutation.body(target))
			if hidden.Code != never.Code || hidden.Body.String() != never.Body.String() {
				t.Errorf("the shared key gets %d %s for the agent and %d %s for a session nobody has heard of", hidden.Code, hidden.Body, never.Code, never.Body)
			}
			if after := mailAuthorizationState(t, r.privateRig, target); !reflect.DeepEqual(after, before) {
				t.Errorf("the shared key changed the agent from %+v to %+v", before, after)
			}
			if after := mailAuthorizationFilters(t, r.privateRig, target); !slices.Equal(after, filters) {
				t.Errorf("the shared key changed the agent's consumer from %v to %v", filters, after)
			}
		})
	}
}

func TestAStopKeepsTheEntryThatAloneHoldsDispatchsNo(t *testing.T) {
	t.Parallel()
	r := newCipherMailRig(t)
	const id = "ses_mail_lost_unrecorded_stop"
	token := r.mint(t, id, true)
	r.register(t, id, token)
	r.loseProject(t)
	opened := r.deps.known
	mailAuthorizationKnownStore(t, r.privateRig, knownStoreNotOpen)
	requireStatus(t, r.claimAs(t, token, id, "mail-lost-unrecorded-stop"), http.StatusOK, "the claim of a public role while the known sessions cannot be read")
	r.requireCheckedNow(t, id)
	stop := func() *httptest.ResponseRecorder {
		return r.call(t, http.MethodDelete, token, "/v1/sessions/"+id, "")
	}
	requireStatus(t, stop(), http.StatusServiceUnavailable, "the stop while the known sessions cannot be read")
	if _, found, err := r.deps.sessions.StoredByWriter(testwait.Context(t), id); err != nil || !found {
		t.Errorf("the failed stop left an entry %t, %v, want the entry that holds Dispatch's no", found, err)
	}
	r.deps.known = opened
	r.rebuildRoutes()
	requireStatus(t, stop(), http.StatusOK, "the stop once the known sessions can be read")
	testwait.Eventually(t, id+" to be gone", func() bool {
		_, state := r.harness.sessions.Lookup(id)
		return state == session.Gone
	})
	awaitConsumerDeletes(t, r.deps.consumers, "the stopped agent's wakes")
	wakes := startFollowedWakeRig(t, r.harness, r.deps.known, r.private)
	wakes.handEvent(t, privEvent)
	wakes.handEvent(t, infraEvent, id)
}
