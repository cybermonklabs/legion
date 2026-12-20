package workflow

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The owner's sign-off of an acceptance-first task X before the join of its needs ends. moveTask
// clears every wait (line.go's moveTask), and transition's one wait guard is the attestation wait,
// so a sign-off taken there on a plan that does not attest would move X out of its join wait into
// merging, its joined head empty: the join's task_branch row would then finish without acting
// (daemon/outbox_task_branch.go), and the merger and the retro would start on a branch that never
// took X's needs' work. signOffRefusal refuses a sign-off while the task waits for the join of its
// needs, 409 SIGNOFF_JOIN_WAITING with that reason, and writes no sign-off mark; the owner signs off
// once the join lands (LEGION, 2026-12-19 11:10:53Z).

// joinWaitHeld fails the test unless task id of key still waits for its join at place, at the
// attempt before, and the last task_branch row queued for it would act.
func joinWaitHeld(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, id string, place record.TaskPlace, before record.PlanTask, what string) {
	t.Helper()
	after := tasksOf(t, pool, engine, key)[id]
	attempts := joinRowAttempts(t, pool, key, id)
	last := 0
	if len(attempts) > 0 {
		last = attempts[len(attempts)-1]
	}
	t.Logf("%s: issue in %s; %s = state %s, place %+v, wait %q, join attempt %d, joined head %q, joined inputs %v, passed head %q; its task_branch rows' attempts %v (the last acts: %t)",
		what, issueAt(t, pool, key), id, after.State, after.Place, after.StepWait, after.JoinAttempt, after.JoinedHead, after.JoinedInputs,
		after.PassedHead, attempts, joinRowActs(after, last))
	if after.State != record.TaskRunning || after.Place != place || after.StepWait != record.StepWaitJoin || after.JoinAttempt != before.JoinAttempt {
		t.Errorf("%s: %s = state %s, place %+v, wait %q, attempt %d; want it running at %+v, still waiting for its join at attempt %d",
			what, id, after.State, after.Place, after.StepWait, after.JoinAttempt, place, before.JoinAttempt)
	}
	if len(attempts) == 0 || !joinRowActs(after, last) {
		t.Errorf("%s: the task_branch rows of %s have attempts %v, and the last acts: %t; want the queued join of attempt %d to act",
			what, id, attempts, len(attempts) > 0 && joinRowActs(after, last), before.JoinAttempt)
	}
}

// signOffMarks counts the sign-off marks the record holds of task of key (record.Postgres's
// MarkSignedOff, step_sign_offs).
func signOffMarks(t *testing.T, pool *pgxpool.Pool, key, task string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `select count(*) from step_sign_offs where issue = $1 and task = $2`, key, task).Scan(&n); err != nil {
		t.Fatalf("read the sign-off marks of task %s of %s: %v", task, key, err)
	}
	return n
}

// joinWaitFactAnswered applies fact under id as applyFactsRaw does, but answers its error rather
// than failing the test on it.
func joinWaitFactAnswered(t *testing.T, pool *pgxpool.Pool, engine *Engine, id string, fact intake.Fact) (intake.Result, error) {
	t.Helper()
	bootBefore(t, pool, engine)
	return intake.ApplyFact(context.Background(), countedFixturePool(pool), "api", id, fact, engine, admissionStub{})
}

