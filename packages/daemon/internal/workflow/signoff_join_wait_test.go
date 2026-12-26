package workflow

import (
	"bytes"
	"context"
	"encoding/json"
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

func logLines(t *testing.T, logged *bytes.Buffer, level slog.Level, text string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("decode the log line %q: %v", line, err)
		}
		if entry["level"] == level.String() && strings.Contains(entry["msg"].(string), text) {
			lines = append(lines, entry)
		}
	}
	return lines
}

func joinWaitHeld(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, id string, place record.TaskPlace, before record.PlanTask, what string) {
	t.Helper()
	after := tasksOf(t, pool, engine, key)[id]
	if after.State != record.TaskRunning || after.Place != place || after.StepWait != record.StepWaitJoin || after.JoinAttempt != before.JoinAttempt {
		t.Errorf("%s: %s = state %s, place %+v, wait %q, attempt %d; want it running at %+v, still waiting for its join at attempt %d",
			what, id, after.State, after.Place, after.StepWait, after.JoinAttempt, place, before.JoinAttempt)
	}
}

func signOffMarks(t *testing.T, pool *pgxpool.Pool, key, task string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `select count(*) from step_sign_offs where issue = $1 and task = $2`, key, task).Scan(&n); err != nil {
		t.Fatalf("read the sign-off marks of task %s of %s: %v", task, key, err)
	}
	return n
}

func acceptanceFirstWaiting(t *testing.T, attests bool) (*pgxpool.Pool, *Engine, string) {
	t.Helper()
	if attests {
		f := newAttestationFixture(t,
			planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskStopped, place: stepPlace(1)},
			planTask{id: "x", steps: []string{"acceptance:owner"}, agents: []claim.Agent{"owner"}, needs: []string{"a"}, state: record.TaskWaiting})
		seedLegacyAcceptanceWait(t, f.pool, f.issue.Key, f.issue.Generation)
		standAsRows(t, f.pool, f.issue.Key)
		return f.pool, f.engine, f.issue.Key
	}
	pool, engine := migratedPool(t), returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskStopped, place: stepPlace(1)},
		planTask{id: "x", steps: []string{"acceptance:owner"}, agents: []claim.Agent{"owner"}, needs: []string{"a"}, state: record.TaskWaiting})
	seedTaskBranch(t, pool, root.Key, "a", "legion/"+root.Key)
	seedLegacyAcceptanceWait(t, pool, root.Key, root.Generation)
	standAsRows(t, pool, root.Key)
	return pool, engine, root.Key
}

func seedLegacyAcceptanceWait(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, generation, "x"), stepPlace(1), record.TaskRunning); err != nil {
			return err
		}
		return records.SetJoinedHeads(ctx, tx, key, generation, "x", "", nil)
	})
	joinWaits(t, pool, key, generation, "x")
}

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
				return logLines(t, &logged, slog.LevelInfo, "refused a sign-off of a task whose first step has not started")
			}
			fact := intake.SignOff{Issue: key, By: by, Generation: generation, Entry: entry, Task: "x"}
			wantMessage := "task x of " + key + " is waiting for its first step to start; sign it off after the step starts"
			result, err := factAnswered(t, pool, engine, "sign-off-x", fact)
			t.Logf("the sign-off: error %v; refusal %+v; unspent %t; sign-off marks of X %d", err, result.Refusal, result.Unspent, signOffMarks(t, pool, key, "x"))
			joinWaitHeld(t, pool, engine, key, "x", stepPlace(1), before, "after the owner's sign-off before X's join")
			if starts := taskStarts(t, pool, key, "x"); len(starts) != 0 {
				t.Errorf("X's starts after the sign-off = %+v, want none before its join", starts)
			}
			if err != nil || result.Refusal == nil || result.Refusal.Code != "SIGNOFF_JOIN_WAITING" || result.Refusal.Status != 409 ||
				result.Refusal.Message != wantMessage {
				t.Errorf("the sign-off before X started: error %v, refusal %+v; want 409 SIGNOFF_JOIN_WAITING with %q", err, result.Refusal, wantMessage)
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
				judged, err = engine.SignOffRefusal(ctx, tx, fact)
				return err
			}); err != nil {
				t.Fatalf("judge the sign-off before X's join read-only: %v", err)
			}
			if judged == nil || judged.Code != "SIGNOFF_JOIN_WAITING" || judged.Status != 409 || judged.Message != wantMessage {
				t.Errorf("the route's judgement of the sign-off before X started = %+v, want 409 SIGNOFF_JOIN_WAITING with %q", judged, wantMessage)
			}
			if lines := refusedLines(); len(lines) != 2 || lines[1]["issue"] != key || lines[1]["task"] != "x" || lines[1]["code"] != "SIGNOFF_JOIN_WAITING" {
				t.Errorf("after the judgement, the refused sign-offs' log lines = %+v, want two, one for each refused call; the log:\n%s", lines, logged.String())
			}
		})
		t.Run("control: after the join, "+plan, func(t *testing.T) {
			t.Parallel()
			pool, engine, key := acceptanceFirstWaiting(t, attests)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				ctx, records := t.Context(), record.NewStore()
				if attests {
					if err := records.SetPassedHead(ctx, tx, key, 1, "a", "head-a"); err != nil {
						return err
					}
				}
				if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "a"), stepPlace(1), record.TaskDone); err != nil {
					return err
				}
				if err := records.SetJoinedHeads(ctx, tx, key, 1, "x", "", map[string]string{"a": "head-a"}); err != nil {
					return err
				}
				return records.SetStepWait(ctx, tx, key, 1, "x", record.StepWaitNone, nil)
			})
			standAsRows(t, pool, key)
			joined := tasksOf(t, pool, engine, key)["x"]
			t.Logf("after X's join: issue in %s; X = state %s, place %+v, wait %q, joined head %q",
				issueAt(t, pool, key), joined.State, joined.Place, joined.StepWait, joined.JoinedHead)
			if joined.State != record.TaskRunning || joined.Place != stepPlace(1) || joined.StepWait != record.StepWaitNone {
				t.Fatalf("setup: X after its join = state %s, place %+v, wait %q; want it running at its acceptance with no wait",
					joined.State, joined.Place, joined.StepWait)
			}
			by, generation, entry := treeArchitectsRead(t, pool, engine, key)
			result, err := factAnswered(t, pool, engine, "sign-off-x", intake.SignOff{Issue: key, By: by, Generation: generation, Entry: entry, Task: "x"})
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
			if attests && after.PassedHead != "head-x" {
				t.Errorf("X's passed head after the sign-off = %q, want the head-x from its pull request", after.PassedHead)
			}
			if after.StepWait == record.StepWaitAttestation && marks != 1 {
				t.Errorf("the sign-off after X's join, X held at its gate, left %d sign-off marks of X, want 1", marks)
			}
		})
	}
}

func logLines(t *testing.T, logged *bytes.Buffer, level slog.Level, text string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("decode the log line %q: %v", line, err)
		}
		if entry["level"] == level.String() && strings.Contains(entry["msg"].(string), text) {
			lines = append(lines, entry)
		}
	}
	return lines
}
