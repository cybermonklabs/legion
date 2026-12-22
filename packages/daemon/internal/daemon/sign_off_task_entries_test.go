package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The control is a fence that reads the largest merger entry: it drops a's
// delivery and pause mark, but keeps b's. A mark from a's former entry or
// borrowed from b must still fail. Seed the claims at the fence boundary:
// the normal scheduler serializes synthetic merge steps on one claim.
func TestSignOffMarkIsFencedByTheClaimsOwnMergeEntry(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	const generation = 2
	pool, records := isolatedOutboxPool(t), record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: key, Tree: key, Project: "LEGION", Repo: "acme/widgets",
		GitHubRepo: "acme/widgets", DefaultBranch: "main", Generation: generation, Phase: phase.Merging, Status: "retro", Rank: "U"})
	second, err := claim.AgentToken("legion", key, claim.NumberedAgentName(claim.RoleMerger, claim.FirstAgentNumber))
	if err != nil {
		t.Fatal(err)
	}
	workers := map[string]claim.Token{"a": mustClaimToken(t, key, claim.RoleMerger), "b": second}
	now := time.Now().UTC()
	entries := map[string]record.RunEntry{
		"a": {Entry: 2, Task: "Merge pull request #42.", Given: "Merge pull request #42."},
		"b": {Entry: 3, Task: "Merge pull request #43.", Given: "Merge pull request #43."},
	}
	version := record.PlanVersion{Issue: key, Generation: generation, Version: 1, ArtifactID: "plan-artifact",
		Source: record.PlanSourceOwner, GivenBy: mustClaimToken(t, key, claim.RoleArchitect), GivenAt: now}
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for _, task := range []string{"a", "b"} {
		tasks = append(tasks, record.PlanTask{Issue: key, Generation: generation, Task: task, PlanVersion: 1,
			BlockText: "Build " + task + ".", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceMerge}})
		steps = append(steps, record.PlanStep{Issue: key, Generation: generation, Task: task, Position: 1,
			Role: string(claim.RoleImplementer), Type: "implementation"})
	}
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := seedRunningPlan(ctx, tx, records, version, tasks, steps, entries, workers); err != nil {
			return err
		}
		plan, err := records.Plan(ctx, tx, key, generation)
		if err != nil {
			return err
		}
		for i, task := range plan.Tasks {
			if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: "acme/widgets",
				Number: 42 + i, Branch: task.BranchOf(key), Base: "main", HeadSHA: "head-" + task.Task,
				State: record.PullRequestOpen, Failing: []string{}}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("record both merge tasks and their pull requests: %v", err)
	}

	runtime := &workflowRuntime{pool: pool, records: records}
	outbox := &outbox{pool: pool, records: records}
	for _, tc := range []struct {
		name, task string
		mark       int64
		want       bool
	}{
		{name: "a keeps entry 2", task: "a", mark: 2, want: true},
		{name: "b keeps entry 3", task: "b", mark: 3, want: true},
		{name: "a cannot borrow b's entry 3", task: "a", mark: 3},
		{name: "a's entry 1 is stale", task: "a", mark: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := supervise.Claim{Token: workers[tc.task], Issue: key, Role: claim.RoleMerger,
				LastStartRow: 1, SignOffMarkRow: 1, SignOffMarkAt: now, SignOffMarkEntry: tc.mark}
			d := supervise.Delivery{ID: "merge-" + tc.task, Role: claim.RoleMerger, Phase: phase.Merging,
				Generation: generation, PlanTask: tc.task, Entry: entries[tc.task].Entry}
			if got, err := runtime.stepStands(t.Context(), c, d); err != nil || got != tc.want {
				t.Errorf("delivery holds = %t, %v; want %t", got, err, tc.want)
			}
			if got, err := outbox.signOffCarriedOn(t.Context(), key, generation, c); err != nil || got != tc.want {
				t.Errorf("pause start carries sign-off mark = %t, %v; want %t", got, err, tc.want)
			}
		})
	}
}
