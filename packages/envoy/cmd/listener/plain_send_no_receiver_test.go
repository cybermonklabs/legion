package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
)

func TestPlainSendDistinguishesUnavailableConversationReceiver(t *testing.T) {
	t.Parallel()
	rig := newKnownSessionRig(t)

	const terminal = "ses_terminal_without_mod"
	subject := contracts.LegacyAgentSubject(terminal)
	plugin := startSessionStandIn(t, rig.url, terminal, answerDone)
	rig.register(t, terminal, map[string]any{
		"title":          "a terminal without its mod",
		"capabilities":   []string{},
		"plugin":         "@sjawhar/claude-envoy",
		"plugin_version": "1.0.0",
	})
	entry := rig.entry(t, terminal)
	if entry.Delivery != session.DeliveryConsumer || len(entry.Capabilities) != 0 {
		t.Fatalf("the registration left the entry %+v, want consumer delivery and no delivery mode", entry)
	}

	plain := rig.send(t, terminal, nil)

	if strings.Contains(plain.raw, "live") {
		t.Fatalf("a plain send to a terminal with no mod answered %s: it says live, but nothing writes the message into the conversation now", plain.raw)
	}
	if plain.status != http.StatusOK || plain.State != "no_receiver" {
		t.Fatalf("a plain send to a terminal with no mod: status %d, body %s; want 200 state no_receiver", plain.status, plain.raw)
	}
	if strings.Contains(plain.raw, "recipient_state") {
		t.Fatalf("the no_receiver answer %s names a recipient_state, want none", plain.raw)
	}
	if plain.LastSeen != entry.UpdatedAt {
		t.Fatalf("the no_receiver answer's last_seen = %d, want the entry's updated_at %d: %s", plain.LastSeen, entry.UpdatedAt, plain.raw)
	}
	if probed := plugin.probed.Load(); probed != 1 {
		t.Fatalf("the plugin was probed %d times, want once", probed)
	}
	if held := rig.storedOn(t, subject); held != 1 {
		t.Fatalf("the stream holds %d messages on %s after the plain send, want 1", held, subject)
	}

	if view := recipientThrough(t, rig.mux, terminal); view != "200 no_receiver" {
		t.Errorf("the recipient %s reads %q, want the state that the send names", terminal, view)
	}

	rig.register(t, terminal, map[string]any{
		"title":          "a terminal with its mod",
		"capabilities":   []string{"aside", "btw", "steer"},
		"plugin":         "@sjawhar/claude-envoy",
		"plugin_version": "1.0.0",
	})
	control := rig.send(t, terminal, nil)

	control.requireAnswer(t, "a plain send to the same terminal with its mod", "connected", session.Live)
	if probed := plugin.probed.Load(); probed != 3 {
		t.Fatalf("the plugin was probed %d times after the control send, want once for each send and once for the look", probed)
	}
	if held := rig.storedOn(t, subject); held != 2 {
		t.Fatalf("the stream holds %d messages on %s after the control send, want 2", held, subject)
	}

	const away = "ses_terminal_without_its_relay"
	rig.register(t, away, map[string]any{"title": "a terminal whose relay is gone"})
	for target, want := range map[string]string{terminal: "200 live", away: "200 unresponsive"} {
		if view := recipientThrough(t, rig.mux, target); view != want {
			t.Errorf("the recipient %s reads %q, want %q", target, view, want)
		}
	}
	if sent := rig.send(t, away, nil); sent.RecipientState != "unresponsive" {
		t.Errorf("a send to %s is answered %s, want recipient_state unresponsive", away, sent.raw)
	}
}
