package daemon

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// An admitted start can lose its own run while the launcher builds its spec. The issue is still
// in progress, and a sibling's open run can match the same claim, role, phase, generation and
// entry, but it cannot authorize the old start. The current row must still launch its own work.
func TestTheFinalLaunchFenceRejectsSupersededTaskStarts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, oldTask, liveTask                         string
		olderSibling, replaceEntry, reboot, currentOnly bool
	}{
		{name: "older-sibling", oldTask: "a", liveTask: "b", olderSibling: true},
		{name: "newer-sibling", oldTask: "b", liveTask: "a"},
		{name: "stale-entry", oldTask: "a", liveTask: "b", replaceEntry: true},
		{name: "after-boot", oldTask: "a", liveTask: "b", olderSibling: true, reboot: true},
		{name: "current-sibling", oldTask: "a", liveTask: "b", currentOnly: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const oldEntry = 4
			ctx := t.Context()
			now := time.Now().UTC().Truncate(time.Microsecond)
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			st := openOutboxStore(t, pool)
			issue := record.Issue{Key: "LEGION-208", Project: "LEGION", Tree: "LEGION-208", Title: "Shared worker",
				Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main",
				Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
			if tc.currentOnly {
				issue.Phase = phase.Testing // The displayed phase is not the sibling's run phase.
			}
			token := mustClaimToken(t, issue.Key, claim.RoleImplementer)
			place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
			ids := make(map[string]record.TaskID, 2)
			open := func(ctx context.Context, tx pgx.Tx, task string, entry int64, at time.Time) (record.Run, error) {
				if err := records.MoveTask(ctx, tx, ids[task], place, record.TaskRunning); err != nil {
					return record.Run{}, err
				}
				return records.StartRun(ctx, tx, ids[task], place, record.RunStart{
					Claim: token, StartedAt: at, Entry: record.RunEntry{Entry: entry},
					Record: func(ref record.StepRef) record.StepRecord {
						return record.StepRecord{ID: workflow.StepID(issue.Key, 1, ref.Place(), ref.Starts()),
							Task: task, Step: 1, Kind: record.PlaceStep, Role: string(claim.RoleImplementer),
							Agent: string(token), Generation: 1, StartedAt: &at}
					},
				})
			}
			var oldRun, liveRun record.Run
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: issue.Phase}); err != nil {
					return err
				}
				v := record.PlanVersion{Issue: issue.Key, Generation: 1, Version: 1, ArtifactID: "shared-worker-plan",
					Source: record.PlanSourceOwner, GivenBy: mustClaimToken(t, issue.Key, claim.RoleArchitect), GivenAt: now.Add(-2 * time.Second)}
				var tasks []record.PlanTask
				var steps []record.PlanStep
				for _, task := range []string{"a", "b"} {
					tasks = append(tasks, record.PlanTask{Issue: issue.Key, Generation: 1, PlanVersion: 1, Task: task,
						BlockText: "Work on " + task, State: record.TaskWaiting})
					steps = append(steps, record.PlanStep{Issue: issue.Key, Generation: 1, Task: task, Position: 1,
						Role: string(claim.RoleImplementer), Type: "implementation", Agent: claim.Agent(claim.RoleImplementer)})
				}
				if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
					return err
				}
				for _, task := range tasks {
					ids[task.Task] = storedTaskID(t, tx, records, issue.Key, 1, task.Task)
					if _, err := records.AssignTaskBranch(ctx, tx, ids[task.Task]); err != nil {
						return err
					}
				}
				var err error
				if tc.olderSibling {
					if liveRun, err = open(ctx, tx, tc.liveTask, oldEntry, now.Add(-time.Second)); err != nil {
						return err
					}
				}
				oldRun, err = open(ctx, tx, tc.oldTask, oldEntry, now)
				return err
			}); err != nil {
				t.Fatalf("seed the independent workflow runs: %v", err)
			}
			openTree(t, pool, "LEGION", issue.Tree)
			holdSlot(t, pool, issue.Key)

			queue := func(task string, entry int64) record.OutboxRow {
				t.Helper()
				enqueueOutbox(t, pool, records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{
					Op: "start", Tree: issue.Tree, Claim: token, Role: claim.RoleImplementer, Phase: phase.Implementing,
					Generation: 1, PlanTask: task, Entry: entry, Task: "Work on " + task,
				}, now))
				for _, row := range roleStartRows(t, pool, issue.Key, claim.RoleImplementer) {
					if row.request.PlanTask == task && row.request.Entry == entry {
						return row.row
					}
				}
				t.Fatalf("no stored start row for task %s entry %d", task, entry)
				return record.OutboxRow{}
			}
			oldRow := queue(tc.oldTask, oldEntry)
			liveEntry := int64(oldEntry)
			if tc.replaceEntry {
				liveEntry++
			}
			// End only the old workflow run. Do not stop the machine, change its generation or
			// start-row fence, or move the issue to backlog. Entry 4 on the sibling can stand in
			// for entry 4 on the old task only if the final read loses the start's task name.
			supersede := func(ctx context.Context) error {
				return store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					ended, changed, err := records.EndRun(ctx, tx, oldRun.Ref, "")
					if err != nil || !changed || ended.Mark != record.RunEnded {
						return fmt.Errorf("end the previously open run: changed %t, mark %q, error %v", changed, ended.Mark, err)
					}
					if tc.replaceEntry {
						if _, err := open(ctx, tx, tc.oldTask, oldEntry+1, now.Add(time.Second)); err != nil {
							return err
						}
					}
					if !tc.olderSibling {
						liveRun, err = open(ctx, tx, tc.liveTask, liveEntry, now.Add(2*time.Second))
					}
					return err
				})
			}

			w := &workflowRuntime{pool: pool, records: records}
			var built supervise.Claim
			var boundaryErr error
			boot := func(afterSpec func(context.Context) error) (*supervisor, *outbox, *fake.Runtime) {
				rt := fake.NewRuntime()
				dir := t.TempDir()
				sup := newSupervisor(ctx, st, "legion", "LEGION", dir, quietLogger())
				t.Cleanup(sup.stop)
				sup.deps = supervise.Deps{
					Runtime: rt, Conns: fake.NewConns(), Store: st, Clock: &hourClock{}, Log: quietLogger(),
					StepStands: w.stepStands, LeftWorkflow: record.OutOfWorkflow,
					Limits: supervise.Limits{LaunchFailures: 1, PromptFailures: 1, PromptRetires: 1},
					Timeouts: supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second,
						Probe: 5 * time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
					PluginContract: 24, RefreshGate: supervise.NewRefreshGate(0),
					Specs: finalTaskFenceSpecs{base: recordSpecs{read: w.recordedIssue}, after: func(ctx context.Context, c supervise.Claim) error {
						built = c
						if afterSpec != nil && c.Start.PlanTask == tc.oldTask {
							boundaryErr = afterSpec(ctx)
							return boundaryErr
						}
						return nil
					}},
				}
				runner := &outbox{log: quietLogger(), pool: pool, records: records, supervisor: sup, trees: st,
					tokens: outboxTokens{}, project: "legion", dispatchProject: "LEGION", stateDir: dir,
					acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
						return workspace.Workspace{Dir: dir, Bookmark: "legion/LEGION-208"}, nil
					}},
				}
				return sup, runner, rt
			}
			expectBuilt := func(task string, row int64) {
				t.Helper()
				if built.Start.PlanTask != task || built.LaunchFrom.StartRow != row || built.Start.Phase != phase.Implementing ||
					built.Start.Generation != 1 || built.TreeEpoch == 0 || built.State != supervise.StateLaunching || built.Locator != nil {
					t.Fatalf("start for task %s row %d did not reach spec with admitted work: %+v", task, row, built)
				}
			}
			var sup *supervisor
			var runner *outbox
			var rt *fake.Runtime
			switch {
			case tc.currentOnly:
				if err := supersede(ctx); err != nil {
					t.Fatal(err)
				}
				sup, runner, rt = boot(nil)
			case tc.reboot:
				dying, cancel := context.WithCancel(ctx)
				defer cancel()
				previous, rows, previousRT := boot(func(context.Context) error {
					cancel()
					return context.Canceled
				})
				if err := rows.execute(dying, oldRow); !errors.Is(err, context.Canceled) {
					t.Fatalf("interrupt the old daemon at spec construction: %v, want cancellation", err)
				}
				expectBuilt(tc.oldTask, oldRow.ID)
				if n := len(previousRT.CallsOf("Spawn")) + len(previousRT.CallsOf("Resume")); n != 0 {
					t.Fatalf("interrupted daemon already tried %d process starts", n)
				}
				previous.stop()
				parked, found, err := st.ReadClaim(ctx, token)
				if err != nil || !found || !parked.UnfinishedLaunch() || parked.Generation != built.Generation {
					t.Fatalf("read unfinished launch from the old daemon: found %t, error %v, row %+v", found, err, parked)
				}
				built, boundaryErr = supervise.Claim{}, nil
				sup, runner, rt = boot(supersede)
				waiting, err := sup.restore(ctx, []supervise.Claim{parked})
				if err != nil || len(waiting) != 1 || waiting[0] != token {
					t.Fatalf("restore the exact unfinished start: waiting %v, error %v", waiting, err)
				}
				machine, found := sup.Machine(token)
				if !found {
					t.Fatal("the boot did not restore a machine for the unfinished launch")
				}
				if released, err := machine.ReleaseUnfinishedLaunch(ctx); err != nil || !released {
					t.Fatalf("release on boot: released %t, error %v", released, err)
				}
				released, found, err := st.ReadClaim(ctx, token)
				if err != nil || !found || !released.OwedBootRelaunch() || released.LaunchFrom != parked.LaunchFrom {
					t.Fatalf("read the boot's persisted release: found %t, error %v, row %+v", found, err, released)
				}
				if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token, Unfinished: true}); err != nil && !errors.Is(err, supervise.ErrStartLeft) {
					t.Fatalf("relaunch the restored start: %v (spec-boundary write: %v)", err, boundaryErr)
				}
				if built.Generation <= parked.Generation {
					t.Fatalf("boot did not reach the spec for a new process generation: got %d after %d", built.Generation, parked.Generation)
				}
			default:
				sup, runner, rt = boot(supersede)
				if err := runner.execute(ctx, oldRow); err != nil {
					t.Fatalf("run the original start: %v (spec-boundary write: %v)", err, boundaryErr)
				}
			}
			if !tc.currentOnly {
				expectBuilt(tc.oldTask, oldRow.ID)
				if boundaryErr != nil || liveRun.Ref.Task().String() != tc.liveTask || liveRun.Mark != record.RunOpen ||
					liveRun.Claim != token || liveRun.Role != claim.RoleImplementer || liveRun.Ref.Generation() != 1 || liveRun.Entry.Entry != liveEntry {
					t.Fatalf("spec did not supersede the exact run while the sibling stayed live: sibling %+v, error %v", liveRun, boundaryErr)
				}
				if got := readIssue(t, pool, issue.Key); got == nil || got.Status != "in_progress" || got.Generation != 1 {
					t.Fatalf("launch fixture moved the issue out of its original workflow generation: %+v", got)
				}
				if spawns, resumes := rt.CallsOf("Spawn"), rt.CallsOf("Resume"); len(spawns)+len(resumes) != 0 {
					t.Fatalf("superseded start reached the runtime: task %s row %d, Spawn=%d Resume=%d; want zero of both",
						tc.oldTask, oldRow.ID, len(spawns), len(resumes))
				}
				if got, found, err := st.ReadClaim(ctx, token); err != nil || !found || got.Locator != nil || got.Pending != nil {
					t.Fatalf("superseded start recorded a process or delivery: found %t, error %v, row %+v", found, err, got)
				}
			}

			row := queue(tc.liveTask, liveEntry)
			if err := runner.execute(ctx, row); err != nil {
				t.Fatalf("run the live sibling's current row: %v", err)
			}
			expectBuilt(tc.liveTask, row.ID)
			spawn, resume := rt.CallsOf("Spawn"), rt.CallsOf("Resume")
			if len(spawn) != 1 || len(resume) != 0 || spawn[0].Spec.Claim != token || spawn[0].Spec.Generation != built.Generation {
				t.Fatalf("current sibling start: Spawn=%d Resume=%d; want one Spawn of %s at process generation %d",
					len(spawn), len(resume), token, built.Generation)
			}
			got, found, err := st.ReadClaim(ctx, token)
			wantDelivery := fmt.Sprintf("%s%d", outboxDeliveryPrefix, row.ID)
			if err != nil || !found || got.Locator == nil || got.Pending == nil || got.Pending.ID != wantDelivery ||
				got.Pending.PlanTask != tc.liveTask || got.Pending.Entry != liveEntry || got.Pending.Task != "Work on "+tc.liveTask {
				t.Fatalf("live sibling's process and exact row were not recorded together: want task %s entry %d delivery %s, got %+v (found %t, error %v)",
					tc.liveTask, liveEntry, wantDelivery, got, found, err)
			}
		})
	}
}

type finalTaskFenceSpecs struct {
	base  supervise.Specs
	after func(context.Context, supervise.Claim) error
}

func (s finalTaskFenceSpecs) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	spec, err := s.base.SpawnSpec(ctx, c)
	if err != nil {
		return runtime.SpawnSpec{}, err
	}
	return spec, s.after(ctx, c)
}
