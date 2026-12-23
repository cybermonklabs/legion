package workflow

import (
	"context"
	"strings"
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

// A maintainer can reject X's pull request at A's passed commit while X's first start
// is still waiting. At that exact head the rejection fails A at entry 0 because X
// has no reviewer run yet. The settle starts X with new input pins once A passes again.

// settleOnce runs the workflow core's Settle of key once, in a transaction of its own.
func settleOnce(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		return engine.coreEvents.Settle(ctx, tx, key, "settle:"+key)
	})
}

// firstJoin plants a carried first start from the old daemon's branch-preparation wait.
// X's pull request is already on the exact head of its input A, which a maintainer can reject.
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

// requestChanges applies a fresh request for changes of X's pull request at A's head before X's join
// ends: a maintainer's, or, where app, the review App's with no record of the daemon submitting it, so
// not the reviewer's own. It answers the tasks after it.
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

// passAAgain delivers A's returned start, and A's implementer passes A again at its same head.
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

// sentBack checks that A returned to implementation and X now waits for attestation at
// the same attempt. The rejection must not create a branch preparation row.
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

func TestARequestForChangesAtAnAttestersFirstJoin(t *testing.T) {
	t.Parallel()
	// When A passes again, X starts once at the next attempt with A's revision pinned.
	t.Run("X starts again once A passes again", func(t *testing.T) {
		t.Parallel()
		j := newFirstJoin(t, "")
		j.sentBack(t, j.requestChanges(t, false))
		later := j.passAAgain(t)
		x := later["x"]
		attempts := joinRowAttempts(t, j.f.pool, j.key, "x")
		if later["a"].State != record.TaskPassed || later["a"].PassedHead != j.a1 {
			t.Fatalf("A after its implementation again = state %s, passed head %q; want passed at %s", later["a"].State, later["a"].PassedHead, j.a1)
		}
		if x.State != record.TaskRunning || x.Place != stepPlace(1) || x.StepWait != record.StepWaitNone || x.JoinAttempt != 2 ||
			x.Counts.Pass != 1 || len(attempts) != 0 || x.JoinedHead != "" || x.JoinedInputs["a"] != j.a1 || len(reviewerStarts(t, j)) != 1 {
			t.Errorf("X after A passed again = %+v, wants one first reviewer start at attempt 2 with input %s and no branch rows", x, j.a1)
		}
	})
	// Control: the rejection is what the ruling leaves alone. While A is back at its implementation its
	// join is not ready, so a settle leaves X waiting for its attestation.
	t.Run("X waits while A is back at its implementation", func(t *testing.T) {
		t.Parallel()
		j := newFirstJoin(t, "")
		j.sentBack(t, j.requestChanges(t, false))
		settleOnce(t, j.f.pool, j.f.engine, j.key)
		after := tasksOf(t, j.f.pool, j.f.engine, j.key)
		x := after["x"]
		if attempts := joinRowAttempts(t, j.f.pool, j.key, "x"); after["a"].State != record.TaskRunning || x.StepWait != record.StepWaitAttestation ||
			x.JoinAttempt != 1 || x.Counts.Pass != 0 || len(attempts) != 0 {
			t.Errorf("after a settle with A = state %s, X = wait %q, attempt %d, pass %d, rows %v; want A at implementation and X still waiting for attestation at attempt 1, pass 0, no branch rows",
				after["a"].State, x.StepWait, x.JoinAttempt, x.Counts.Pass, attempts)
		}
	})
	// Control: the clause takes only a task with no joined head. With X's fixture head kept, the same
	// steps leave X waiting for its attestation after A passes again: the settle still skips it at the
	// reviewer's guard.
	t.Run("a joined head keeps X waiting for its attestation", func(t *testing.T) {
		t.Parallel()
		j := newFirstJoin(t, "head-x")
		j.sentBack(t, j.requestChanges(t, false))
		x := j.passAAgain(t)["x"]
		if attempts := joinRowAttempts(t, j.f.pool, j.key, "x"); x.StepWait != record.StepWaitAttestation || x.JoinAttempt != 1 ||
			x.Counts.Pass != 0 || x.JoinedHead != "head-x" || len(attempts) != 0 {
			t.Errorf("X with joined head head-x after A passed again = wait %q, attempt %d, pass %d, joined head %q, rows %v; want it waiting for attestation at attempt 1, pass 0, no branch rows",
				x.StepWait, x.JoinAttempt, x.Counts.Pass, x.JoinedHead, attempts)
		}
	})
	// An App review with no record of the daemon submitting it decides nothing.
	// Only the settle releases X's saved start.
	t.Run("the review App's request for changes, not the reviewer's own", func(t *testing.T) {
		t.Parallel()
		j := newFirstJoin(t, "")
		after := j.requestChanges(t, true)
		x := after["x"]
		if after["a"].State != record.TaskPassed || x.StepWait != record.StepWaitJoin || x.JoinAttempt != 1 ||
			len(reviewerStarts(t, j)) != 0 {
			t.Fatalf("after the unrecorded App review: A = %s, X = %+v; want A passed and X still waiting with no start", after["a"].State, x)
		}
		settleOnce(t, j.f.pool, j.f.engine, j.key)
		x = tasksOf(t, j.f.pool, j.f.engine, j.key)["x"]
		attempts := joinRowAttempts(t, j.f.pool, j.key, "x")
		if x.StepWait != record.StepWaitNone || x.JoinAttempt != 1 || x.JoinedHead != "" || x.JoinedInputs["a"] != j.a1 ||
			len(attempts) != 0 || len(reviewerStarts(t, j)) != 1 {
			t.Errorf("after settling X's saved start: X = %+v, branch rows %v; want one reviewer start at attempt 1 with A pinned and no proved head or branch rows", x, attempts)
		}
	})
}

