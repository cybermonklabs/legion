//go:build e2e

package daemon

import (
	"bytes"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestControllerDeliberateMessageStartsATurnAfterForbiddenRereadLive is Task E's (INFRA-9487) c-silence delivery
// witness for a deliberately addressed message whose Dispatch reread is refused: the fixture's Dispatch answers
// HTTP 403 to the controller's GET /api/v1/messages/{id}?session= for a body with the controller-403-proof- prefix.
// The subject must start one model turn in the same holder; the control restores the plugin's old refusal of a
// 403 reread and must leave zero transcript inputs and zero model requests. Ported from the 3e03774f kit
// (controller-reread-403-verified-model-witness.patch) to the person's direct route, /api/v2/agents/{session}/messages.
//
//nolint:paralleltest // startRig calls fixtureenv.Live, which changes the process environment.
func TestControllerDeliberateMessageStartsATurnAfterForbiddenRereadLive(t *testing.T) {
	if os.Getenv("LIVE_RIG_LISTENER") != "checkout" || os.Getenv("LEGION_E2E_RIG_DISPATCH_BINARY") == "" {
		t.Skip("build the checkout listener and Dispatch with the scoped reread refusal fixture")
	}
	r := startControllerInboundRig(t, controllerInboundScript, "REREAD", nil)
	session := r.controllerSession()
	observer := r.observe(r.controller)
	if observer.session != session {
		t.Fatalf("controller transcript belongs to %s, want the registered holder %s", observer.session, session)
	}
	direct := "/api/v2/agents/" + session + "/messages"
	baseline := "controller-reread-baseline-" + randomSuffix(t)
	r.person.request(t, http.MethodPost, direct, map[string]string{
		"body": baseline, "delivery": "steer",
	}, http.StatusCreated, nil)
	observer.await(t, controllerInboundTurnWith(baseline))
	r.awaitInboundIdle(r.controller)
	if r.standin.turnsHolding(baseline) == 0 {
		t.Fatalf("ordinary direct message entered %s's transcript but never reached the model", session)
	}
	t.Logf("ordinary direct message reached the model in controller %s before the scoped 403", session)

	marker := "controller-403-proof-" + randomSuffix(t)
	var posted struct{ ID string }
	r.person.request(t, http.MethodPost, direct, map[string]string{
		"body": marker, "delivery": "steer",
	}, http.StatusCreated, &posted)
	if posted.ID == "" {
		t.Fatal("Dispatch returned no ID for the deliberate direct message")
	}
	refusal := fmt.Sprintf("fixture refused message thread %s for %s with HTTP 403", posted.ID, session)
	r.await("Dispatch to refuse the exact controller message reread with HTTP 403", paneReady, func() bool {
		return strings.Contains(r.scratch.output.String(), refusal)
	})
	var sequences []uint64
	for _, stored := range r.storedFor(session) {
		if bytes.Contains(stored.data, []byte(marker)) && bytes.Contains(stored.data, []byte(posted.ID)) {
			sequences = append(sequences, stored.seq)
		}
	}
	if len(sequences) != 1 {
		t.Fatalf("Dispatch returned 403 for %s, but the controller inbox held %d copies of that message, want one", posted.ID, len(sequences))
	}
	t.Logf("message %s entered controller inbox %s once at sequence %d and its reread returned HTTP 403", posted.ID, session, sequences[0])
	if !testwait.Holds(time.Minute, 100*time.Millisecond, func() bool {
		return r.standin.turnsHolding(marker) > 0
	}) {
		if got := r.controllerSession(); got != session {
			t.Fatalf("controller holder changed from %s to %s before the model wait ended", session, got)
		}
		for _, input := range observer.snapshot(t) {
			if strings.Contains(input.Text, marker) {
				t.Fatalf("message %s after HTTP 403 entered %s's transcript but never reached the model", posted.ID, session)
			}
		}
		t.Fatalf("message %s after HTTP 403 produced zero transcript inputs and zero model requests in %s", posted.ID, session)
	}
	observer.await(t, controllerInboundTurnWith(marker))
	r.awaitInboundIdle(r.controller)
	if got := r.controllerSession(); got != session {
		t.Fatalf("the deliberate message started in controller %s, want the original holder %s", got, session)
	}
	copies, turns := 0, 0
	for _, input := range observer.snapshot(t) {
		if strings.Contains(input.Text, marker) {
			copies++
			turns += input.Turns
		}
	}
	if copies != 1 || turns != 1 {
		t.Fatalf("message %s after HTTP 403 reached %s as %d inputs and %d turns, want one of each", posted.ID, session, copies, turns)
	}
	t.Logf("message %s started exactly one model turn in the same controller %s after HTTP 403", posted.ID, session)
}
