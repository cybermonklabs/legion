package record_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	. "github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// A held task whose step waited for a verifying (it ran and waited for its attestation when the
// settle's guard held it, and a hold keeps its step's wait) is given its attestation wait back by
// the release of the settle that finds no task verifying, as a running task is, and stays held; its
// hold's release makes it running at that wait, so the next settle rejoins it. The
// fault it catches is a record that refuses that write on a held task, so the apply of that settle
// fails. Its controls: a held task's wait for nothing or for its agent is still refused, and so is
// an attestation wait on a held task that waited for no verifying.
func TestAHeldTaskHeldForAVerifyingGetsItsAttestationWaitBack(t *testing.T) {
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
