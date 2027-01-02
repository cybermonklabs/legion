package daemon

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestTheDaemonReadsATakenRunOfItsHiddenProject(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	issue := createScratchDispatchIssue(t, board.base, dispatch.LegionLabel)
	setDispatchStatus(t, board.base, issue, "in_progress")
	daemonOf := func(project string) *dispatch.HTTPClient {
		return dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, project, nil))
	}
	client := daemonOf("LEGION")
	if _, err := client.PutTaskPlan(ctx, issue, workflow.PlanID(issue, 1), dispatch.TaskPlanWrite{Generation: 1, Source: "default", Group: "owner",
		Tasks: []dispatch.WorkflowTask{{ID: "check", Role: "tester", Type: "testing", Needs: []string{}, Merges: new(false)}}}); err != nil {
		t.Fatalf("select the plan of %s: %v", issue, err)
	}
	slot := typedPlanSlot(t, readTypedPlan(t, client, issue), "check")
	grant, err := client.TakeTask(ctx, issue, slot.Key,
		dispatch.TaskTake{TeamRun: uuid.NewString(), RequestID: uuid.NewString(), ReadinessRevision: slot.ReadinessRevision})
	if err != nil {
		t.Fatalf("take the task of %s: %v", issue, err)
	}
	db, err := pgx.Connect(ctx, board.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	if tag, err := db.Exec(ctx, `update projects set visibility = 'private' where key = 'LEGION'`); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("hide the project: %s, error %v", tag, err)
	}
	runs, err := client.IssueStepEnds(ctx, issue)
	if err != nil || len(runs) != 1 || runs[0].ID != grant.Attempt || runs[0].Session != "" || runs[0].Agent != "" || runs[0].EndedAt != nil {
		t.Fatalf("the runs of %s = %+v, error %v; want the taken run %s alone, with no session, no agent and no end", issue, runs, err, grant.Attempt)
	}
	for _, refused := range []struct {
		name   string
		client *dispatch.HTTPClient
		issue  string
	}{
		{"another project's daemon", daemonOf("OTHER"), issue},
		{"an issue that is not there", client, "LEGION-999"},
	} {
		if runs, err := refused.client.IssueStepEnds(ctx, refused.issue); !dispatchRefusalIs(err, http.StatusNotFound, dispatch.IssueNotFound) {
			t.Errorf("%s: the runs of %s = %+v, error %v; want 404 %s", refused.name, refused.issue, runs, err, dispatch.IssueNotFound)
		}
	}
}
