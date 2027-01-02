package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestARetroAfterACloseThatNobodyReportsEndsWhenItsAgentsClaimFails(t *testing.T) {
	t.Parallel()
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
	startRetroFixtureRun(t, r, "LEGION-209")
	r.person(t, "LEGION-209", "done")
	agent := treeRoleToken(t, "LEGION-209", claim.RoleImplementer)

	r.at(72 * time.Hour)
	waited := lastOutboxID(t, r.pool)
	if row, found := runRetroOf(t, r.pool, "LEGION-209", 3); !found || !row.open() {
		t.Fatalf("the run_retros row three days after the close = %+v (found %t), want the retro still open: no bound ends it", row, found)
	}

	mark := lastOutboxID(t, r.pool)
	if mark != waited {
		t.Fatalf("the open retro wrote outbox rows up to %d past %d with nothing applied, want none", mark, waited)
	}
	r.apply("claim-failed:LEGION-209:implementer", intake.ClaimFailed{Issue: "LEGION-209", Role: claim.RoleImplementer,
		Claim: claim.Token(agent), Reason: "the pod ended", Cause: supervise.CauseDied})
	_, ends, rated := retroStepsSince(t, r.pool, "LEGION-209", mark)
	if len(ends) != 1 || resultOf(ends[0]) != string(ResultStopped) || ends[0].Agent != agent || len(rated) != 0 {
		t.Fatalf("the retro's step row at its agent's failure: ends %+v, ratings %+v; want one end, stopped, by %s, and no rating", ends, rated, agent)
	}
	if closes := stopsOf(supervisesSince(t, r.pool, "LEGION-209", mark), claim.RoleImplementer); len(closes) != 1 || closes[0].Op != "issue_close" {
		t.Fatalf("stops of the retro's agent at its failure = %+v, want its claim closed", closes)
	}
	if got := rowsSince(t, r.pool, "LEGION-209", string(record.OutboxKindIssueSuspend), mark); len(got) != 1 {
		t.Fatalf("issue_suspend rows at the failure = %d, want the one that takes the pod", len(got))
	}
	if row, found := runRetroOf(t, r.pool, "LEGION-209", 3); !found || row.ended == nil || row.outcome != record.RetroOutcomeStopped ||
		row.endedBy != record.RetroEndAgentGone {
		t.Fatalf("the run_retros row at the failure = %+v (found %t), want it ended stopped by its agent's going", row, found)
	}

	late := lastOutboxID(t, r.pool)
	if result := r.report(t, "LEGION-209", 3); result.Refusal == nil {
		t.Fatalf("a report after the agent's failure was taken, want it refused")
	}
	if _, ends, rated := retroStepsSince(t, r.pool, "LEGION-209", late); len(ends) != 0 || len(rated) != 0 {
		t.Fatalf("a refused report after the agent's failure wrote ends %+v and ratings %+v, want nothing", ends, rated)
	}
}

func TestARetroAfterCloseEndsOnItsWorkersPermanentInfrastructureFailure(t *testing.T) {
	t.Parallel()
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
	startRetroFixtureRun(t, r, "LEGION-209")
	r.person(t, "LEGION-209", "done")
	agent := treeRoleToken(t, "LEGION-209", claim.RoleImplementer)
	c := supervise.Claim{Issue: "LEGION-209", Project: "legion", Role: claim.RoleImplementer, Token: claim.Token(agent)}
	mark := lastOutboxID(t, r.pool)

	r.apply("implementer-stop-refused", permanentKubernetesClaimFailure(t, c, fault.StopWorker))
	row, found := runRetroOf(t, r.pool, "LEGION-209", 3)
	if !found || !row.open() || row.openedAt == nil {
		t.Fatalf("retro after the refused stop = %+v (found %t), want it open until the process end is proved", row, found)
	}
	if got := rowsSince(t, r.pool, "LEGION-209", string(record.OutboxKindIssueSuspend), mark); len(got) != 0 {
		t.Fatalf("issue_suspend rows after the refused stop = %d, want none", len(got))
	}

	failed := permanentKubernetesClaimFailure(t, c, fault.LaunchWorker)
	failed.FailedAt = row.openedAt.Add(time.Second)
	failed.Infrastructure.At = failed.FailedAt
	r.apply("implementer-infrastructure-failure", failed)
	if row, found := runRetroOf(t, r.pool, "LEGION-209", 3); !found || row.ended == nil ||
		row.outcome != record.RetroOutcomeStopped || row.endedBy != record.RetroEndAgentGone {
		t.Fatalf("retro after the worker's infrastructure failure = %+v (found %t), want it stopped because its agent is gone", row, found)
	}
	if got := rowsSince(t, r.pool, "LEGION-209", string(record.OutboxKindIssueSuspend), mark); len(got) != 1 {
		t.Fatalf("issue_suspend rows after the failure = %d, want one to take the pod", len(got))
	}
}

func TestARetroAfterACloseIsNotRunByTheWorkerOfARoleThatLeftTheImplementersPlace(t *testing.T) {
	t.Parallel()
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
	seedTasks(t, r.pool, "LEGION-209", 3, planTask{id: "a", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer", "tester"}, state: record.TaskWaiting})
	left := seedRunAt(t, r.pool, "LEGION-209", 3, stepPlace(2).StepPlace("a"), claim.Token(treeRoleToken(t, "LEGION-209", claim.RoleTester)),
		record.RunEntry{Entry: 1}, stepClock, false)
	if left.Role != claim.RoleTester {
		t.Fatalf("the run at place 2 under version 1 is %+v, want the tester's", left)
	}
	seedStepsPlan(t, r.pool, "LEGION-209", 3, "planner", "implementer", "tester")
	firstStep(t, r.pool, r.engine, "LEGION-209")
	issueStandsIn(t, r.pool, "LEGION-209", phase.Planning)
	mark := lastOutboxID(t, r.pool)
	r.person(t, "LEGION-209", "done")
	assertRetroOwed(t, r.pool, "LEGION-209", 3, mark)
}
