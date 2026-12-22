package projection

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// The state names inline and bound work, not ordinary tasks. The bound report is current on both
// reads; only the child's actual merge changes whether the parent reports that reference ready.
func TestTheStateShowsSubWorkflowReadinessBeforeVerification(t *testing.T) {
	t.Parallel()
	const parent, child = "LEGION-410", "LEGION-411"
	st := testpg.CloneStore(t, "legion_projection_sub_workflow")
	records := record.NewStore()
	ctx := t.Context()
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, key := range []string{parent, child} {
			issue := record.Issue{Key: key, Tree: parent, Project: "LEGION", Title: key, Generation: 1,
				Status: "in_progress", Phase: phase.Implementing, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
			mustTaskWrite(t, recordtest.WriteIssue(ctx, tx, records, issue))
		}
		version := func(key string) record.PlanVersion {
			return record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner, GivenAt: projectedAt}
		}
		mustTaskWrite(t, records.PutPlan(ctx, tx, version(parent), []record.PlanTask{
			{Issue: parent, Generation: 1, PlanVersion: 1, Task: "bound", BlockID: "bound-block", Owner: "architect", Merges: true, State: record.TaskWaiting},
			{Issue: parent, Generation: 1, PlanVersion: 1, Task: "inline", BlockID: "inline-block", Owner: "tester", State: record.TaskDone, Place: stepAt(1)},
			{Issue: parent, Generation: 1, PlanVersion: 1, Task: "ordinary", State: record.TaskWaiting, Needs: []string{"bound", "inline"}},
		}, []record.PlanStep{{Issue: parent, Generation: 1, Task: "inline", Position: 1, Role: "sub-owner", Agent: "sub-owner"}}))
		mustTaskWrite(t, records.PutPlan(ctx, tx, version(child), []record.PlanTask{
			{Issue: child, Generation: 1, PlanVersion: 1, Task: "work", BlockID: "work-block", Merges: true, State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceMerge}},
		}, []record.PlanStep{{Issue: child, Generation: 1, Task: "work", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"}}))
		mustTaskWrite(t, records.PutSubWorkflows(ctx, tx, parent, 1, []record.SubWorkflow{{Issue: parent, Generation: 1, Task: "bound", Child: child, Owner: "architect"}}))
		mustTaskWrite(t, records.MarkSubWorkflowStarted(ctx, tx, child))
		_, err := records.PutSubWorkflowReport(ctx, tx, child, 1, 1, map[string]string{"acme/widgets": "head"}, nil, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	type readiness struct {
		Generation uint64 `json:"generation"`
		BlockID    string `json:"block_id"`
		WorkReady  bool   `json:"work_ready"`
	}
	for _, merged := range []bool{false, true} {
		if merged {
			if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				return records.MoveTask(ctx, tx, storedTaskID(t, tx, records, child, 1, "work"), record.TaskPlace{Kind: record.PlaceMerge}, record.TaskDone)
			}); err != nil {
				t.Fatal(err)
			}
		}
		var state api.State
		if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			var err error
			state, err = Project(ctx, Inputs{Tx: tx, Store: records, Project: "LEGION", Now: projectedAt})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		wire, err := json.Marshal(state.Issues[parent])
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			SubWorkflows map[string]readiness `json:"subWorkflows"`
		}
		if err := json.Unmarshal(wire, &got); err != nil {
			t.Fatal(err)
		}
		want := map[string]readiness{"inline": {1, "inline-block", true}, "bound": {1, "bound-block", merged}}
		if !reflect.DeepEqual(got.SubWorkflows, want) {
			t.Errorf("child merged %t: readiness %+v, want %+v", merged, got.SubWorkflows, want)
		}
	}
}
