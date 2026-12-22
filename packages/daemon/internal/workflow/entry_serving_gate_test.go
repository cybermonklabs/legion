package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// The serving gate (queueServingForward), the one resend gate of a shared merger's ask that a
// launch's ready, a reopen and the end of another ask reach, queues a task's owed merger ask only
// while the merger's claim serves that task's own entry: those senders can come while the merger
// still serves a sibling, and an ask queued then would be bound to the sibling's turn. Tasks a and b
// both stand at their merge on the one merger claim, a's run at entry 1 and b's at entry 2, and #42
// holds the merger's owed ask. While the claim serves a's entry the gate queues nothing for b; while
// it serves b's entry it queues b's one scoped ask (the control, which shows the gate is reached).
// Planted fault: the gate matching the served run against that run's own task and place rather than
// the asking task's.
func TestTheServingGateQueuesNoAskWhileTheMergerServesASibling(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		served int64
		queued bool
	}{
		{"the merger serves a's entry: nothing is queued for b", 1, false},
		{"control: the merger serves b's entry: b's ask is queued", 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const key = "LEGION-208"
			ctx := t.Context()
			pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
			seedTasks(t, pool, key, 1,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, merges: true, state: record.TaskWaiting},
				planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, merges: true, state: record.TaskWaiting})
			seedRecord(t, pool, func(tx pgx.Tx) error {
				records := record.NewStore()
				// The owner's plan replaces today's task default, which leaves.
				if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "default"), record.TaskPlace{}, record.TaskLeft); err != nil {
					return err
				}
				for _, task := range []string{"a", "b"} {
					id := storedTaskID(t, tx, records, key, 1, task)
					if _, err := records.AssignTaskBranch(ctx, tx, id); err != nil {
						return err
					}
					if err := records.MoveTask(ctx, tx, id, record.TaskPlace{Kind: record.PlaceMerge}, record.TaskRunning); err != nil {
						return err
					}
				}
				return nil
			})
			token := wakeTokenOf(t, key, claim.RoleMerger)
			seedRunAt(t, pool, key, 1, record.StepPlace{Task: "a", Kind: record.PlaceMerge}, token, record.RunEntry{Entry: 1}, stepClock, true)
			seedRunAt(t, pool, key, 1, record.StepPlace{Task: "b", Kind: record.PlaceMerge}, token, record.RunEntry{Entry: 2}, stepClock, true)
			st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
			if err != nil {
				t.Fatalf("open the store over the test pool: %v", err)
			}
			t.Cleanup(st.Close)
			if err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: key, Issue: key, Role: claim.RoleMerger,
				State: supervise.StateIdle, Generation: 7, ServingGeneration: 1, ServedEntry: tc.served, GivenEntry: tc.served}); err != nil {
				t.Fatalf("record the merger's claim serving entry %d: %v", tc.served, err)
			}
			engine := readsAfter(time.Minute)
			var queued bool
			seedRecord(t, pool, func(tx pgx.Tx) error {
				issue, err := engine.store.Issue(ctx, tx, key)
				if err != nil || issue == nil {
					t.Fatalf("read %s: %v", key, err)
				}
				s, err := engine.scopeOf(ctx, tx, *issue, "b")
				if err != nil {
					return err
				}
				if s.walk.Wait != record.StepWaitNone || s.walk.Place != (record.TaskPlace{Kind: record.PlaceMerge}) {
					t.Fatalf("task b stands at %+v waiting %q; want it at its merge with no wait: this case proves nothing", s.walk.Place, s.walk.Wait)
				}
				pr, err := engine.store.PullRequestByNumber(ctx, tx, "sjawhar/legion", 42)
				if err != nil || pr == nil {
					t.Fatalf("read #42: %v", err)
				}
				pr.MergeForward = &record.MergeForward{Head: pr.HeadSHA, Base: "main", Role: claim.RoleMerger, Phase: phase.Merging,
					Why: record.ConflictMergeNext, AskedAt: stepClock}
				queued, err = queueServingForward(ctx, engine.store, tx, s, *pr, token, stepClock)
				return err
			})
			rows := scopedAsksOf(t, pool, key)
			if want := map[bool]int{false: 0, true: 1}[tc.queued]; queued != tc.queued || rows != want {
				t.Errorf("while the merger serves entry %d the gate answered queued %t and the outbox holds %d scoped asks; want %t and %d",
					tc.served, queued, rows, tc.queued, want)
			}
		})
	}
}

// scopedAsksOf counts the scoped merger asks (record.OutboxKindScopedForwardAsk) the outbox holds of key.
func scopedAsksOf(t *testing.T, pool *pgxpool.Pool, key string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = $2`, key, string(record.OutboxKindScopedForwardAsk)).Scan(&n); err != nil {
		t.Fatalf("count the scoped asks of %s: %v", key, err)
	}
	return n
}
