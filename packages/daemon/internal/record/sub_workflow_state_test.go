package record

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestSubWorkflowReadinessQueuesAReplacementInTheWritersTransaction(t *testing.T) {
	t.Parallel()
	ctx, records, st := t.Context(), NewStore(), migratedStore(t)
	parent, child := issueFixture("LEGION-610"), issueFixture("LEGION-611")
	parent.Parent = nil
	child.Tree, child.Parent = parent.Key, &parent.Key
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, parent))
		must(t, writeIssue(ctx, tx, records, child))
		version := PlanVersion{Issue: parent.Key, Generation: parent.Generation, Version: 1,
			ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
		putPlan(t, tx, version, []PlanTask{
			{Issue: parent.Key, Generation: parent.Generation, PlanVersion: 1, Task: "bound", BlockID: "bound-block",
				Owner: "architect", SkipsMerge: true, State: TaskWaiting},
			{Issue: parent.Key, Generation: parent.Generation, PlanVersion: 1, Task: "ordinary", State: TaskWaiting},
		}, nil)
		version.Issue, version.Generation = child.Key, child.Generation
		putPlan(t, tx, version, nil, nil)
		must(t, records.PutSubWorkflows(ctx, tx, parent.Key, parent.Generation, []SubWorkflow{
			{Issue: parent.Key, Generation: parent.Generation, Task: "bound", Child: child.Key, Owner: "architect"},
		}))
		must(t, records.MarkSubWorkflowStarted(ctx, tx, child.Key))
		must(t, records.QueueSubWorkflowState(ctx, tx, parent, planGivenAt))
	})
	if rows := stateRowsOf(t, st.Pool(), parent.Project); len(rows) != 0 {
		t.Fatalf("publication off: %d state rows, want none", len(rows))
	}
	records.PublishState(stateRun, nil)
	assertSnapshot := func(q stateQuerier, count int, want string) {
		t.Helper()
		rows := stateRowsOf(t, q, parent.Project)
		if len(rows) != count {
			t.Fatalf("state rows = %d, want %d", len(rows), count)
		}
		payload, err := DecodeOutboxPayload(rows[count-1])
		must(t, err)
		change, ok := payload.(StateChange)
		if !ok || change.Issue != parent.Key || len(change.Changes) != 1 {
			t.Fatalf("state row = %+v, want one change of %s", payload, parent.Key)
		}
		field := change.Changes[0]
		if field.Field != "subWorkflows" || string(field.Old) != "null" || field.Role != "" || field.Step != "" {
			t.Fatalf("readiness replacement = %+v, want subWorkflows without a prior value, role or step", field)
		}
		var gotValue, wantValue any
		must(t, json.Unmarshal(field.New, &gotValue))
		must(t, json.Unmarshal([]byte(want), &wantValue))
		if !reflect.DeepEqual(gotValue, wantValue) {
			t.Fatalf("subWorkflows = %s, want %s", field.New, want)
		}
	}
	const notReady = `{"bound":{"generation":3,"block_id":"bound-block","work_ready":false}}`
	const ready = `{"bound":{"generation":3,"block_id":"bound-block","work_ready":true}}`
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.QueueSubWorkflowState(ctx, tx, parent, planGivenAt))
		assertSnapshot(tx, 1, notReady)
	})
	inTx(t, st, func(tx pgx.Tx) {
		changed, err := records.PutSubWorkflowReport(ctx, tx, child.Key, child.Generation, 1, map[string]string{}, nil, nil)
		must(t, err)
		if !changed {
			t.Fatal("the child's first report did not take")
		}
		must(t, records.QueueSubWorkflowState(ctx, tx, parent, planGivenAt))
		assertSnapshot(tx, 2, ready)
	})
	assertSnapshot(st.Pool(), 2, ready)
	inTx(t, st, func(tx pgx.Tx) {
		rolledBack, err := tx.Begin(ctx)
		must(t, err)
		must(t, records.DeleteTasks(ctx, rolledBack, parent.Key, parent.Generation, []string{"bound"}))
		must(t, records.QueueSubWorkflowState(ctx, rolledBack, parent, planGivenAt))
		assertSnapshot(rolledBack, 3, "null")
		must(t, rolledBack.Rollback(ctx))
	})
	assertSnapshot(st.Pool(), 2, ready)
}
