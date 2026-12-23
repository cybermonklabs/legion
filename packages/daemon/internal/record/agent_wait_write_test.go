package record_test

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	. "github.com/sjawhar/legion/daemon/internal/record"
)

// A core-owned wait for an agent writes its await_agent effect id to plan_tasks.agent_wait_effect
// through KeepWaitedStart, and the start after the wait (SetStepWait to none) clears it. A legacy
// wait (one the workflow core does not own) keeps it 0, so the legacy hand-on treats it as before.
func TestACoreOwnedAgentWaitKeepsItsEffectIdOnTheTask(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := NewStore()
	since := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	marker := func(tx pgx.Tx) int64 {
		t.Helper()
		var effect int64
		must(t, tx.QueryRow(t.Context(), `select agent_wait_effect from plan_tasks where issue = $1 and generation = 1 and task = 'a'`, planIssue).Scan(&effect))
		return effect
	}
	inTx(t, st, func(tx pgx.Tx) {
		heldPlanTasks(t, tx)
		if got := marker(tx); got != 0 {
			t.Fatalf("a running task's marker before any wait = %d, want 0", got)
		}
		must(t, records.SetStepWait(t.Context(), tx, planIssue, 1, "a", StepWaitAgent, &since))
		must(t, records.KeepWaitedStart(t.Context(), tx, planIssue, 1, "a", WaitedStart{StepWaitFrom: "implementing", AgentWaitEffect: 7}))
		if got := marker(tx); got != 7 {
			t.Fatalf("a core-owned agent wait's marker = %d, want its await_agent effect id 7", got)
		}
		must(t, records.SetStepWait(t.Context(), tx, planIssue, 1, "a", StepWaitNone, nil))
		if got := marker(tx); got != 0 {
			t.Fatalf("the marker after the wait ended = %d, want 0", got)
		}
	})
}

// A legacy wait for an agent (one the workflow core does not own) keeps the marker 0.
func TestALegacyAgentWaitKeepsTheMarkerZero(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := NewStore()
	since := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	inTx(t, st, func(tx pgx.Tx) {
		heldPlanTasks(t, tx)
		must(t, records.SetStepWait(t.Context(), tx, planIssue, 1, "a", StepWaitAgent, &since))
		must(t, records.KeepWaitedStart(t.Context(), tx, planIssue, 1, "a", WaitedStart{StepWaitFrom: "implementing"}))
		var effect int64
		must(t, tx.QueryRow(t.Context(), `select agent_wait_effect from plan_tasks where issue = $1 and generation = 1 and task = 'a'`, planIssue).Scan(&effect))
		if effect != 0 {
			t.Fatalf("a legacy agent wait's marker = %d, want 0", effect)
		}
	})
}
