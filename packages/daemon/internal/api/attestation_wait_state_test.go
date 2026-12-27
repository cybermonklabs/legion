package api_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestTheStateNamesTheInputsThatNeedAnIndependentPassBeforeMerge(t *testing.T) {
	t.Parallel()
	const key, repo = "LEGION-403", "acme/widgets"
	const protected = "trunk"
	now := pullRequestsNow
	st := testpg.CloneStore(t, "legion_api_test")
	records := record.NewStore()
	step := record.TaskPlace{Kind: record.PlaceStep, Position: 2}
	if err := store.Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		issue := record.Issue{Key: key, Tree: key, Project: pullRequestsProject, Title: "Ship the inputs",
			Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A",
			Repo: repo, GitHubRepo: repo, DefaultBranch: protected, HandedOver: true}
		if err := records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: phase.Reviewing}); err != nil {
			return err
		}
		if err := records.MarkRunStarted(ctx, tx, key, 1, key, now, true); err != nil {
			return err
		}
		version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-403",
			Source: record.PlanSourceOwner, GivenBy: "legion-legion-legion-403-architect", GivenAt: now}
		inputs := []string{"author", "stale", "checked", "delivered"}
		var tasks []record.PlanTask
		var steps []record.PlanStep
		for _, id := range inputs {
			author, checker := claim.Agent("writer-"+id), claim.Agent("checker-"+id)
			if id == "author" {
				checker = author
			}
			tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: id, PlanVersion: 1,
				BlockText: "Implement " + id, State: record.TaskPassed, Place: step})
			steps = append(steps,
				record.PlanStep{Issue: key, Generation: 1, Task: id, Position: 1, Role: "implementer", Type: plan.TypeImplementation, Agent: author},
				record.PlanStep{Issue: key, Generation: 1, Task: id, Position: 2, Role: "tester", Type: plan.TypeTesting, Agent: checker})
		}
		tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: "ship", PlanVersion: 1, BlockText: "Ship the inputs",
			Needs: inputs, Merges: true, State: record.TaskRunning, Place: step})
		steps = append(steps,
			record.PlanStep{Issue: key, Generation: 1, Task: "ship", Position: 1, Role: "planner", Type: plan.TypePlanning, Agent: "planner-ship"},
			record.PlanStep{Issue: key, Generation: 1, Task: "ship", Position: 2, Role: "reviewer", Type: plan.TypeReview, Agent: "reviewer-ship"})
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, key, 1)
		if err != nil {
			return err
		}
		for i, id := range inputs {
			head := "head-" + id
			if err := records.SetPassedHead(ctx, tx, key, 1, id, head); err != nil {
				return err
			}
			if id == "delivered" || id == "author" {
				task, _ := stored.TaskOf(id)
				branch, err := records.AssignTaskBranch(ctx, tx, task.ID)
				if err != nil {
					return err
				}
				base := "review-chain"
				if id == "delivered" {
					base = protected
				}
				if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Generation: 1, Task: id,
					Repo: repo, Number: i + 1, Branch: branch, Base: base,
					State: record.PullRequestMerged, HeadSHA: head, MergeSHA: "merge-" + id, MergedAt: now, MergedAsOwn: true}); err != nil {
					return err
				}
			}
			if id == "delivered" {
				continue
			}
			if id == "stale" {
				head = "older-stale"
			}
			if err := records.PutAttestation(ctx, tx, record.Attestation{Issue: key, Generation: 1, Task: id, Attester: id,
				Position: 2, Entry: 1, SourceHead: head, ReadHead: head, Verdict: "pass", Report: "test-" + id}); err != nil {
				return err
			}
		}
		return records.SetStepWait(ctx, tx, key, 1, "ship", record.StepWaitAttestation, &now)
	}); err != nil {
		t.Fatalf("record the plan and its evidence: %v", err)
	}

	type missingPass struct {
		Task string `json:"task"`
		Head string `json:"head"`
	}
	type waitState struct {
		Issues map[string]struct {
			Tasks []struct {
				ID      string        `json:"id"`
				Wait    string        `json:"wait"`
				Missing []missingPass `json:"missingIndependentPasses"`
			} `json:"tasks"`
		} `json:"issues"`
	}
	handler := api.NewServer("127.0.0.1", 8437, api.Options{
		State: pullRequestsState{}, StateTransactions: st.Pool(), OperatorToken: pullRequestsOperator,
	}).Handler
	const path = "/legion/v1/state"
	version, ok := api.ContractNumber(20261227233926)
	if !ok {
		t.Fatal("the missing-independent-passes contract is not registered")
	}
	want := []missingPass{{Task: "author", Head: "head-author"}, {Task: "stale", Head: "head-stale"}}
	for _, tc := range []struct {
		name     string
		contract int
		want     []missingPass
	}{
		{name: "the named wait's contract", contract: version, want: want},
		{name: "the preceding contract", contract: version - 1},
		{name: "the newest contract after an older read", contract: api.DaemonAPIVersion(), want: want},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var state waitState
			if err := json.Unmarshal(stateServedAt(t, handler, path, tc.contract), &state); err != nil {
				t.Fatalf("decode %s: %v", path, err)
			}
			for _, task := range state.Issues[key].Tasks {
				if task.ID != "ship" {
					continue
				}
				if task.Wait != "attestation" || !slices.Equal(task.Missing, tc.want) {
					t.Errorf("ship's state wait = %q, missing independent passes = %+v, want attestation waiting for %+v", task.Wait, task.Missing, tc.want)
				}
				return
			}
			t.Fatalf("%s serves no task ship for %s", path, key)
		})
	}
}
