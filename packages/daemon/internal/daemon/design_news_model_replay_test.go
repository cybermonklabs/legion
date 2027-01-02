package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

var newsModelSeed5Steps = []string{
	"handover", "turn-start", "reconcile", "approve-changed", "close-and-reopen", "result", "reconcile",
	"tester-provider-error", "root-task", "handover", "approve-ask-only", "turn-start", "root-task-result", "readmit",
	"approve-ask-only", "architect-starts", "approve-ask-only", "root-task", "result", "reconcile", "approve-ask-only",
	"reconcile", "approve-ask-only", "approve-ask-only", "root-task-result", "hello", "architect-starts",
	"approve-changed", "reconcile", "restart",
}

// TestTheModelsSeed5StepsKeepTheArchitectsNewsAcrossARestart replays those steps by name. After the restart the
// architect's agent takes the start it holds and its result comes, so the restart's confirmation of that start is
// checked; then the model comes to rest as the seed's test does.
func TestTheModelsSeed5StepsKeepTheArchitectsNewsAcrossARestart(t *testing.T) {
	t.Parallel()
	m := newNewsModel(t, 5)
	m.architectFaults = true
	m.direct(newsModelSeed5Steps...)
	m.direct("architect-turn-start", "root-task-result")
	if a := m.architect.machine; a != nil && a.Claim().State == supervise.StateFailed {
		m.direct("architect-retry")
	}
	m.quiesce()
	t.Logf("the %d steps of seed 5 ran and the model came to rest; ran %v", len(newsModelSeed5Steps), m.ran)
}
