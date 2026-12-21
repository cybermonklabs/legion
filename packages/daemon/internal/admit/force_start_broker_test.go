package admit

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

// A daemon without its own broker credential cannot publish a Force start decision, so it decides
// nothing: it answers the fact with a refusal it does not store, so intake acknowledges the event
// rather than retrying it for ever, and no other daemon's decision is pre-empted.
func TestForceStartWithoutBrokerCannotCommitAStartOrDecision(t *testing.T) {
	t.Parallel()
	pool, a, d := forceRig(t, false)
	a.UseForceStart(false)
	before := issue(t, pool, forceTarget)
	fact := prepareForce(t, pool, a, d)
	result, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "force-test", "no-broker", fact, Handlers(a.store, testProject, a.engine, a)...)
	if err != nil {
		t.Fatalf("a daemon without its broker publisher failed the fact, so intake would retry it: %v", err)
	}
	if result.Refusal == nil || result.Refusal.Code != "FORCE_START_UNAVAILABLE" {
		t.Fatalf("a daemon without its broker publisher answered %+v, want the refusal FORCE_START_UNAVAILABLE", result.Refusal)
	}
	assertForceUntouched(t, pool, before)
	if forceDecision(t, pool, fact.RequestID) != nil {
		t.Fatal("a daemon without its broker publisher recorded an accepted result")
	}
}
