//go:build testhooks

package main

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestASuccessorGetsItsPredecessorsDirectMailAndNoCopyOfARoleOfTheService(t *testing.T) {
	t.Parallel()
	const (
		second = "INFRA.second"
		writer = "ses_sides_writer"
	)
	rig := newSidesRig(t, onListener(sidesSmall), onListener())
	first := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	sender := rig.register(t, writer, "epoch-1", "INFRA")
	for _, role := range []string{sidesRole, second, sidesSmall} {
		rig.takes(t, first, sidesHolder, role)
		requireStatus(t, rig.publish(t, sender, writer, role, "for-"+role), http.StatusOK, "a send to "+role)
	}
	requireStatus(t, rig.claimRole(t, sender, "/v1/messages/send", map[string]any{
		"target_session": sidesHolder, "source_session": writer, "message": "for the predecessor itself",
	}), http.StatusOK, "a direct message")
	links, err := rig.harness.client.JS().StreamInfo("KV_" + bus.RoleSuccessionBucket)
	if err != nil {
		t.Fatal(err)
	}

	rig.serve(t, onListener(sidesSmall), onService())
	next := rig.register(t, sidesOther, "epoch-1", "INFRA")
	requireStatus(t, rig.claimRole(t, first, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": sidesRole}), http.StatusOK, "the predecessor's claim at the service")
	requireStatus(t, rig.claimRole(t, next, "/v1/roles/set", map[string]any{
		"session_id": sidesOther, "role": sidesRole, "previous_session_id": sidesHolder,
	}), http.StatusOK, "the successor's claim")
	for range 2 {
		sweepOnce(testwait.Context(t), *rig.deps.delivery)
	}

	mail := 0
	for _, item := range rig.storedFor(t, sidesOther) {
		if strings.Contains(item.PayloadSummary, "for the predecessor itself") {
			mail++
		}
	}
	if mail != 1 {
		t.Errorf("the successor has %d copies of its predecessor's direct mail, want one", mail)
	}
	for role, want := range map[string]bool{sidesRole: false, second: false, sidesSmall: true} {
		_, err := rig.harness.client.LastStoredMessage(testwait.Context(t), bus.KeptRoleSubject(role))
		if err != nil && !errors.Is(err, natsgo.ErrMsgNotFound) {
			t.Fatal(err)
		}
		if kept := err == nil; kept != want {
			t.Errorf("a copy of the message to %s lies in its kept lane: %t, want %t", role, kept, want)
		}
	}
	for _, item := range rig.storedFor(t, writer) {
		t.Errorf("the sender is told %q", item.PayloadSummary)
	}
	if after, err := rig.harness.client.JS().StreamInfo("KV_" + bus.RoleSuccessionBucket); err != nil || after.State.LastSeq <= links.State.LastSeq {
		t.Errorf("the service wrote no link between the two sessions: %v", err)
	}
	if t.Failed() {
		t.Log(fmt.Sprintf("the role service: %s", rig.serviceLogs), contracts.LegacyAgentSubject(sidesOther))
	}
}