// keptStartReason is a reason written into the start X's first join keeps, as startReady writes the
// reason of a first start (the reason kept at no act, the defects carried for the task, the change's
// reasons).
const keptStartReason = "carried defect D-1 of this task; read it before you review."

// keepStartReason writes keptStartReason into the start X's first join keeps, and answers that start
// as it was before.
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

// reviewerStarts is the text of each queued start of X's reviewer.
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

// X's reviewer has never run. When the input passes again, the settle sends the saved
// first start with its original reason and first-start mark, not a moved-back start.
// The control delivers the same reason without an intervening rejection.
func TestTheRejoinBeforeAFirstJoinKeepsTheFirstStart(t *testing.T) {
	t.Parallel()
	t.Run("control: the first join's end tells the kept reason", func(t *testing.T) {
		t.Parallel()
		j := newFirstJoin(t, "")
		keepStartReason(t, j)
		settleOnce(t, j.f.pool, j.f.engine, j.key)
		if texts := reviewerStarts(t, j); len(texts) != 1 || !strings.Contains(texts[0], keptStartReason) {
			t.Fatalf("control: X's reviewer starts %q; want one start telling %q", texts, keptStartReason)
		}
	})
	t.Run("the rejoin before X's first join keeps its first start", func(t *testing.T) {
		t.Parallel()
		j := newFirstJoin(t, "")
		if before := keepStartReason(t, j); !before.StartFirst {
			t.Fatalf("setup: X's kept start %+v is no first start", before)
		}
		j.sentBack(t, j.requestChanges(t, false))
		x := j.passAAgain(t)["x"]
		t.Logf("X after the rejoin: wait %q, attempt %d, pass %d; kept start: reason %q, first %t, moved back %t, from %q, readmission %v",
			x.StepWait, x.JoinAttempt, x.Counts.Pass, x.WaitedStart.StartReason, x.WaitedStart.StartFirst, x.WaitedStart.StartMovedBack,
			x.WaitedStart.StepWaitFrom, x.WaitedStart.Readmission)
		if x.StepWait != record.StepWaitNone || x.JoinAttempt != 2 || len(joinRowsOf(t, j.f.pool, j.key)) != 0 {
			t.Fatalf("setup: X did not start directly after the repair: wait %q, attempt %d", x.StepWait, x.JoinAttempt)
		}
		texts := reviewerStarts(t, j)
		if x.WaitedStart.StartReason != keptStartReason || !x.WaitedStart.StartFirst || x.WaitedStart.StartMovedBack {
			t.Errorf("the rejoin replaced X's kept first start: reason %q, first %t, moved back %t, from %q; want reason %q, a first start, not moved back",
				x.WaitedStart.StartReason, x.WaitedStart.StartFirst, x.WaitedStart.StartMovedBack, x.WaitedStart.StepWaitFrom, keptStartReason)
		}
		if len(texts) != 1 || !strings.Contains(texts[0], keptStartReason) {
			t.Errorf("X's reviewer, which never ran, has %d start(s) %q, none telling the reason its first start kept (%q)", len(texts), texts, keptStartReason)
		}
	})
}
