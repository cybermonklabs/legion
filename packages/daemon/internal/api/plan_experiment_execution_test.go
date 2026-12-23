package api_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func TestStateSeparatesSelectedOwnerPlanFromDefaultDraw(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := testpg.CloneStore(t, "legion_api_test")
	records := record.NewStore()
	token, err := claim.ProjectToken(pullRequestsProject)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		key        string
		draw       string
		plan       string
		generation uint64
		selected   bool
	}{
		{key: "LEGION-401", draw: "default", plan: record.PlanSourceOwner, generation: 1}, // Offered, not selected.
		{key: "LEGION-402", draw: "default", plan: record.PlanSourceDefault, generation: 1},
		{key: "LEGION-403", draw: "default", plan: record.PlanSourceOwner, generation: 0},
		{key: "LEGION-404", draw: "owner", plan: record.PlanSourceOwner, generation: 1},
		{key: "LEGION-405", draw: "default", plan: record.PlanSourceDefault, generation: 2, selected: true},
	}
	if err := store.TransactScoped(ctx, st.Pool(), "seed the plan experiment's issues", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		for _, tc := range cases {
			current := uint64(1)
			if tc.selected {
				current = 2
			}
			issue := record.Issue{Key: tc.key, Tree: tc.key, Project: pullRequestsProject, Title: tc.key,
				Phase: phase.Admitted, Generation: current, Status: "in_progress", Rank: "A", HandedOver: true, LastDispatchSeq: 1,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
			if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil {
				return err
			}
			if _, err := records.OpenTreeLifecycle(ctx, tx, token, tc.key, treelifecycle.AuthorityWorkflow); err != nil {
				return err
			}
			if _, err := records.PutAssignments(ctx, tx, tc.key, []record.Assignment{{Experiment: "planning", Unit: "issue",
				Variant: tc.draw, Mode: "random", DrawnAt: &pullRequestsNow, Plan: tc.draw}}); err != nil {
				return err
			}
			// The current default plan of LEGION-405 follows a recorded owner-plan choice.
			// The other cases only store a plan offer; no first step selected those offers.
			v := record.PlanVersion{Issue: tc.key, Generation: tc.generation, Source: tc.plan, GivenAt: pullRequestsNow}
			if tc.plan == record.PlanSourceOwner {
				v.Version, v.ArtifactID, v.GivenBy = 1, "owner-plan-"+tc.key, "owner"
			}
			tasks := []record.PlanTask{{Issue: tc.key, Generation: tc.generation,
				Task: "default", PlanVersion: v.Version, BlockText: "Implement the issue.", State: record.TaskWaiting}}
			steps := []record.PlanStep{{Issue: tc.key, Generation: tc.generation, Task: "default",
				Position: 1, Agent: "implementer", Role: "implementer", Type: "implementation"}}
			if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
				return err
			}
			if tc.selected {
				if err := records.MarkOwnerPlanSelected(ctx, tx, tc.key, 1); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("record planning assignments: %v", err)
	}

	type assignment struct {
		Plan              string `json:"plan"`
		OwnerPlanSelected *bool  `json:"ownerPlanSelected"`
	}
	type issueView struct {
		Assignments []assignment `json:"assignments"`
	}
	handler := api.NewServer("127.0.0.1", 8437, api.Options{State: pullRequestsState{}, StateTransactions: st.Pool(), OperatorToken: pullRequestsOperator}).Handler
	check := func(contract int, hasSelectionField bool) {
		t.Helper()
		var body struct {
			Issues map[string]issueView `json:"issues"`
		}
		if err := json.Unmarshal(stateServedAt(t, handler, "/legion/v1/state", contract), &body); err != nil {
			t.Fatal(err)
		}
		for _, tc := range cases {
			var one issueView
			if err := json.Unmarshal(stateServedAt(t, handler, "/legion/v1/issues/"+tc.key+"/record", contract), &one); err != nil {
				t.Fatal(err)
			}
			for _, view := range []issueView{body.Issues[tc.key], one} {
				if len(view.Assignments) != 1 || view.Assignments[0].Plan != tc.draw {
					t.Errorf("%s: view %+v changed the %q draw", tc.key, view, tc.draw)
					continue
				}
				selected := view.Assignments[0].OwnerPlanSelected
				if hasSelectionField && tc.selected {
					if selected == nil || !*selected {
						t.Errorf("%s: draw %q has ownerPlanSelected=%v, want true before any step starts", tc.key, tc.draw, selected)
					}
				} else if selected != nil {
					t.Errorf("%s: got unexpected ownerPlanSelected=%t in contract %d", tc.key, *selected, contract)
				}
			}
		}
	}
	check(api.DaemonAPIVersion(), true)
	for _, entry := range api.NumberedEntries() {
		if entry.Slug == "experiment-owner-plan-selection" {
			check(entry.Number-1, false)
			return
		}
	}
	if !t.Failed() {
		t.Fatal("the new assignment field has no daemon API contract entry")
	}
}
