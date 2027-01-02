//go:build testhooks

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func newLaneRig(t *testing.T) (rig *sidesRig, controller string) {
	t.Helper()
	lane := contracts.LegionNoticeTopicPrefix + "priv" + contracts.ControllerNoticeSuffix
	controller, _ = bus.ControllerNoticeRole(lane)
	rig = newSidesRig(t, onListener(sidesSmall, controller), onService())
	rig.register(t, sidesHolder, "epoch-1", "INFRA")
	rig.makePrivate(t, "PRIV")
	rig.storesLane(t, lane)
	testwait.Eventually(t, "the listener to hold the row with the notice lane", func() bool {
		row, _ := rig.deps.registry.Cached(sidesHolder)
		return slices.Contains(row.Topics, lane)
	})
	rig.refusesReads(controller, rig.deps.sides.away(controller, roleMoves))
	return rig, controller
}

// storesLane writes the lane into the row itself: a registration keeps it out while the session does not hold its role.
func (r *sidesRig) storesLane(t *testing.T, lane string) {
	t.Helper()
	row, held := r.deps.registry.Cached(sidesHolder)
	if !held {
		t.Fatal("UNKNOWN: the listener holds no interest row of the session that it has just registered")
	}
	row.Topics = append(slices.Clone(row.Topics), lane)
	value, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := r.harness.client.JS().KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rows.Put(sidesHolder, value); err != nil {
		t.Fatal(err)
	}
}

// refusesReads refuses each read of role's claim at its leader, and lets pass who asks beforehand whether this listener
// serves the role. It cannot count what is asked: the session's relay asks the same two in between, once its row changes.
func (r *sidesRig) refusesReads(role string, err error) {
	r.deps.registry.GuardRoles(func(of string) error {
		if of == role && readUnder("bus.KeyValue.NewestFromLeader") {
			return err
		}
		return r.deps.sides.serves(of)
	}, r.deps.sides.namesHolder, storeMoves{r.deps.sides})
}

func (r *sidesRig) namesOnlyToWhoMayKnow(t *testing.T, act, path string, fields map[string]any, controller string) {
	t.Helper()
	for _, caller := range []struct {
		projects []string
		named    bool
	}{{[]string{"INFRA", "PRIV"}, true}, {[]string{"INFRA"}, false}} {
		answer := r.claimRole(t, signSidesSession(t, r.broker, r.caller.JKT(), sidesHolder, sidesPerson, "", caller.projects...), path, fields)
		requireStatus(t, answer, http.StatusServiceUnavailable, fmt.Sprintf("%s with a sign-in for %v", act, caller.projects))
		if got := strings.Contains(answer.Body.String(), controller); got != caller.named {
			t.Errorf("%s with a sign-in for %v answered %s, want the role %s named: %t", act, caller.projects, answer.Body, controller, caller.named)
		}
	}
}

func TestAClaimThatStopsAtAnotherRoleNamesItOnlyToACallerWhoMayKnowOfIt(t *testing.T) {
	t.Parallel()
	rig, controller := newLaneRig(t)
	rig.namesOnlyToWhoMayKnow(t, "the claim", "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": sidesSmall}, controller)
}

func TestARegistrationThatStopsAtAnotherRoleNamesItOnlyToACallerWhoMayKnowOfIt(t *testing.T) {
	t.Parallel()
	rig, controller := newLaneRig(t)
	rig.namesOnlyToWhoMayKnow(t, "the registration", subscribeRoute, map[string]any{
		"session_id": sidesHolder, "client_instance_id": "epoch-1", "self_subscribed": true, "topics": []string{},
		"delivery": map[string]any{"consumer": true, "epoch": "epoch-1"},
	}, controller)
}

func TestARemovalOfAllWhoseTakeoverRecordDoesNotStoreNamesTheRoleOnlyToACallerWhoMayKnowOfIt(t *testing.T) {
	t.Parallel()
	const private = "PRIV.reviewer"
	rig := newSidesRig(t, onListener(sidesSmall, private), onService())
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	rig.takes(t, token, sidesHolder, private)
	rig.makePrivate(t, "PRIV")
	setTakeoverFaults(t, *rig.deps.delivery, takeoverFaultSet{claimRecordWrite: func(string, string) error { return errors.New("the record did not store") }})
	rig.namesOnlyToWhoMayKnow(t, "the removal of all", "/v1/interests/unsubscribe", map[string]any{
		"session_id": sidesHolder, "client_instance_id": "epoch-1", "topics": []string{},
	}, private)
	if holder := rig.claimAtListener(t, private).HolderSessionID; holder != sidesHolder {
		t.Errorf("after the removals whose record did not store the role is held by %q, want %q", holder, sidesHolder)
	}
}

func TestAnUnsubscribeWhoseFilterUpdateLosesTheHubNamesNoPrivateRole(t *testing.T) {
	t.Parallel()
	lane := contracts.LegionNoticeTopicPrefix + "priv" + contracts.ControllerNoticeSuffix
	controller, _ := bus.ControllerNoticeRole(lane)
	rig := newSidesRig(t, onListener(sidesSmall, controller), onService())
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	rig.takes(t, token, sidesHolder, controller)
	rig.registersFor(t, token, sidesHolder, lane)
	rig.makePrivate(t, "PRIV")
	rig.deps.consumers.afterStoredRowRead = func() { rig.refusesReads(controller, bus.ErrReconnecting) }
	answer := rig.claimRole(t, token, "/v1/interests/unsubscribe", map[string]any{
		"session_id": sidesHolder, "client_instance_id": "epoch-1", "topics": []string{"notifications.team.left"},
	})
	requireStatus(t, answer, http.StatusServiceUnavailable, "the unsubscribe")
	if said := answer.Body.String(); strings.Contains(said, controller) || !strings.Contains(said, store.ErrUnnamedRole.Error()) {
		t.Errorf("the unsubscribe answered %s, want %q and not the role %s", said, store.ErrUnnamedRole, controller)
	}
}

func TestADeletionThatARegistrationOvertakesNamesNoPrivateRole(t *testing.T) {
	t.Parallel()
	lane := contracts.LegionNoticeTopicPrefix + "priv" + contracts.ControllerNoticeSuffix
	controller, _ := bus.ControllerNoticeRole(lane)
	rig := newSidesRig(t, onListener(sidesSmall, controller), onService())
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	rig.registersFor(t, token, sidesHolder, "notifications.team.left")
	rig.makePrivate(t, "PRIV")
	overtaken := false
	rig.deps.consumers.afterStoredRowRead = func() {
		if overtaken || !readUnder("(*sessionDelivery).refollow") {
			return
		}
		overtaken = true
		rig.storesLane(t, lane)
		rig.refusesReads(controller, bus.ErrReconnecting)
	}
	answer := rig.call(t, http.MethodDelete, token, "/v1/interests/"+sidesHolder, "")
	if !overtaken {
		t.Fatal("UNKNOWN: the deletion read no row after it had removed the session's interests")
	}
	requireStatus(t, answer, http.StatusServiceUnavailable, "the deletion")
	if said := answer.Body.String(); strings.Contains(said, controller) || !strings.Contains(said, store.ErrUnnamedRole.Error()) {
		t.Errorf("the deletion answered %s, want %q and not the role %s", said, store.ErrUnnamedRole, controller)
	}
}