// acceptanceFirstWaiting gives X, whose one step is the owner's acceptance, at its acceptance,
// running and waiting for the join of its need A, with no joined head, on a plan that attests or
// not, as ClassifyJoinWait's test does. On a plan that does not attest, A is seeded done and X
// waiting, and startReady is called as A's pass calls it (TestEachStartOfATaskWaitsForItsJoin's
// setup). On a plan that attests, A's implementer completes through the engine; the fixture's joined
// head of the waiting X (newAttestationFixture writes one for every task) is cleared first, since no
// path writes a joined head before a task's first join.
func acceptanceFirstWaiting(t *testing.T, attests bool) (*pgxpool.Pool, *Engine, string) {
	t.Helper()
	if attests {
		f := newAttestationFixture(t,
			planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "x", steps: []string{"acceptance:owner"}, agents: []claim.Agent{"owner"}, needs: []string{"a"}, state: record.TaskWaiting})
		seedRecord(t, f.pool, func(tx pgx.Tx) error {
			return record.NewStore().SetJoinedHeads(t.Context(), tx, f.issue.Key, 1, "x", "", nil)
		})
		mustTake(t, "A's implementation", f.complete("a", claim.RoleImplementer, "impl-a", "", "a-report"))
		return f.pool, f.engine, f.issue.Key
	}
	pool, engine := migratedPool(t), returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "x", steps: []string{"acceptance:owner"}, agents: []claim.Agent{"owner"}, needs: []string{"a"}, state: record.TaskWaiting})
	seedTaskBranch(t, pool, root.Key, "a", "legion/"+root.Key)
	onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		stored, err := engine.store.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return err
		}
		return engine.startReady(ctx, tx, issue, stored, "", "")
	})
	return pool, engine, root.Key
}

