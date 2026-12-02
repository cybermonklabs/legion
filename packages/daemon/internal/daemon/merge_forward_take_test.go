package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestTakeOfARelaunchedAskedRoleIsHeldAskedAgainAndTakenOnceAtTheLanding(t *testing.T) {
	t.Parallel()
	t.Run("a death", func(t *testing.T) { testTakeOfARelaunchedAskedRole(t, false) })
	t.Run("a provider error and retry", func(t *testing.T) { testTakeOfARelaunchedAskedRole(t, true) })
}

func testTakeOfARelaunchedAskedRole(t *testing.T, providerError bool) {
	t.Helper()
	rig, values := newTakeIssueRig(t)
	runner, issue := taskOutbox(t, rig.sup, phase.Implementing, "in_progress")
	w := &workflowRuntime{pool: runner.pool, records: runner.records, log: quietLogger()}
	w.outboxWake.Store(runner)
	e := workflow.New(runner.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, MergeForwardEnded: w.mergeForwardEnded}, quietLogger())
	w.handlers = []intake.Handler{e}
	rig.sup.deps.MergeForwardOwed = w.mergeForwardOwed
	token, m := rig.ready(claim.RoleImplementer, fake.NewConn())
	handleTaskEvent(t, m, supervise.RequestDeliver{Claim: token, Task: "Implement the plan.", ID: "outbox:7", Phase: phase.Implementing, Generation: 1})
	if a := takeValue(t, m, values); a.Outcome != supervise.TakeOutcomeAccepted {
		t.Fatalf("take before the ask = %+v, want accepted", a)
	}
	if err := store.Transact(t.Context(), runner.pool, func(ctx context.Context, tx pgx.Tx) error {
		return runner.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue.Key, State: record.PullRequestOpen,
			Repo: issue.Repo, Number: 86, Branch: "legion/" + issue.Key, Base: "main", HeadSHA: "sha-1",
			MergeForward: &record.MergeForward{Head: "sha-1", Base: "main", Role: claim.RoleImplementer, Phase: phase.Implementing,
				Why: record.ConflictRulesUnread, AskedAt: time.Now(), SentLaunch: 1}})
	}); err != nil {
		t.Fatal(err)
	}
	if providerError {
		c := m.Claim()
		handleTaskEvent(t, m, supervise.StreamTurnStart{Claim: token})
		handleTaskEvent(t, m, supervise.StreamTurnEnd{Claim: token})
		handleTaskEvent(t, m, supervise.RequestTurnOutcome{Claim: token, Generation: c.Generation, Sequence: 1, Task: c.Pending.Number,
			ProviderError: &supervise.ProviderError{Message: "overloaded_error", Status: 529}})
		handleTaskEvent(t, m, supervise.RequestStop{Claim: token, By: supervise.SuspendedByOperator})
		handleTaskEvent(t, m, supervise.RequestAskedRetry{Claim: token, By: supervise.SuspendedByOperator})
	} else {
		handleTaskEvent(t, m, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *m.Claim().Locator, Kind: runtime.Gone, At: time.Now()}})
	}
	m.Wait()
	rig.sayReady(token, m)
	launch := m.Claim().Generation
	if launch != 2 {
		t.Fatalf("relaunched claim has generation %d, want 2", launch)
	}
	for _, id := range []string{"ready", "ready-again"} {
		if res, err := intake.ApplyFact(t.Context(), runner.pool, "test", id, intake.ClaimReady{Issue: issue.Key, Role: claim.RoleImplementer, Launch: launch}, e); err != nil || res.Refusal != nil {
			t.Fatalf("apply %s: %+v, %v", id, res, err)
		}
	}
	var rows int
	if err := runner.pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = $2 and payload->>'step' = $3 and payload->>'sentLaunch' = '2'`,
		issue.Key, string(record.OutboxKindMergeForward), string(record.MergeForwardAsk)).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("asks queued for launch 2 = %d, %v; want one", rows, err)
	}
	adoptions := rig.adoptions()
	if a := takeValue(t, m, values); a.Outcome != supervise.TakeOutcomeRefused || a.Hold != supervise.HoldInTurn || rig.adoptions() != adoptions {
		t.Fatalf("take while the merge is owed = %+v, adoptions = %d; want held without adoption", a, rig.adoptions())
	}
	old := takeRequest(t, m, values)
	res, err := intake.ApplyFact(t.Context(), runner.pool, "test", "landing", intake.PullRequestSynchronized{Repo: issue.Repo,
		Number: 86, Branch: "legion/" + issue.Key, Base: "main", Before: "sha-1", HeadSHA: "sha-2", Sender: "legion-implementer[bot]"}, e)
	if err != nil || res.Refusal != nil {
		t.Fatalf("apply landing: %+v, %v", res, err)
	}
	waitForNewTaskRevision(t, values, old)
	if a := takeValue(t, m, values); a.Outcome != supervise.TakeOutcomeAccepted || rig.adoptions() != adoptions+1 {
		t.Fatalf("take after the merge = %+v, adoptions = %d; want accepted and exactly one new adoption", a, rig.adoptions())
	}
}

func TestTakeMergeForwardReSendRefusedByACloseLeavesTheLaunchLastTold(t *testing.T) {
	t.Parallel()
	asked, rowAsk := implementersAsk(), owedAsk
	asked.SentLaunch, rowAsk.SentLaunch = 1, 2
	runner, pool, publisher, machine := failedWithTheAsk(t, phase.Testing, asked, rowAsk)
	e := workflow.New(runner.records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger())
	result, err := intake.ApplyFact(t.Context(), pool, "test", "close-before-resend", intake.PullRequestClosed{
		Repo: "acme/widgets", Number: 86, HeadSHA: owedAskHead, UpdatedAt: time.Now()}, e)
	if err != nil || result.Refusal != nil {
		t.Fatalf("close the pull request: %+v, %v", result, err)
	}
	if err := relaunched(machine); err != nil {
		t.Fatal(err)
	}
	drainAt(t, runner, 0, "the re-send on the closed pull request")
	_, delivered := publisher.snapshot()
	for _, msg := range delivered {
		if msg.message == rowAsk.Message("LEGION-208", "acme/widgets") {
			t.Fatalf("closed pull request's ask was delivered: %+v", msg)
		}
	}
	if n := outboxRowsOfKind(t, pool, "LEGION-208", record.OutboxKindMergeForward); n != 0 {
		t.Fatalf("outbox still holds %d merge-forward rows, want none", n)
	}
	if launch := recordedSentLaunch(t, pool); launch != 1 {
		t.Fatalf("the last told launch is %d, want 1", launch)
	}
}
