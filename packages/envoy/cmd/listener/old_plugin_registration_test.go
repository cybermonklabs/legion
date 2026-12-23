package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

func oldPluginRegistration(sessionID, plugin, version string) string {
	body, err := json.Marshal(map[string]any{
		"session_id":         sessionID,
		"dir":                "/home/agent/project",
		"topics":             []string{contracts.LegacyAgentSubject(sessionID)},
		"port":               0,
		"title":              "",
		"capabilities":       []string{"aside", "btw", "steer"},
		"driving":            false,
		"self_subscribed":    true,
		"client_instance_id": "instance-" + sessionID,
		"host":               "agent-pod-0",
		"plugin":             plugin,
		"plugin_version":     version,
	})
	if err != nil {
		panic(err)
	}
	return string(body)
}

// A new session on pi-envoy 16.49.2 or 16.36.1 whose first pass could not reach NATS asks for no
// consumer at that pass and at every pass after it. It registers at its first pass all the same,
// with a consumer, and a message stored for it while its relay subject was closed reaches it once
// that subject opens. A client that reads no relay frame it did not ask for is still refused, and
// the refusal names what that build needs (dispatch://INFRA-3589, R21).
func TestANewOldPluginSessionRegistersAfterAFailedFirstPass(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"16.49.2", "16.36.1"} {
		t.Run("@sjawhar/pi-envoy "+version+" is given a consumer", func(t *testing.T) {
			rig, fake := newRelayRigOnFakeClock(t)
			sessionID := "ses_pi_envoy_" + strings.ReplaceAll(version, ".", "_")
			registration := oldPluginRegistration(sessionID, "@sjawhar/pi-envoy", version)
			requireConsumer := func(t *testing.T, answer subscribeAnswer) {
				t.Helper()
				if answer.Delivery == nil || answer.Delivery.Mode != "consumer" || answer.Delivery.Subject != bus.DeliverSubject(sessionID) {
					t.Fatalf("answer %s, want delivery mode consumer on %s", answer.raw, bus.DeliverSubject(sessionID))
				}
				if entry := rig.entry(t, sessionID); entry.Delivery != session.DeliveryConsumer {
					t.Fatalf("session entry %+v, want consumer delivery", entry)
				}
			}

			requireConsumer(t, rig.subscribe(t, registration))
			stored, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
			expireReceiptWait(t, fake)
			fake.AwaitArmedAt(t, "the relay's pause after the unanswered frame", fake.Now().Add(relayPauseFirst))

			standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
			requireConsumer(t, rig.subscribe(t, registration))

			requireFrames(t, standIn.receive(t, 1), stored)
			awaitAcked(t, rig.consumers, sessionID, seq)
			requireConsumer(t, rig.subscribe(t, registration))
			marker, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
			next := standIn.receive(t, 1)[0]
			if next.item.EventID == stored.EventID {
				next = standIn.receive(t, 1)[0]
			}
			requireFrames(t, []relayedFrame{next}, marker)
		})
	}

	for _, c := range []struct {
		name, plugin, version string
		want                  []string
	}{
		{
			name:    "@sjawhar/pi-envoy 14.0.2, the release before consumer delivery, is told to update",
			plugin:  "@sjawhar/pi-envoy",
			version: "14.0.2",
			want:    []string{"update @sjawhar/pi-envoy to 14.1.0 or later", "this registration came from @sjawhar/pi-envoy 14.0.2"},
		},
		{
			name:    "another plugin is told to send the field",
			plugin:  "@sjawhar/claude-envoy",
			version: "68de3e90c155",
			want:    []string{"update this client to a build that sends that field", "this registration came from @sjawhar/claude-envoy 68de3e90c155"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig := newSessionConsumerRig(t)
			const sessionID = "ses_no_relay_reader"

			refusal := rig.refusedSubscribe(t, oldPluginRegistration(sessionID, c.plugin, c.version))

			refusal.requireRefused(t, http.StatusConflict, "not_requested")
			for _, want := range c.want {
				if !strings.Contains(refusal.Error, want) {
					t.Fatalf("refusal %q names no %q", refusal.Error, want)
				}
			}
			if _, err := rig.consumers.Info(testwait.Context(t), sessionID); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
				t.Fatalf("consumer of %s: %v, want none", sessionID, err)
			}
			rig.requireNothingWritten(t, sessionID)
		})
	}
}
