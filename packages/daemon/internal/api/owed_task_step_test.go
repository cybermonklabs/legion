package api

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestTheOwedAnswerAtStepReadsEachClaimsOwnTask(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	ctx, records := context.Background(), record.NewStore()
	st := testStore(t)
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: key,
			Project: testProject, Title: key, Phase: phase.Step, Generation: 1, Status: "in_progress"}); err != nil {
			return err
		}
		v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
			GivenBy: "owner", GivenAt: time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)}
		tasks := []record.PlanTask{
			{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Task a.", State: record.TaskWaiting},
			{Issue: key, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Task b.", State: record.TaskWaiting},
			{Issue: key, Generation: 1, Task: "c", PlanVersion: 1, BlockText: "Task c.", Needs: []string{"a", "b"}, State: record.TaskWaiting},
		}
		steps := []record.PlanStep{
			{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
			{Issue: key, Generation: 1, Task: "a", Position: 2, Role: "checker", Type: "testing", Agent: "checker"},
			{Issue: key, Generation: 1, Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
			{Issue: key, Generation: 1, Task: "b", Position: 2, Role: "critic", Type: "review", Agent: "critic"},
			{Issue: key, Generation: 1, Task: "c", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-3"},
		}
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		var branch string
		for _, task := range []string{"a", "b"} {
			var err error
			if branch, err = records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, key, 1, task)); err != nil {
				return err
			}
			if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, task), record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning); err != nil {
				return err
			}
			role := claim.Role("checker")
			if task == "b" {
				role = "critic"
			}
			token, err := claim.AgentToken(testProject, key, claim.Agent(role))
			if err != nil {
				return err
			}
			if _, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 1, task), record.TaskPlace{Kind: record.PlaceStep, Position: 2},
				record.RunStart{Claim: token, StartedAt: v.GivenAt, Record: func(record.StepRef) record.StepRecord {
					return record.StepRecord{Task: task, Step: 2, Kind: record.PlaceStep, Role: string(role), Agent: string(token), Generation: 1, StartedAt: &v.GivenAt}
				}}); err != nil {
				return err
			}
		}
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "acme/widgets", Number: 45,
			Branch: branch, Base: "main", HeadSHA: "head-b", Failing: []string{}}); err != nil {
			return err
		}
		if _, err := recordtest.SeedAt(ctx, tx, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: key,
			Project: testProject, Title: key, Generation: 1, Status: "in_progress"}, phase.Step); err != nil {
			return err
		}
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: "critic", StepTask: "b", StepPlace: 2,
			HandoffCommit: "head-b"})
	}); err != nil {
		t.Fatalf("seed the plan and b's pull request of %s: %v", key, err)
	}
	s := &server{pool: st.Pool(), records: records, project: testProject}
	owedOf := func(role claim.Role) (supervise.Claim, completionPosition) {
		t.Helper()
		token, err := claim.AgentToken(testProject, key, claim.Agent(role))
		if err != nil {
			t.Fatalf("the claim of %s on %s: %v", role, key, err)
		}
		position, err := s.handoffPosition(ctx, key, role, token, nil, nil, true)
		if err != nil {
			t.Fatalf("read the position of %s on %s: %v", token, key, err)
		}
		return supervise.Claim{Token: token, Role: role, ServingGeneration: 1}, position
	}
	stepOwed := OwedResponse{Owes: true, Work: "the step phase of " + key}

	critic, position := owedOf("critic")
	if position.task != "b" || position.at != (record.TaskPlace{Kind: record.PlaceStep, Position: 2}) ||
		position.pullRequest == nil || position.pullRequest.Number != 45 {
		t.Fatalf("the critic's position reads task %q at %+v with pull request %+v, want b at step 2 with #45",
			position.task, position.at, position.pullRequest)
	}
	if got := owedBy(critic, position, ""); got != (OwedResponse{}) {
		t.Errorf("b's critic owes %+v, want nothing: its completion is recorded", got)
	}

	checker, position := owedOf("checker")
	if position.task != "a" || position.at != (record.TaskPlace{Kind: record.PlaceStep, Position: 2}) || position.pullRequest != nil {
		t.Fatalf("the checker's position reads task %q at %+v with pull request %+v, want a at step 2 with no pull request",
			position.task, position.at, position.pullRequest)
	}
	if got := withoutWorkID(t, owedBy(checker, position, "")); got != stepOwed {
		t.Errorf("a's checker owes %+v, want %+v: its step is still open", got, stepOwed)
	}
}
