package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// Task A's start is queued, then A's run ends while task B's run on the same claim, role and phase
// stays open. A's row must finish without recording a start or a delivery, and B's own row must
// still launch B. The legacy cases cover rows a release before starts named their task wrote. An
// unnamed row of B that keeps B's entry is bound to B by that entry. An unnamed row of A that keeps
// neither task nor entry has only its claim's history to bind it, and the claim ran two tasks, so it
// binds to neither (boundUnnamedTask): neither the outbox nor admission's read of the owed start
// (record.OwedStarts) may let B's open run stand for it, though that run is the claim's only one.
func TestOutboxFinishesAnEndedPlanTasksStartBeforeRecordingIt(t *testing.T) {
	t.Parallel()
	const (
		key        = "LEGION-208"
		stale      = "a"
		live       = "b"
		workA      = "Implement task A."
		workB      = "Implement task B."
		role       = claim.RoleImplementer
		generation = 1
	)
	for _, tc := range []struct {
		name          string
		order         [2]string
		legacyCurrent bool
		legacyStale   bool
	}{
		{name: "ended-run-started-first", order: [2]string{stale, live}},
		{name: "ended-run-started-last", order: [2]string{live, stale}},
		{name: "unnamed-current-row", order: [2]string{live, stale}, legacyCurrent: true},
		{name: "unnamed-ended-row-started-first", order: [2]string{stale, live}, legacyStale: true},
		{name: "unnamed-ended-row-started-last", order: [2]string{live, stale}, legacyStale: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			now := time.Now().UTC()
			issue := record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key, Phase: phase.Implementing,
				Generation: generation, Status: "in_progress", Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main"}
			token := mustClaimToken(t, key, role)
			place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
			version := record.PlanVersion{Issue: key, Generation: generation, Version: 1, Source: record.PlanSourceOwner,
				ArtifactID: "two-task-plan", GivenBy: "owner", GivenAt: now}
			tasks := []record.PlanTask{
				{Issue: key, Generation: generation, Task: stale, PlanVersion: 1, BlockText: workA, State: record.TaskWaiting},
				{Issue: key, Generation: generation, Task: live, PlanVersion: 1, BlockText: workB, State: record.TaskWaiting},
			}
			steps := []record.PlanStep{
				{Issue: key, Generation: generation, Task: stale, Position: 1, Role: string(role), Type: "implementation", AgentKey: "worker", Agent: "implementer"},
				{Issue: key, Generation: generation, Task: live, Position: 1, Role: string(role), Type: "implementation", AgentKey: "worker", Agent: "implementer"},
			}
			request := func(run record.Run, task, work string) record.SuperviseRequest {
				return record.SuperviseRequest{Op: "start", Tree: key, Role: role, Phase: phase.Implementing,
					Generation: generation, PlanTask: task, Entry: run.Entry.Entry, Task: work, Agent: steps[0].PlanAgent().ID()}
			}
			var runB record.Run
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: issue.Phase}); err != nil {
					return err
				}
				if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
					return err
				}
				var runA record.Run
				var entry int64
				for i, task := range tc.order {
					id := storedTaskID(t, tx, records, key, generation, task)
					if err := records.MoveTask(ctx, tx, id, place, record.TaskRunning); err != nil {
						return err
					}
					at := now.Add(time.Duration(i-2) * time.Second)
					start := record.RunStart{Claim: token, StartedAt: at, Record: func(record.StepRef) record.StepRecord {
						return record.StepRecord{Task: task, Step: 1, Kind: record.PlaceStep, Role: string(role),
							Agent: string(token), Generation: generation, StartedAt: &at}
					}}
					work := workB
					if task == stale {
						work = workA
					}
					var run record.Run
					if task == stale && i == 0 {
						// A retry of a recovered run without a numbered entry still carries its task
						// and text (workflow.restart). It does not take the later entry-only guard.
						opened, err := records.OpenUncountedStep(ctx, tx, id, place, start)
						if err != nil || !opened {
							return fmt.Errorf("recover task A's uncounted run: opened=%t, error=%v", opened, err)
						}
						var found bool
						run, found, err = records.LatestRun(ctx, tx, key, place.StepPlace(task))
						if err != nil || !found || run.Entry.Entry != 0 {
							return fmt.Errorf("read task A's entry-less run: found=%t, entry=%d, error=%v", found, run.Entry.Entry, err)
						}
					} else {
						entry++
						start.Entry = record.RunEntry{Entry: entry, Task: work, Given: work}
						var err error
						run, err = records.StartRun(ctx, tx, id, place, start)
						if err != nil {
							return err
						}
					}
					if task == live {
						runB = run
						continue
					}
					runA = run
					startA := request(runA, stale, workA)
					startA.ResendEntry = runA.Entry.Entry == 0
					if tc.legacyStale {
						// The release before wrote the start as it stood; no plan read names it.
						startA.PlanTask, startA.Entry, startA.ResendEntry, startA.NeedsSlot = "", 0, false, true
						row, err := record.NewOutboxRow(key, startA, now)
						if err != nil {
							return err
						}
						if _, err := records.EnqueueID(ctx, tx, row); err != nil {
							return err
						}
					} else if err := workflow.StartOrOwe(ctx, tx, records, key, startA, now); err != nil {
						return err
					}
				}
				if _, ended, err := records.EndRun(ctx, tx, runA.Ref, ""); err != nil || !ended {
					return fmt.Errorf("end task A's run after queuing its start: ended=%t, error=%v", ended, err)
				}
				if err := records.MoveTask(ctx, tx, runA.Ref.Task(), place, record.TaskDone); err != nil {
					return err
				}
				// Even in reverse start order, the claim's sole open run identifies B.
				got, found, err := records.RunOfClaim(ctx, tx, key, generation, token)
				if err != nil || !found || got.Mark != record.RunOpen || got.Ref != runB.Ref {
					return fmt.Errorf("the shared claim must resolve to task B's open run: found=%t, task=%q, mark=%q, error=%v",
						found, got.Ref.Task().String(), got.Mark, err)
				}
				return nil
			}); err != nil {
				t.Fatalf("seed the two starts and end A: %v", err)
			}
			holdSlot(t, pool, key)
			claims := outboxTreeStore(t, pool, key)
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			sup.deps.Store = claims
			sup.deps.StepStands = (&workflowRuntime{pool: pool, records: records}).stepStands
			machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: key, Issue: key,
				Role: role, State: supervise.StateQueued}, "")
			if err != nil {
				t.Fatalf("create the queued claim: %v", err)
			}
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup,
				trees: claims, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), now: func() time.Time { return now.Add(time.Minute) }}
			runQueued := func(task string) (int64, supervise.Claim) {
				t.Helper()
				var row int64
				if err := pool.QueryRow(ctx, `select id from outbox where issue = $1 and kind = 'supervise'`, key).Scan(&row); err != nil {
					t.Fatalf("read the queued start of %s: %v", task, err)
				}
				if err := runner.RunOnce(ctx); err != nil {
					t.Fatalf("run the start of %s: %v", task, err)
				}
				machine.Wait()
				if left := outboxRowsOfKind(t, pool, key, record.OutboxKindSupervise); left != 0 {
					t.Fatalf("start of %s left %d supervise rows, want row %d finished", task, left, row)
				}
				got, found, err := claims.ReadClaim(ctx, token)
				if err != nil || !found {
					t.Fatalf("read the shared claim after row %d: found=%t, error=%v", row, found, err)
				}
				return row, got
			}
			if tc.legacyStale {
				var owed []record.OwedStart
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					var err error
					owed, err = records.OwedStarts(ctx, tx, issue.Project)
					return err
				}); err != nil {
					t.Fatalf("read the owed starts as admission does: %v", err)
				}
				if len(owed) != 1 || owed[0].Stands {
					t.Errorf("admission reads the unnamed start of ended task A as %+v; want the one owed row, standing for no task", owed)
				}
			}

			rowA, got := runQueued(stale)
			if got.LastStartRow != 0 || got.Pending != nil || len(got.DeliveredRows) != 0 || len(rt.Calls()) != 0 {
				t.Errorf("ended task A's outbox row %d recorded LastStartRow=%d, pending=%+v, delivered=%v, runtime calls=%d; want none",
					rowA, got.LastStartRow, got.Pending, got.DeliveredRows, len(rt.Calls()))
			}

			startB := request(runB, live, workB)
			if tc.legacyCurrent {
				startB.PlanTask = "" // Only the name is missing; the surviving run and entry are B's.
			}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return workflow.StartOrOwe(ctx, tx, records, key, startB, now)
			}); err != nil {
				t.Fatalf("queue task B's start: %v", err)
			}
			rowB, got := runQueued(live)
			if got.LastStartRow != rowB || len(rt.CallsOf("Spawn")) != 1 || got.Pending == nil ||
				got.Pending.ID != fmt.Sprintf("outbox:%d", rowB) || got.Pending.Task != workB || got.Pending.Entry != runB.Entry.Entry {
				t.Fatalf("current task B's outbox row %d recorded LastStartRow=%d, pending=%+v, spawns=%d; want one launch and B's work",
					rowB, got.LastStartRow, got.Pending, len(rt.CallsOf("Spawn")))
			}
		})
	}
}
