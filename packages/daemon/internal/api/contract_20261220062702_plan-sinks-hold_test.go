package api

import (
	"maps"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// planSinksIssue is an issue held for its plan's tasks that no task needs (record.HoldPlanSinks).
const planSinksIssue = "LEGION-238"

// A caller below the plan-sinks-hold entry reads `holdReason` with a `z.enum` of the three reasons
// before it and refuses the whole body for another, so it is served the issue held for its plan's
// tasks that no task needs with no `holdReason`, the stand-in of a hold of no reason, and its
// `heldFrom` kept; an escalated hold beside it is served as it stands. A caller at the entry is
// served `plan-sinks`. The record route serves the issue as the state does, and the state the source
// answered keeps the reason for the next caller.
func TestACallerBelowThePlanSinksEntryIsServedThatHoldWithNoReason(t *testing.T) {
	t.Parallel()
	const remote = "192.0.2.1:41000"
	entry := entryNumber(planSinksHoldContract)
	state := populatedState(t)
	issues := maps.Clone(state.Issues)
	issues[planSinksIssue] = heldFor(planSinksIssue, phase.Implementing, record.HoldPlanSinks)
	issues[escalatedIssue] = heldFor(escalatedIssue, phase.Implementing, record.HoldEscalated)
	state.Issues = issues
	handler := stateServer(t, state, podClaims(DaemonAPIVersion()))
	newer := map[string][2]string{planSinksIssue: {"plan-sinks", "implementing"}, escalatedIssue: {"escalated", "implementing"}}
	older := map[string][2]string{planSinksIssue: {"", "implementing"}, escalatedIssue: {"escalated", "implementing"}}
	for _, tc := range []struct {
		contract int
		want     map[string][2]string
	}{{entry, newer}, {entry - 1, older}} {
		served := holdsServed(t, stateStating(t, handler, remote, tc.contract))
		for key, hold := range tc.want {
			if served[key] != hold {
				t.Errorf("a caller at %d is served %s held %q, want %q", tc.contract, key, served[key], hold)
			}
			if got := recordHoldServed(t, handler, key, tc.contract); got != hold {
				t.Errorf("the record of %s is served to a caller at %d held %q, want %q", key, tc.contract, got, hold)
			}
		}
	}
	if got := state.Issues[planSinksIssue].HoldReason; got != string(record.HoldPlanSinks) {
		t.Errorf("the state the source answered holds %s's reason as %q after the narrowing, want it kept", planSinksIssue, got)
	}
}

// What a worker refused PLAN_SINKS_HELD is told to do is one text in two languages, as for
// HANDOFF_RUN_SUPERSEDED: the workflow core's adapter ends every such refusal with
// record.PlanSinksHeldInstruction, and the legion tool's description (PLAN_SINKS_HELD_INSTRUCTION in
// `packages/pi-shared/src/legion-phase-ops.ts`) carries it after the code. This golden is where the
// two meet; `packages/pi-shared/src/legion-phase-ops.test.ts` holds the description to the file.
func TestPlanSinksHeldInstructionGolden(t *testing.T) {
	t.Parallel()
	golden(t, "plan-sinks-held.json", map[string]string{"code": record.PlanSinksHeldCode, "instruction": record.PlanSinksHeldInstruction})
}
