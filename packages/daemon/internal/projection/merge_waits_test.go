package projection

import (
	"context"
	"encoding/json"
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
		name string
		lastState record.TaskState
		lastMergeState record.MergeState
		lastWait bool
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

// A reported owner may still owe attestations or a merge. It has no declared step.
func TestReportedOwnerTaskIsNotProjectedAsDone(t *testing.T) {
	issue := record.Issue{Key: "LEGION-460", Phase: phase.Step}
	task := record.PlanTask{Task: "owner", State: record.TaskPassed, Place: record.TaskPlace{Kind: record.PlaceOwner}}
	view := taskView(&issue, &task, record.RunningStep{}, nil, nil, nil, nil, "")
	if view.State != "passed" || view.Kind != "owner" || view.Position != 0 || view.Phase != string(phase.Step) {
		t.Fatalf("reported owner = %+v, want passed at owner position 0 in step phase, not done", view)
	}
	raw, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	if _, present := wire["position"]; present {
		t.Errorf("owner wire view %s exposes a declared step position", raw)
	}
}

// The state reads a reported owner's bound sub-owner claim from its durable owner run, with no
// plan step, and keeps the issue unfinished in the step phase.
func TestProjectReportedOwnerCarriesBoundClaim(t *testing.T) {
	const key = "LEGION-462"
	ctx := t.Context()
	st := testpg.CloneStore(t, "legion_projection_test")
	records := record.NewStore()
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	claimToken := realToken(key, claim.RoleArchitect)
	if err := store.Transact(ctx, st.Pool(), func(_ context.Context, tx pgx.Tx) error {
		issue := taskIssue(key, key, 1)
		mustTaskWrite(t, recordtest.WriteIssue(ctx, tx, records, issue))
		version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "artifact-plan-" + key,
			Source: record.PlanSourceOwner, GivenBy: claimToken, GivenAt: now}
		task := record.PlanTask{Issue: key, Generation: 1, Task: "f", PlanVersion: 1, BlockText: "Own f.",
			Owner: "architect", State: record.TaskPassed, Place: record.TaskPlace{Kind: record.PlaceOwner}}
		mustTaskWrite(t, records.PutPlan(ctx, tx, version, []record.PlanTask{task}, nil))
		stored, err := records.Plan(ctx, tx, key, 1)
		mustTaskWrite(t, err)
		fTask, _ := stored.TaskOf("f")
		id := fTask.ID
		run, err := records.StartOwnerRun(ctx, tx, id, claimToken, "architect", now)
		mustTaskWrite(t, err)
		snapshot, created, err := records.BeginOwnerJoin(ctx, tx, run.ID, claimToken, "branch", record.OwnerJoinConfig{})
		mustTaskWrite(t, err)
		if !created {
			t.Fatal("owner join was not created: the premise of a reported owner")
		}
		snapshot.Head = "ownerhead"
		applied, err := records.ApplyOwnerJoin(ctx, tx, snapshot, record.OwnerJoinConfig{})
		mustTaskWrite(t, err)
		if !applied {
			t.Fatal("owner join was not applied: the premise of a reported owner")
		}
		result, err := records.FinishOwnerRun(ctx, tx, run.ID, claimToken,
			record.OwnerReport{Head: snapshot.Head, JoinAttempt: snapshot.Attempt, Verdict: "pass"}, record.OwnerJoinConfig{})
		mustTaskWrite(t, err)
		if result != record.OwnerReportApplied {
			t.Fatalf("owner report = %v, want applied: the premise of a reported owner", result)
		}
		_, err = recordtest.SeedAt(ctx, tx, records, issue, phase.Step)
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
	if len(view.Tasks) != 1 {
		t.Fatalf("tasks = %+v, want one owner task", view.Tasks)
	}
	owner := view.Tasks[0]
	if owner.State != "passed" || owner.Kind != record.PlaceOwner || owner.Phase != string(phase.Step) {
		t.Fatalf("owner = %+v, want passed owner in step phase", owner)
	}
	if owner.Position != 0 || owner.Role != "architect" || string(owner.Claim) != string(claimToken) {
		t.Fatalf("owner = %+v, want position 0, role architect and the bound claim %s", owner, claimToken)
	}
	if view.MergeWait != nil {
		t.Errorf("issue wait = %+v, want none while the owner still owes its merge", view.MergeWait)
	}
}
