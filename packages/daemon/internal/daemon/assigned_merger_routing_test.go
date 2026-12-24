package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestDequeuedPullRequestReachesOnlyItsTasksAssignedMerger(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	const key, repo = "LEGION-208", "acme/widgets"
	issue := record.Issue{Key: key, Tree: key, Project: "LEGION", Repo: repo, GitHubRepo: repo,
		DefaultBranch: "main", Title: "Two open merge runs", Generation: 1, Phase: phase.Merging,
		Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	at := time.Now().UTC()
	place := record.TaskPlace{Kind: record.PlaceMerge}
	version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
		Source: record.PlanSourceOwner, GivenBy: mustClaimToken(t, key, claim.RoleArchitect), GivenAt: at}
	tasks := []record.PlanTask{
		{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, State: record.TaskRunning, Place: place},
		{Issue: key, Generation: 1, Task: "b", PlanVersion: 1, State: record.TaskRunning, Place: place},
	}
	pulls := [2]record.PullRequest{
		{Issue: key, Repo: repo, Task: "a", Number: 42, HeadSHA: "head-a", State: record.PullRequestOpen, Base: "main"},
		{Issue: key, Repo: repo, Task: "b", Number: 43, HeadSHA: "head-b", State: record.PullRequestOpen, Base: "main"},
	}
	workers := [2]claim.Token{agentClaimToken(t, key, "merge-a"), agentClaimToken(t, key, "merge-b")}
	const entry = 7
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil {
			return err
		}
		if err := records.PutPlan(ctx, tx, version, tasks, nil); err != nil {
			return err
		}
		for i := range tasks {
			id := storedTaskID(t, tx, records, key, 1, tasks[i].Task)
			branch, err := records.AssignTaskBranch(ctx, tx, id)
			if err != nil {
				return err
			}
			pulls[i].Branch = branch
			if err := records.PutPullRequest(ctx, tx, pulls[i]); err != nil {
				return err
			}
			if _, err := records.StartRun(ctx, tx, id, place, record.RunStart{Claim: workers[i], StartedAt: at,
				Entry:           record.RunEntry{Entry: entry, Given: "Merge the pull request.", From: phase.Reviewing},
				PullRequestRead: true, PullRequest: &pulls[i],
				Record: func(record.StepRef) record.StepRecord { return record.StepRecord{Role: string(claim.RoleMerger)} },
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed two task pull requests and their merge runs: %v", err)
	}
	runner := &outbox{pool: pool, records: records, project: "legion"}
	for i, pull := range pulls {
		standing, selected, left, err := runner.mergingAt(ctx, key, func(string) string { return repo }, pull.Number, pull.HeadSHA)
		if err != nil || left != "" || selected == nil || selected.Number != pull.Number {
			t.Fatalf("pull request %d no longer stands at its recorded head: selected %+v, refusal %q, error %v", pull.Number, selected, left, err)
		}
		got, err := runner.mergerForRemoval(ctx, standing, selected)
		if err != nil || got != workers[i] {
			t.Fatalf("merger of pull request %d = %s, %v; want %s", pull.Number, got, err, workers[i])
		}
		for j, worker := range workers {
			held := &supervise.Claim{Token: worker, Role: claim.RoleMerger, ServingGeneration: 1, GivenEntry: entry, ServedEntry: entry}
			assigned, err := runner.mergerAssigned(ctx, issue, held, "", &pull)
			if err != nil || assigned != (i == j) {
				t.Fatalf("merger %s assigned to pull request %d = %t, %v; want %t", worker, pull.Number, assigned, err, i == j)
			}
		}
		for j, task := range tasks {
			pending := supervise.Delivery{ID: "outbox:1", Task: "Merge it.", Generation: 1, Phase: phase.Merging,
				Entry: entry, PlanTask: task.Task, QueuedAt: at}
			held := &supervise.Claim{Token: workers[i], Role: claim.RoleMerger, GivenEntry: entry, Pending: &pending}
			assigned, err := runner.mergerAssigned(ctx, issue, held, "", &pull)
			if err != nil || assigned != (i == j) {
				t.Fatalf("claim %s holding task %s assigned to pull request %d = %t, %v; want %t", held.Token, task.Task, pull.Number,
					assigned, err, i == j)
			}
		}
	}
	linked := &record.PullRequest{Issue: key, Repo: linkedDeploy, Number: 42, Linked: true}
	if token, err := runner.mergerForRemoval(ctx, issue, linked); token != "" || err == nil {
		t.Fatalf("unassigned linked pull request: got merger %s, %v; want neither task's merger while both can be selected", token, err)
	}
}
