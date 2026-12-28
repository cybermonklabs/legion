package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

func settleOnce(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		return engine.coreEvents.Settle(ctx, tx, key, "settle:"+key)
	})
}

type firstJoin struct {
	f      *attestationFixture
	key    string
	apply  func(id string, fact intake.Fact) intake.Result
	a1     string
	pullX  record.PullRequest
	before record.PlanTask
}

func newFirstJoin(t *testing.T, joined string) firstJoin {
	t.Helper()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "x", steps: []string{"reviewer", "acceptance:owner"}, agents: []claim.Agent{"rev-x", "owner"}, needs: []string{"a"}, state: record.TaskWaiting})
	j := firstJoin{f: f, key: f.issue.Key, apply: applyFactsRaw(t, f.pool, f.engine)}
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, j.key, 1, "x"), stepPlace(1), record.TaskRunning); err != nil {
			return err
		}
		if err := records.SetJoinedHeads(ctx, tx, j.key, 1, "x", joined, nil); err != nil {
			return err
		}
		if _, err := recordtest.SeedLegacyJoinWait(ctx, tx, j.key, 1, "x", stepClock); err != nil {
			return err
		}
		return records.KeepWaitedStart(ctx, tx, j.key, 1, "x", record.WaitedStart{StepWaitFrom: phase.Implementing, StartFirst: true})
	})
	standAsRows(t, f.pool, j.key)
	j.a1 = tasksOf(t, f.pool, f.engine, j.key)["a"].PassedHead
	j.pullX = f.pulls["x"]
	j.pullX.HeadSHA = j.a1
	seedPR(t, f.pool, j.pullX)
	j.before = tasksOf(t, f.pool, f.engine, j.key)["x"]
	run := taskRoleRun(t, f.pool, f.engine, j.key, "x", claim.RoleReviewer)
	t.Logf("before the review: issue in %s; A's passed head %q; X = state %s, place %+v, wait %q, join attempt %d, joined head %q; X's reviewer's run entry %d; X's pull request #%d at %s; X's task_branch rows' attempts %v",
		issueAt(t, f.pool, j.key), j.a1, j.before.State, j.before.Place, j.before.StepWait, j.before.JoinAttempt, j.before.JoinedHead, run.Entry.Entry,
		j.pullX.Number, j.pullX.HeadSHA, joinRowAttempts(t, f.pool, j.key, "x"))
	if j.a1 == "" || j.before.State != record.TaskRunning || j.before.Place != stepPlace(1) || j.before.StepWait != record.StepWaitJoin ||
		j.before.JoinAttempt != 1 || j.before.JoinedHead != joined || run.Entry.Entry != 0 {
		t.Fatalf("setup: X before the review = state %s, place %+v, wait %q, attempt %d, joined head %q, reviewer's entry %d; want it at its first join with joined head %q, no run of its reviewer",
			j.before.State, j.before.Place, j.before.StepWait, j.before.JoinAttempt, j.before.JoinedHead, run.Entry.Entry, joined)
	}
	if issueAt(t, f.pool, j.key) != phase.Reviewing {
		t.Fatalf("setup: the issue stands in %s, want reviewing, where X stands", issueAt(t, f.pool, j.key))
	}
	return j
}

