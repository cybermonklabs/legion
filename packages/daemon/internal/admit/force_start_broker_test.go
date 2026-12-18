package admit

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

func TestForceStartWithoutBrokerCannotCommitAStartOrDecision(t *testing.T) {
	t.Parallel()
	pool, a, d := forceRig(t, false)
	a.UseForceStart(false)
	before := issue(t, pool, forceTarget)
	fact := prepareForce(t, pool, a, d)
	if _, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "force-test", "no-broker", fact, Handlers(a.store, testProject, a.engine, a)...); err == nil {
		t.Fatal("a daemon without its broker publisher accepted Force start")
	}
	assertForceUntouched(t, pool, before)
	if forceDecision(t, pool, fact.RequestID) != nil {
		t.Fatal("a daemon without its broker publisher recorded an accepted result")
	}
}
