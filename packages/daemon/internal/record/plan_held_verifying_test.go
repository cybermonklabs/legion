package record_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	. "github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
)

func TestAHeldTaskHeldForAVerifyingGetsItsAttestationWaitBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	t0 := planGivenAt.Add(time.Minute)
	t1 := t0.Add(time.Minute)
	inTx(t, st, func(tx pgx.Tx) {
		heldPlanTasks(t, tx)
		must(t, NewStore().SetStepWait(ctx, tx, planIssue, 1, "c", StepWaitAttestation, &t0))
		must(t, NewStore().SetStepWait(ctx, tx, planIssue, 1, "c", StepWaitVerifying, &t0))
		must(t, recordtest.SeedHeldTask(ctx, tx, taskOf(t, tx, planIssue, 1, "c").ID, HoldEscalated))
		must(t, recordtest.SeedHeldTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, HoldEscalated))
	})
	refusedEach(t, st, []refusedWrite{
		{name: "no wait of held task c", task: "c", write: func(tx pgx.Tx) error {
			return NewStore().SetStepWait(ctx, tx, planIssue, 1, "c", StepWaitNone, nil)
		}},
		{name: "an agent wait of held task c", task: "c", write: func(tx pgx.Tx) error {
			return NewStore().SetStepWait(ctx, tx, planIssue, 1, "c", StepWaitAgent, &t1)
		}},
		{name: "an attestation wait of held task a, which waited for no verifying", task: "a", write: func(tx pgx.Tx) error {
			return NewStore().SetStepWait(ctx, tx, planIssue, 1, "a", StepWaitAttestation, &t1)
		}},
	})
	inTx(t, st, func(tx pgx.Tx) {
		must(t, NewStore().SetStepWait(ctx, tx, planIssue, 1, "c", StepWaitAttestation, &t1))
		if c := taskOf(t, tx, planIssue, 1, "c"); c.State != TaskHeld || c.StepWait != StepWaitAttestation || c.StepWaitSince == nil ||
			!c.StepWaitSince.Equal(t1) {
			t.Fatalf("held task c given back its wait = %q since %v in state %s, want its attestation since %v, still held",
				c.StepWait, c.StepWaitSince, c.State, t1)
		}
		must(t, NewStore().ReleaseTask(ctx, tx, taskOf(t, tx, planIssue, 1, "c").ID))
		if c := taskOf(t, tx, planIssue, 1, "c"); c.State != TaskRunning || c.StepWait != StepWaitAttestation {
			t.Fatalf("task c after its hold's release waits for %q in state %s, want running at its attestation wait", c.StepWait, c.State)
		}
	})
}