func (j firstJoin) requestChanges(t *testing.T, app bool) map[string]record.PlanTask {
	t.Helper()
	review := intake.PullRequestReview{Repo: j.pullX.Repo, Number: j.pullX.Number, ID: 1, SubmittedAt: stepClock.Add(time.Hour),
		State: "changes_requested", CommitID: j.a1, HeadSHA: j.a1, Author: "maintainer", AuthorCanWrite: true, Body: "A fails."}
	if app {
		review.Author, review.AuthorCanWrite = testReviewApp, false
	}
	result, err := factAnswered(t, j.f.pool, j.f.engine, "review-x", review)
	after := tasksOf(t, j.f.pool, j.f.engine, j.key)
	var evidence []record.Attestation
	seedRecord(t, j.f.pool, func(tx pgx.Tx) (err error) {
		evidence, err = record.NewStore().Attestations(t.Context(), tx, j.key, 1)
		return err
	})
	row := reviewerRowOf(t, j.f.pool, j.key, "x")
	x := after["x"]
	t.Logf("the review: error %v; refusal %+v; A = state %s, pass %d; X = state %s, place %+v, wait %q, join attempt %d, joined head %q; X's task_branch rows' attempts %v; X's reviewer's row: completed %t, decision %s; evidence %+v",
		err, result.Refusal, after["a"].State, after["a"].Counts.Pass, x.State, x.Place, x.StepWait, x.JoinAttempt, x.JoinedHead,
		joinRowAttempts(t, j.f.pool, j.key, "x"), row.Completed(), joinWaitDecision(row), evidence)
	if err != nil {
		t.Fatalf("the request for changes: %v", err)
	}
	if result.Refusal != nil {
		t.Fatalf("the request for changes was refused: %+v", result.Refusal)
	}
	failed, ok := evidenceOf(evidence, "a", "x", 1)
	if app {
		if row.Decision != nil || ok {
			t.Fatalf("the unrecorded App review changed the round or attestation: row %+v, evidence %+v", row, evidence)
		}
	} else if !ok || failed.Entry != 0 || failed.Attempt != j.before.JoinAttempt ||
		failed.SourceHead != j.a1 || failed.ReadHead != j.pullX.HeadSHA || failed.Verdict != "fail" {
		t.Fatalf("the maintainer's rejection did not record failed input A for X's waiting attempt: evidence %+v", evidence)
	}
	return after
}

func (j firstJoin) passAAgain(t *testing.T) map[string]record.PlanTask {
	t.Helper()
	deliverStart(t, j.f.pool, j.key, "a", claim.RoleImplementer)
	again := completedBy(t, j.key, claim.RoleImplementer, "impl-a", "a", "")
	again.Commit, again.HandoffRecord = j.a1, "a-again"
	again.Entry = taskRoleRun(t, j.f.pool, j.f.engine, j.key, "a", claim.RoleImplementer).Entry.Entry
	mustTake(t, "A's implementation again at "+j.a1, j.apply("a-again", again))
	later := tasksOf(t, j.f.pool, j.f.engine, j.key)
	attempts := joinRowAttempts(t, j.f.pool, j.key, "x")
	row := reviewerRowOf(t, j.f.pool, j.key, "x")
	x := later["x"]
	t.Logf("after A passed again: A = state %s, passed head %q; X = state %s, place %+v, wait %q, join attempt %d, pass %d, joined head %q; X's task_branch rows' attempts %v; X's reviewer's row: completed %t, decision %s; X's starts %d",
		later["a"].State, later["a"].PassedHead, x.State, x.Place, x.StepWait, x.JoinAttempt, x.Counts.Pass, x.JoinedHead, attempts,
		row.Completed(), joinWaitDecision(row), len(taskStarts(t, j.f.pool, j.key, "x")))
	return later
}

func (j firstJoin) sentBack(t *testing.T, after map[string]record.PlanTask) {
	t.Helper()
	x := after["x"]
	if after["a"].State != record.TaskRunning || x.State != record.TaskRunning || x.Place != stepPlace(1) ||
		x.StepWait != record.StepWaitAttestation || x.JoinAttempt != 1 || x.JoinedHead != j.before.JoinedHead {
		t.Fatalf("after the request for changes A = state %s; X = state %s, place %+v, wait %q, attempt %d, joined head %q; want A back at its implementation and X waiting for its attestation at %+v, attempt 1, joined head %q",
			after["a"].State, x.State, x.Place, x.StepWait, x.JoinAttempt, x.JoinedHead, stepPlace(1), j.before.JoinedHead)
	}
	if rows := joinRowsOf(t, j.f.pool, j.key); len(rows) != 0 {
		t.Fatalf("after the request for changes X's daemon branch rows are %v, want none", rows)
	}
}

const keptStartReason = "carried defect D-1 of this task; read it before you review."

func keepStartReason(t *testing.T, j firstJoin) record.WaitedStart {
	t.Helper()
	x := tasksOf(t, j.f.pool, j.f.engine, j.key)["x"]
	kept := x.WaitedStart
	kept.StartReason = keptStartReason
	seedRecord(t, j.f.pool, func(tx pgx.Tx) error {
		return record.NewStore().KeepWaitedStart(t.Context(), tx, j.key, 1, "x", kept)
	})
	return x.WaitedStart
}

func reviewerStarts(t *testing.T, j firstJoin) []string {
	t.Helper()
	var texts []string
	for _, s := range taskStarts(t, j.f.pool, j.key, "x") {
		if s.Role == claim.RoleReviewer {
			texts = append(texts, s.Task)
		}
	}
	return texts
}
