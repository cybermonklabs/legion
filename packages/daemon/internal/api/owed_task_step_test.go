package api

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

// The issue stands at step, on a plan whose tasks a, `implementer checker`, and b, `implementer
// critic`, each run at their step 2, a step of a role the deployment defines, whose agents are
// named checker and critic, and whose task c, `implementer`, needs both and so merges. b's pull
// request #45 holds the implementer's ask of the merge forward of its head, made at step and not
// landed, and a has no pull request. The owed route reads each claim's position on the copy of the
// issue for its own task (handoffPosition): the critic's claim owes nothing while the ask holds it
// and owes its step once the ask lands, and the checker's claim owes its step, since no ask of its
// task holds it.
//
// The fault it catches is a position read for another task: the critic's stored run names b,
// so only b's pull request may hold that claim's completion.
func TestTheOwedAnswerOfOneTaskAtStepReadsTheHoldOfThatTasksPullRequestAlone(t *testing.T) {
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
			Branch: branch, Base: "main", HeadSHA: "head-b", Failing: []string{},
			MergeForward: &record.MergeForward{Head: "head-b", Base: "main", Phase: phase.Step, Role: claim.RoleImplementer, Why: record.ConflictCheckNotGreen}}, record.PullRequestWritePut); err != nil {
			return err
		}
		// The issue stands at step over its plan rows (recordtest.SeedAt): a write of the issue alone
		// (recordtest.WriteIssue) moves no copy of where it stands, so it would read at admitted, with no running step.
		_, err := recordtest.SeedAt(ctx, tx, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: key,
			Project: testProject, Title: key, Generation: 1, Status: "in_progress"}, phase.Step)
		return err
	}); err != nil {
		t.Fatalf("seed the plan and b's pull request of %s: %v", key, err)
	}
	s := &server{pool: st.Pool(), records: records, project: testProject}
	// owedOf is the claim of the agent named for role, serving run 1, and the owed route's position
	// of that claim.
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
	if position.pullRequest == nil || position.pullRequest.Number != 45 {
		t.Fatalf("the critic's position reads the pull request %+v, want b's #45: the case's premise", position.pullRequest)
	}
	if got := owedBy(critic, position, ""); got != (OwedResponse{}) {
		t.Errorf("b's critic held at its step by the ask on b's #45 owes %+v, want nothing", got)
	}
	landed := *position.pullRequest.MergeForward
	landed.Landed = "head-b2"
	position.pullRequest.MergeForward = &landed
	if got := owedBy(critic, position, ""); got != stepOwed {
		t.Errorf("b's critic once the ask on b's #45 landed owes %+v, want %+v", got, stepOwed)
	}

	checker, position := owedOf("checker")
	if got := owedBy(checker, position, ""); got != stepOwed {
		t.Errorf("a's checker beside the ask on b's #45 owes %+v, want %+v: no ask of a's holds it", got, stepOwed)
	}
}
