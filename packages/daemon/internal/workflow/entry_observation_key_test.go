package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Two facts with no intake key (factTx, as the boot's reconcile and the outbox's settling run) each
// settle the issue under the core's unspent key settle:<issue>, and each settle moves task d from
// its merge's gate back to its implementation step 1, a core move whose writer raises the entry
// (raiseEntry). Each entry is a distinct occurrence, so each drops the merge forward d's pull
// request holds at that step. Its control, "new settle key", differs only in the second settle's
// outer key. Planted fault (cd-s7e2-revdeep-keyprobe-0feb81cd): naming a keyless fact's entry by
// the apply's outer key, which answers the second entry as a repeat (S7E2RevDeep's probe).
func TestAnEntryOfAFactWithNoIntakeKeyIsItsOwnOccurrence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		second string
	}{
		{name: "reused settle key", second: "settle:"},
		{name: "control: new settle key", second: "settle-again:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
				planTask{id: "d", steps: []string{"implementer", "acceptance:owner"}, agents: []claim.Agent{"impl-d", "owner"}, needs: []string{"a"},
					state: record.TaskRunning, place: stepPlace(2)})
			number := f.pulls["d"].Number
			atGateAsked := func(round string) {
				t.Helper()
				seedRecord(t, f.pool, func(tx pgx.Tx) error {
					records := record.NewStore()
					if err := records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, f.issue.Key, 1, "d"), stepPlace(2), record.TaskRunning); err != nil {
						return err
					}
					if err := f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "d", "head-d"); err != nil {
						return err
					}
					since := stepClock
					return f.engine.store.SetStepWait(t.Context(), tx, f.issue.Key, 1, "d", record.StepWaitAttestation, &since)
				})
				if _, err := f.pool.Exec(t.Context(), `delete from step_starts where issue = $1 and task = 'd'`, f.issue.Key); err != nil {
					t.Fatal(err)
				}
				pr := recordedPRNumbered(t, f.pool, f.issue.Key, number)
				pr.MergeForward = &record.MergeForward{Head: pr.HeadSHA, Base: "main", Role: claim.RoleImplementer, Phase: phase.Testing,
					Why: record.ConflictRulesUnread}
				seedPR(t, f.pool, pr)
				if got := recordedPRNumbered(t, f.pool, f.issue.Key, number); got.MergeForward == nil {
					t.Fatalf("%s: the seeded ask on #%d did not land: this case proves nothing", round, number)
				}
			}
			settle := func(key, round string) {
				t.Helper()
				factTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
					return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, key+f.issue.Key)
				})
				d := tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]
				if d.State != record.TaskRunning || d.Place != stepPlace(1) {
					t.Fatalf("%s: d after the settle = %+v; want it moved back to its implementation step 1 (an entry)", round, d)
				}
				if got := recordedPRNumbered(t, f.pool, f.issue.Key, number); got.MergeForward != nil {
					t.Fatalf("%s: d's entry into its implementation step left #%d's merge forward %+v; want it dropped", round, number, *got.MergeForward)
				}
			}
			atGateAsked("first")
			settle("settle:", "first")
			atGateAsked("second")
			settle(tc.second, "second")
		})
	}
}
