//go:build testhooks

package routes_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/workflowstore"
)

func TestIssueTimelineIncludesDocumentVersionAtSelectionTime(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	doc := tour.IssueDocument(t, issue.Key, "plan.md", ":::plan_task{#default}\nEarlier authored task\n:::\n")
	if saved := testserver.UploadIssueDocument(t, tour.Handler, issue.Key, "plan.md", "# Unmarked plan\n"); saved.ID != doc.ID {
		t.Fatalf("the second revision belongs to %s, want %s", saved.ID, doc.ID)
	}
	plan := tour.WritePlan(t, issue, uuid.NewString(), map[string]any{"source": "default", "generation": 1,
		"tasks": []map[string]any{{"id": "default", "steps": []string{"implementer"}}}})
	apitest.SeedExec(t, tour.Database, "save the unmarked revision at the plan's selection time", `
		update artifact_versions v set created_at = n.made_at
		from workflow_nodes n where n.kind = 'plan' and n.id = $2 and v.artifact_id = $1 and v.number = 2`, doc.ID, plan.ID)
	var earlier, unmarked, selected time.Time
	if err := tour.Database.Pool.QueryRow(t.Context(), `
		select earlier.created_at, unmarked.created_at, n.made_at
		from artifact_versions earlier join artifact_versions unmarked using (artifact_id)
		join workflow_nodes n on n.kind = 'plan' and n.id = $2
		where earlier.artifact_id = $1 and earlier.number = 1 and unmarked.number = 2`, doc.ID, plan.ID).
		Scan(&earlier, &unmarked, &selected); err != nil || !earlier.Before(selected) || !unmarked.Equal(selected) {
		t.Fatalf("want revision one before selection and revision two at selection, got %s, %s, %s (%v)", earlier, unmarked, selected, err)
	}

	answer := timelineAnswer(t, tour, issue.Key, "alice")
	if len(answer.Tasks) != 1 || answer.Tasks[0].Key != "default" || !answer.Tasks[0].InPlan {
		t.Fatalf("Legion selected the unmarked revision saved at the same instant, got %+v", answer.Tasks)
	}
}

func TestIssueTimelineUsesRewrittenOwnerPlanVersionForUnmarkedTask(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	doc := tour.IssueDocument(t, issue.Key, "plan.md", ":::plan_task{#default}\nEarlier authored task\n:::\n")
	planID := uuid.NewString()
	selectVersion := func(version int) {
		t.Helper()
		written := tour.WritePlan(t, issue, planID, map[string]any{"source": "owner", "generation": 1,
			"artifact_id": doc.ID, "version": version,
			"tasks": []map[string]any{{"id": "default", "steps": []string{"implementer"}}}})
		if written.ID != planID || written.Version == nil || *written.Version != version ||
			len(written.Tasks) != 1 || written.Tasks[0].ID != "default" || written.Tasks[0].BlockID != "" {
			t.Fatalf("want the same legacy owner plan naming version %d, got %+v", version, written)
		}
	}
	selectVersion(1)
	if saved := testserver.UploadIssueDocument(t, tour.Handler, issue.Key, "plan.md", "# Unmarked plan\n"); saved.ID != doc.ID {
		t.Fatalf("the second revision belongs to %s, want %s", saved.ID, doc.ID)
	}
	before := timelineAnswer(t, tour, issue.Key, "alice")
	if len(before.Tasks) != 0 {
		t.Fatalf("revision one still binds the removed block and the task has no runs, got %+v", before.Tasks)
	}
	selectVersion(2)
	selected, err := workflowstore.NewestPlan(t.Context(), tour.Database.Pool, issue.Key)
	if err != nil || selected == nil || selected.ID != planID || selected.Document == nil || selected.Document.Version != 2 {
		t.Fatalf("Legion should select revision two without changing the plan record, got %+v (%v)", selected, err)
	}

	answer := timelineAnswer(t, tour, issue.Key, "alice")
	if len(answer.Tasks) != 1 || answer.Tasks[0].Key != "default" || !answer.Tasks[0].InPlan {
		t.Fatalf("the owner selected version two, which has no backing block for default, got %+v", answer.Tasks)
	}
}

// Not parallel: enables writing staged cross-issue needs in this test process.
func TestIssueTimelineKeepsVisibleCrossIssueNeedsInPlanOrder(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	other := apitest.CreateIssue(t, tour.Handler, map[string]string{
		"project": tour.ProjectOf(t, issue), "parent": issue.Key, "title": "A child that supplies the other task",
	}, "alice")
	testserver.CreateIssueDocument(t, tour.Handler, other.Key, "plan.md", ":::plan_task{#zeta role=\"implementer\"}\nOther issue task\n:::\n")
	tour.IssueDocument(t, issue.Key, "other.md", ":::plan_task{#omega role=\"implementer\"}\nOther document task\n:::\n")
	const plan = `:::plan_task{#work role="implementer" needs="dispatch://%s/artifact/plan-md#b-zeta %s"}
Build the widget
:::

:::plan_task{#omega role="implementer"}
Write local notes
:::

:::plan_task{#zeta role="implementer"}
Check local inventory
:::

:::plan_task{#alpha role="implementer"}
Prepare local inputs
:::
`
	local := "dispatch://" + issue.Key + "/artifact/plan-md#b-alpha"
	foreign := "dispatch://" + issue.Key + "/artifact/other-md#b-omega"
	doc := tour.IssueDocument(t, issue.Key, "plan.md", fmt.Sprintf(plan, other.Key, local))
	apitest.SeedExec(t, tour.Database, "retain a stored need to a sibling document that the current writer refuses", `
		update artifact_versions set markdown = replace(markdown, $2, $3 || ' ' || $2)
		where artifact_id = $1 and number = 1`, doc.ID, local, foreign)
	var retained bool
	if err := tour.Database.Pool.QueryRow(t.Context(), `
		select strpos(markdown, $2) > 0 from artifact_versions where artifact_id = $1 and number = 1`,
		doc.ID, foreign).Scan(&retained); err != nil || !retained {
		t.Fatalf("the stored revision must contain the other-document need: %t (%v)", retained, err)
	}
	answer := timelineAnswer(t, tour, issue.Key, "alice")
	var keys []string
	for _, task := range answer.Tasks {
		keys = append(keys, task.Key)
	}
	if !slices.Equal(keys, []string{"work", "omega", "zeta", "alpha", "zeta"}) || answer.Tasks[4].IssueKey != other.Key {
		t.Fatalf("want the four own tasks then the other issue's zeta, got %+v", answer.Tasks)
	}
	if work := timelineTaskByKey(t, answer, "work"); !slices.Equal(work.Needs, []string{other.Key + "/zeta", "alpha"}) {
		t.Errorf("work should need its own alpha and the descendant's zeta, got %v", work.Needs)
	}
}