// The sign-off before X's join is refused SIGNOFF_JOIN_WAITING, naming the reason, changes nothing
// (X waits for its join, its row acts, nothing of X starts), writes no sign-off mark, and writes one
// log line naming the issue and the task: the fact's refusal one, and the route's read-only
// judgement of the same sign-off one more. The control, the sign-off once X's join landed, is taken
// and moves X past its acceptance: on a plan that does not attest into merging, and on a plan that
// attests with its joined head as its passed head.
func TestTheOwnersSignOffOfATaskWaitingForItsJoinIsRefused(t *testing.T) {
	t.Parallel()
	for _, attests := range []bool{false, true} {
		plan := "a plan that does not attest"
		if attests {
			plan = "a plan that attests"
		}
		t.Run("before the join, "+plan, func(t *testing.T) {
			t.Parallel()
			pool, engine, key := acceptanceFirstWaiting(t, attests)
			before := tasksOf(t, pool, engine, key)["x"]
			t.Logf("before the sign-off: issue in %s; X = state %s, place %+v, wait %q, join attempt %d, joined head %q; X's task_branch rows' attempts %v",
				issueAt(t, pool, key), before.State, before.Place, before.StepWait, before.JoinAttempt, before.JoinedHead, joinRowAttempts(t, pool, key, "x"))
			if before.State != record.TaskRunning || before.Place != stepPlace(1) || before.StepWait != record.StepWaitJoin || before.JoinedHead != "" {
				t.Fatalf("setup: X before the sign-off = state %s, place %+v, wait %q, joined head %q; want it running at its acceptance, waiting for its first join",
					before.State, before.Place, before.StepWait, before.JoinedHead)
			}
			if issueAt(t, pool, key) != phase.Accepting {
				t.Fatalf("setup: the issue stands in %s, want accepting, where X stands", issueAt(t, pool, key))
			}
			by, generation, entry := treeArchitectsRead(t, pool, engine, key)
			var logged bytes.Buffer
			engine.log = slog.New(slog.NewJSONHandler(&logged, nil))
			refusedLines := func() []map[string]any {
				if logged.Len() == 0 {
					return nil
				}
				return logLines(t, &logged, slog.LevelInfo, "refused a sign-off of a task that waits for the join of its needs")
			}
			fact := intake.SignOff{Issue: key, By: by, Generation: generation, Entry: entry, Task: "x"}
			result, err := joinWaitFactAnswered(t, pool, engine, "sign-off-x", fact)
			t.Logf("the sign-off: error %v; refusal %+v; unspent %t; sign-off marks of X %d", err, result.Refusal, result.Unspent, signOffMarks(t, pool, key, "x"))
			joinWaitHeld(t, pool, engine, key, "x", stepPlace(1), before, "after the owner's sign-off before X's join")
			if starts := taskStarts(t, pool, key, "x"); len(starts) != 0 {
				t.Errorf("X's starts after the sign-off = %+v, want none before its join", starts)
			}
			if err != nil || result.Refusal == nil || result.Refusal.Code != "SIGNOFF_JOIN_WAITING" || result.Refusal.Status != 409 ||
				!strings.Contains(result.Refusal.Message, "the task waits for the join of its needs") {
				t.Errorf("the sign-off before X's join: error %v, refusal %+v; want it refused 409 SIGNOFF_JOIN_WAITING, the task waits for the join of its needs", err, result.Refusal)
			}
			if marks := signOffMarks(t, pool, key, "x"); marks != 0 {
				t.Errorf("the sign-off before X's join left %d sign-off marks of X, want none", marks)
			}
			if lines := refusedLines(); len(lines) != 1 || lines[0]["issue"] != key || lines[0]["task"] != "x" || lines[0]["code"] != "SIGNOFF_JOIN_WAITING" {
				t.Errorf("the refused sign-off's log lines = %+v, want one naming %s, task x and SIGNOFF_JOIN_WAITING; the log:\n%s", lines, key, logged.String())
			}
			var judged *intake.Refusal
			if err := store.TransactWith(t.Context(), pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				judged, _, err = engine.SignOffRefusal(ctx, tx, fact)
				return err
			}); err != nil {
				t.Fatalf("judge the sign-off before X's join read-only: %v", err)
			}
			if judged == nil || judged.Code != "SIGNOFF_JOIN_WAITING" {
				t.Errorf("the route's judgement of the sign-off before X's join = %+v, want SIGNOFF_JOIN_WAITING", judged)
			}
			if lines := refusedLines(); len(lines) != 2 {
				t.Errorf("after the judgement, the refused sign-offs' log lines = %+v, want two, one for each refused call; the log:\n%s", lines, logged.String())
			}
		})
		t.Run("control: after the join, "+plan, func(t *testing.T) {
			t.Parallel()
			pool, engine, key := acceptanceFirstWaiting(t, attests)
			joinEnds(t, pool, engine, key, "x")
			joined := tasksOf(t, pool, engine, key)["x"]
			t.Logf("after X's join: issue in %s; X = state %s, place %+v, wait %q, joined head %q",
				issueAt(t, pool, key), joined.State, joined.Place, joined.StepWait, joined.JoinedHead)
			if joined.State != record.TaskRunning || joined.Place != stepPlace(1) || joined.StepWait != record.StepWaitNone {
				t.Fatalf("setup: X after its join = state %s, place %+v, wait %q; want it running at its acceptance with no wait",
					joined.State, joined.Place, joined.StepWait)
			}
			by, generation, entry := treeArchitectsRead(t, pool, engine, key)
			result, err := joinWaitFactAnswered(t, pool, engine, "sign-off-x", intake.SignOff{Issue: key, By: by, Generation: generation, Entry: entry, Task: "x"})
			after := tasksOf(t, pool, engine, key)["x"]
			marks := signOffMarks(t, pool, key, "x")
			t.Logf("the sign-off after X's join: error %v; refusal %+v; issue in %s; X = state %s, place %+v, wait %q, passed head %q, joined head %q; sign-off marks of X %d",
				err, result.Refusal, issueAt(t, pool, key), after.State, after.Place, after.StepWait, after.PassedHead, after.JoinedHead, marks)
			if err != nil || result.Refusal != nil {
				t.Fatalf("the sign-off after X's join was not taken: error %v, refusal %+v", err, result.Refusal)
			}
			if after.State == record.TaskRunning && after.Place == stepPlace(1) && after.StepWait == record.StepWaitNone {
				t.Errorf("the sign-off after X's join left X running at its acceptance with no wait")
			}
			if attests && (after.PassedHead == "" || after.PassedHead != joined.JoinedHead) {
				t.Errorf("X's passed head after the sign-off = %q, want its joined head %q", after.PassedHead, joined.JoinedHead)
			}
			// The count the refusal case reads sees a mark: where the merge's gate holds X at its
			// acceptance, waiting for its attestation, the taken sign-off's mark stands.
			if after.StepWait == record.StepWaitAttestation && marks != 1 {
				t.Errorf("the sign-off after X's join, X held at its gate, left %d sign-off marks of X, want 1", marks)
			}
		})
	}
}
