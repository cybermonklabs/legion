package projection

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// Selecting only the last merging task must not hide an earlier task's actionable wait.
func TestProjectIndependentMergeWaits(t *testing.T) {
	for _, tc := range []struct {
		name           string
		lastState      record.TaskState
		lastMergeState record.MergeState
		lastWait       bool
	}{
		{"both waiting", record.TaskRunning, record.MergeStateBlocked, true},
		{"last has no wait", record.TaskRunning, record.MergeStateClean, false},
		{"last unstarted", record.TaskWaiting, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const key = "LEGION-460"
			ctx := t.Context()
			st := testpg.CloneStore(t, "legion_projection_test")
			records := record.NewStore()
			now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
			if err := store.Transact(ctx, st.Pool(), func(_ context.Context, tx pgx.Tx) error {
				issue := taskIssue(key, key, 1)
				mustTaskWrite(t, recordtest.WriteIssue(ctx, tx, records, issue))
				last := record.PlanTask{Task: "z", Merges: true, State: tc.lastState}
				if tc.lastState == record.TaskRunning {
					last.Place = stepAt(2)
				}
				putTaskPlan(t, tx, records, issue, now, []claim.Role{claim.RoleImplementer, claim.RoleReviewer},
					record.PlanTask{Task: "a", Merges: true, State: record.TaskRunning, Place: stepAt(2)}, last)
				for i, task := range []string{"a", "z"} {
					if task == "z" && tc.lastState != record.TaskRunning {
						continue
					}
					branch, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, key, 1, task))
					mustTaskWrite(t, err)
					mergeState := record.MergeStateBlocked
					if task == "z" {
						mergeState = tc.lastMergeState
					}
					head := "head-" + task
					mustTaskWrite(t, records.PutPullRequest(ctx, tx, openTaskPullRequest(key, branch, "main", 41+i, head, mergeState)))
					token := claim.Token("legion-legion-legion-460-reviewer-" + task)
					mustTaskWrite(t, records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: token,
						Decision: &record.ReviewDecision{State: "approved", Head: head}, StepTask: task, StepPlace: 2, Entry: int64(i + 1)}))
					startStepRun(t, tx, records, key, 1, task, 2, token, int64(i+1), now)
				}
				_, err := recordtest.SeedAt(ctx, tx, records, issue, phase.Reviewing)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			var state api.State
			if err := store.Transact(ctx, st.Pool(), func(_ context.Context, tx pgx.Tx) error {
				var err error
				state, err = Project(ctx, Inputs{Tx: tx, Store: records, Project: "LEGION", Now: now.Add(time.Hour)})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			view := state.Issues[key]
			if len(view.Tasks) != 2 || view.Tasks[0].ID != "a" || view.Tasks[1].ID != "z" {
				t.Fatalf("tasks = %+v, want a then z", view.Tasks)
			}
			wantA := &api.MergeWaitView{WaitsOn: "head-a", MergeState: "blocked"}
			if !reflect.DeepEqual(view.Tasks[0].MergeWait, wantA) || view.Tasks[0].PullRequest == nil || view.Tasks[0].PullRequest.Number != 41 {
				t.Errorf("task a = %+v, want wait on head-a and pull request #41", view.Tasks[0])
			}
			var wantZ *api.MergeWaitView
			if tc.lastWait {
				wantZ = &api.MergeWaitView{WaitsOn: "head-z", MergeState: "blocked"}
			}
			if !reflect.DeepEqual(view.Tasks[1].MergeWait, wantZ) {
				t.Errorf("task z wait = %+v, want %+v", view.Tasks[1].MergeWait, wantZ)
			}
			if tc.lastState == record.TaskRunning && (view.Tasks[1].PullRequest == nil || view.Tasks[1].PullRequest.Number != 42) {
				t.Errorf("task z pull request = %+v, want #42", view.Tasks[1].PullRequest)
			}
			if !reflect.DeepEqual(view.MergeWait, wantA) {
				t.Errorf("legacy issue wait = %+v, want the first actionable task wait %+v", view.MergeWait, wantA)
			}
		})
	}
}
