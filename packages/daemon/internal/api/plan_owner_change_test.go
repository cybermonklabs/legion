package api

// A give whose plan in force the issue's first step comes to pass over between register_plan's read
// and the fact, through register_plan and the daemon's own workflow (newPlanWorld): the workflow
// judges the give at the fact, against the record as the fact reads it, so the owner of LEGION-209
// changing between the route's read of its plan in force and the fact makes the give the run's
// first plan.

import (
	"context"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

// The plan in force of LEGION-209 is version 1 of childDoc. Task a ends in owner acceptance but
// has no attester: the sub-architect gave it while LEGION-211 stood in the tree LEGION-208, and a
// release before the attestation check took it. The root's architect gives a version that leaves
// a as it was: version 2, or version 1 again. In the race rows, a hook that runs after the route's
// reads and before the fact's transaction (intake.TestHooks.BeforeTransaction) moves LEGION-211 to
// a tree of its own, so the version in force is only an earlier owner's when the fact applies: the
// workflow judges the give as the run's first plan and refuses it PLAN_REFUSED with the reason of
// a task no step attests, with nothing written (every table's rows, read whole right after the move
// and after the answer). The controls: with no owner change version 2 is taken; with the owner
// changed before the route's read, version 2 is refused with the same reason. The line each give
// logs is read by the daemon's TestAStoredPlanNoStepAttestsIsWarnedOfAfterARestart and the
// workflow's tests, since this harness's workflow logs nowhere.
func TestAGiveWhoseOwnerChangesBeforeTheFactIsJudgedAsAFirstPlan(t *testing.T) {
	reason := PlanReason{Task: "a", Reason: "task a has no step that attests its work: add a tester or reviewer step after its last step of the type implementation, " +
		"implementer at step 1, or a task that needs a with a tester or reviewer step and no step of the type implementation."}
	for _, tc := range []struct {
		name    string
		version int
		move    string // "race": in the hook between the read and the fact; "before": before the give; "": never
	}{
		{name: "race: a later version that leaves a as it was", version: 2, move: "race"},
		{name: "race: a give again of the version in force", version: 1, move: "race"},
		{name: "control: no owner change", version: 2},
		{name: "control: the owner changed before the route read", version: 2, move: "before"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newPlanWorld(t, true)
			if err := store.Transact(context.Background(), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				v := record.PlanVersion{Issue: "LEGION-209", Generation: 1, Version: 1, ArtifactID: childDoc, Source: record.PlanSourceOwner,
					GivenBy: w.sub.token, GivenAt: time.Date(2026, 12, 20, 3, 0, 0, 0, time.UTC)}
				task := record.PlanTask{Issue: "LEGION-209", Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Do the change.", Merges: true, State: record.TaskWaiting}
				steps := []record.PlanStep{
					{Issue: "LEGION-209", Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation},
					{Issue: "LEGION-209", Generation: 1, Task: "a", Position: 2, Role: "acceptance", Type: plan.TypeReview, AgentKey: "owner"},
				}
				return record.NewStore().PutPlan(ctx, tx, v, []record.PlanTask{task}, steps)
			}); err != nil {
				t.Fatalf("store version 1 of the plan of LEGION-209 as the sub-architect's: %v", err)
			}
			w.h.handoffs.givePlan(childDoc, 1, taskBlock("a", "implementer acceptance:owner"))
			w.h.handoffs.givePlan(childDoc, 2, taskBlock("a", "implementer acceptance:owner"))
			if tc.move == "before" {
				w.leaves(t, "LEGION-211")
			}
			var moved atomic.Bool
			var atFact map[string]string
			if tc.move == "race" {
				restore := intake.UseTestHooks(intake.TestHooks{BeforeTransaction: func(_ context.Context, _, _ string, fact intake.Fact) error {
					given, ok := fact.(intake.PlanGiven)
					if ok && given.Issue == "LEGION-209" && given.Plan.Version == tc.version && moved.CompareAndSwap(false, true) {
						w.leaves(t, "LEGION-211")
						atFact = testdb.TableRows(t, w.h.store.Pool())
					}
					return nil
				}})
				defer restore()
			}
			answer := registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, tc.version)
			versions := w.versionsOf(t, 1)
			t.Logf("OUTCOME %s: register_plan version %d = %d %s; versions %+v", tc.name, tc.version, answer.Code,
				strings.TrimSpace(answer.Body.String()), versions)
			sub := []versionRow{ownersVersion(1, w.sub)}
			switch tc.move {
			case "race":
				if !moved.Load() {
					t.Fatalf("UNKNOWN: the owner never changed between the route's read and the fact, so the race was not driven")
				}
				assertPlanRefused(t, answer, reason)
				if changed := testdb.ChangedTables(atFact, testdb.TableRows(t, w.h.store.Pool())); len(changed) != 0 {
					t.Errorf("the give changed the rows of %q after the owner changed, want nothing written", changed)
				}
				if !reflect.DeepEqual(versions, sub) {
					t.Errorf("the versions of LEGION-209 = %+v, want %+v: the sub-architect's version 1 alone", versions, sub)
				}
			case "":
				if want := []versionRow{ownersVersion(1, w.sub), ownersVersion(2, w.root)}; answer.Code != 200 || !reflect.DeepEqual(versions, want) {
					t.Errorf("control: version 2 = %d %s and versions %+v, want 200 and versions %+v", answer.Code, answer.Body, versions, want)
				}
			case "before":
				assertPlanRefused(t, answer, reason)
				if !reflect.DeepEqual(versions, sub) {
					t.Errorf("control: versions %+v, want %+v", versions, sub)
				}
			}
		})
	}
}
