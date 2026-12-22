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
)

// The fact must use the owner at apply time. When the previous giver leaves the
// tree, the new owner's plan replaces the earlier owner's plan rather than
// extending it, even when it has the same version number.
func TestAGiveWhoseOwnerChangesBeforeTheFactIsJudgedAsAFirstPlan(t *testing.T) {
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
			answer := registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, tc.version)
			versions := w.versionsOf(t, 1)
			t.Logf("OUTCOME %s: register_plan version %d = %d %s; versions %+v", tc.name, tc.version, answer.Code,
				strings.TrimSpace(answer.Body.String()), versions)
			if tc.move == "race" && !moved.Load() {
				t.Fatal("the owner never changed between the route's read and the fact")
			}
			want := []versionRow{ownersVersion(tc.version, w.root)}
			if tc.move == "" {
				want = []versionRow{ownersVersion(1, w.sub), ownersVersion(tc.version, w.root)}
			}
			if answer.Code != 200 || !reflect.DeepEqual(versions, want) {
				t.Errorf("version %d = %d %s and versions %+v, want 200 and versions %+v", tc.version, answer.Code, answer.Body, versions, want)
			}
		})
	}
}
