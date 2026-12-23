package api

// A give whose plan in force the issue's first step comes to pass over between register_plan's read
// and the fact, through register_plan and the daemon's own workflow (newPlanWorld): the workflow
// judges the give at the fact, against the record as the fact reads it, so the owner of LEGION-209
// changing between the route's read of its plan in force and the fact makes the give the run's
// first plan.

import (
	"context"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// An owner change makes the give the run's first plan, so its answer lists every task as added
// and the store holds only the current owner's version. Without the change, both versions stay
// in the store and the later give adds no tasks.
func TestAGiveWhoseOwnerChangesBeforeTheFactIsJudgedAsAFirstPlan(t *testing.T) {
	// Keep this test serial: its process-global hook matches plans by issue and version.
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
				task := record.PlanTask{Issue: "LEGION-209", Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Do the change.", State: record.TaskWaiting}
				step := record.PlanStep{Issue: "LEGION-209", Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation}
				return record.NewStore().PutPlan(ctx, tx, v, []record.PlanTask{task}, []record.PlanStep{step})
			}); err != nil {
				t.Fatalf("store version 1 of the plan of LEGION-209 as the sub-architect's: %v", err)
			}
			w.h.handoffs.givePlan(childDoc, 1, taskBlock("a", "implementer"))
			w.h.handoffs.givePlan(childDoc, 2, taskBlock("a", "implementer"))
			if tc.move == "before" {
				w.leaves(t, "LEGION-211")
			}
			var moved atomic.Bool
			if tc.move == "race" {
				restore := intake.UseTestHooks(intake.TestHooks{BeforeTransaction: func(_ context.Context, _, _ string, fact intake.Fact) error {
					given, ok := fact.(intake.PlanGiven)
					if ok && given.Issue == "LEGION-209" && given.Plan.Version == tc.version && moved.CompareAndSwap(false, true) {
						w.leaves(t, "LEGION-211")
					}
					return nil
				}})
				defer restore()
			}
			added := w.registeredAdded(t, w.root, tc.version)
			if tc.move == "race" && !moved.Load() {
				t.Fatal("the owner did not change between the route's read and the fact")
			}
			wantAdded := []string{"a"}
			wantVersions := []versionRow{ownersVersion(tc.version, w.root)}
			if tc.move == "" {
				wantAdded = nil
				wantVersions = []versionRow{ownersVersion(1, w.sub), ownersVersion(2, w.root)}
			}
			if !slices.Equal(added, wantAdded) {
				t.Errorf("plan.added = %q, want %q", added, wantAdded)
			}
			if versions := w.versionsOf(t, 1); !reflect.DeepEqual(versions, wantVersions) {
				t.Errorf("versions = %+v, want %+v", versions, wantVersions)
			}
		})
	}
}
