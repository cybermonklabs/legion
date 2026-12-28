package api

import (
	"log/slog"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // logtest.SetDefault captures the policy and detached route's process-wide logger.
func TestADeferredRereadLogsPolicyStaleAsAWarning(t *testing.T) {
	st := storetest.Open(t)
	secrets := memory.New(policytest.Secret("KEY", "ada@example.com", policy.TierAgent, "v"))
	current := policytest.BoundCurrent(t, secrets, st)
	policytest.Roll(t, current, secrets, st, policytest.ProfilesFile())
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	detached := &Detached{}
	s := &server{deps: Deps{Policy: current, Detached: detached}}
	s.rereadAfterAnswer(t.Context(), "KEY")
	if err := detached.Wait(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	deferred := 0
	for _, record := range capture.Records() {
		if record.Message == "broker: reread secret failed" || record.Message == policy.LoadFailedMessage {
			t.Fatalf("policy conflict became a store failure: %s", record.Message)
		}
		if record.Message == "broker: reread secret deferred until the policy catches up" {
			if record.Level != slog.LevelWarn {
				t.Fatalf("deferred reread level=%s, want WARN", record.Level)
			}
			deferred++
		}
	}
	if deferred != 1 {
		t.Fatalf("deferred reread warnings=%d, want one", deferred)
	}
}
