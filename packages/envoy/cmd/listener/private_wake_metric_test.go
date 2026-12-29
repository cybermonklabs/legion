package main

import (
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestTheWakeCounterDoesNotDistinguishHiddenAndMissingTargets(t *testing.T) {
	t.Parallel()
	rig := newPrivateMetadataRig(t)
	rig.deps.wakesWithoutProject = newWakesWithoutProjectCounter(rig.met)
	const hidden = "ses_hidden_metric_target"
	requireStatus(t, rig.subscribe(t, rig.namedToken(hidden, "PRIV"), hidden), http.StatusOK, "the hidden target's registration")
	outsider := rig.namedToken(privIntruder, "PUBLIC")
	before := noProjectCounts(t, rig.met)
	for _, target := range []string{hidden, "ses_missing_metric_target"} {
		answer := rig.sendTo(t, outsider, target)
		requireStatus(t, answer, http.StatusNotFound, "the send to "+target)
		awaitNoWakeInFlight(t, rig.deps.wakes)
		if after := noProjectCounts(t, rig.met); !reflect.DeepEqual(after, before) {
			t.Errorf("the send to %s changed the wake counter from %v to %v; a hidden target and a missing target must not differ", target, before, after)
		}
		if target == hidden {
			requireNoWake(t, rig.deps.wakes, rig.wakes, wakeKindAgent, target)
		}
	}
	for _, row := range []struct {
		name   string
		token  string
		target string
		status int
		public bool
	}{
		{name: "a visible stopped record", token: outsider, target: rig.sessionID, status: http.StatusOK},
		{name: "a token naming every private project", token: rig.personToken(privIntruder, "PUBLIC", "PRIV"), target: "ses_missing_metric_priv_control", status: http.StatusNotFound},
		{name: "no private project", token: outsider, target: "ses_missing_metric_public_control", status: http.StatusNotFound, public: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.public {
				rig.makePublic(t, "PRIV")
			}
			before := noProjectCounts(t, rig.met)
			requireStatus(t, rig.sendTo(t, row.token, row.target), row.status, "the send to "+row.target)
			awaitWake(t, rig.wakes, wakeKindAgent, row.target)
			awaitNoWakeInFlight(t, rig.deps.wakes)
			before[[2]string{wakeKindAgent, wakeCauseUnread}]++
			if after := noProjectCounts(t, rig.met); !reflect.DeepEqual(after, before) {
				t.Errorf("the control send changed the wake counter to %v, want %v", after, before)
			}
		})
	}
	if subject := contracts.LegacyAgentSubject(hidden); storedOn(t, rig.privateRig, hidden) {
		t.Errorf("the refused hidden-target send stored a message on %s", subject)
	}
}

func TestAVisibleAgentWithoutASessionRecordStillRaisesItsWake(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	rig.makePrivate(t, "PRIV")
	rig.deps.wakesWithoutProject = newWakesWithoutProjectCounter(rig.met)
	const target = "ses_visible_agent_wake"
	withLegionAgent(t, rig.deps, legionAgentEntry(target, "INFRA-7", "architect"))
	before := noProjectCounts(t, rig.met)
	body := fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"for the visible agent","handoff":false}`, target, privIntruder)
	answer := rig.call(t, http.MethodPost, rig.namedToken(privIntruder, "INFRA"), sendRoute, body)
	requireStatus(t, answer, http.StatusNotFound, "the opted-out send to the visible agent with no session record")
	awaitWake(t, rig.wakes, wakeKindAgent, target)
	awaitNoWakeInFlight(t, rig.deps.wakes)
	if after := noProjectCounts(t, rig.met); !reflect.DeepEqual(after, before) {
		t.Errorf("the visible agent's project was lost: counter %v, want %v", after, before)
	}
}
