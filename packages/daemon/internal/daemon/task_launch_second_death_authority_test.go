package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (f *secondDeathRepair) markRecovery(notice string) {
	f.t.Helper()
	tag, err := f.st.Pool().Exec(f.ctx, `update task_agent_launches set recovery_notice = $4
		where issue = $1 and task_key = $2 and launch = $3`, custodyTestIssue, secondDeathTask, 3, notice)
	if err != nil || tag.RowsAffected() != 1 {
		f.t.Fatalf("mark the third reservation with %q: %d rows, %v", notice, tag.RowsAffected(), err)
	}
}

// Calibration of the authority the claim's advanced generation no longer carries: the same claim,
// the same advanced generation, the same unbound reservation and the same standalone notice, with
// only the reservation's recorded notice changed. An advance this reservation did not own leaves
// that record empty or naming something else, and neither starts anything.
func TestANativeTaskRecoveryReplacementStartsOnlyForItsOwnRecordedNotice(t *testing.T) {
	t.Parallel()
	f := newSecondDeathRepair(t)
	starts := f.starts()
	f.writes.arm(f.dead.Generation)
	if err := f.w.launchSelectedTask(f.ctx, f.snapshot, f.slot); !errors.Is(err, errTaskLaunchHeld) || errors.Is(err, runtime.ErrProjectReleased) {
		t.Fatalf("advance the claim's generation through a stopped launch write: %v, want the issue stop's own error, not %v", err, runtime.ErrProjectReleased)
	}
	f.stop("")
	reserved, advanced := f.latest(), f.persisted()
	if reserved.Launch != 3 || reserved.RecoveryNotice != f.notice || reserved.ProcessGeneration != 0 ||
		advanced.Generation <= f.dead.Generation || advanced.Locator != nil || !advanced.ProcessEndedAt().IsZero() {
		t.Fatalf("the third reservation records %q and stands %+v at claim generation %d (locator %v), "+
			"want the notice %q on an unbound reservation and a claim past generation %d with no process and no end",
			reserved.RecoveryNotice, reserved, advanced.Generation, advanced.Locator, f.notice, f.dead.Generation)
	}

	for _, mark := range []string{"", f.notice + "-other"} {
		f.markRecovery(mark)
		if err := f.w.launchSelectedTask(f.ctx, f.snapshot, f.slot); err != nil {
			t.Fatalf("a third reservation recording %q: %v, want a silent refusal", mark, err)
		}
		held, c := f.latest(), f.persisted()
		if held.ProcessGeneration != 0 || held.ProcessLocator != nil || held.EndedAt != nil ||
			f.starts() != starts || c.Generation != advanced.Generation || c.Locator != nil ||
			c.Pending == nil || c.Pending.ID != f.notice {
			t.Fatalf("a third reservation recording %q started launch=%+v at claim generation %d (locator %v, pending %+v) "+
				"with %d starts, want nothing: the claim's advanced generation carries no authority of its own",
				mark, held, c.Generation, c.Locator, c.Pending, f.starts()-starts)
		}
	}

	f.markRecovery(f.notice)
	f.reconcile("start launch three for the notice this reservation records")
	third, after := f.latest(), f.persisted()
	if third.Launch != 3 || third.BindingID != reserved.BindingID || third.ProcessGeneration != after.Generation ||
		third.ProcessLocator == nil || f.starts() != starts+1 || after.Locator == nil ||
		after.Pending == nil || after.Pending.ID != f.notice || !slices.Equal(f.client.retired, []uint64{1, 2}) {
		t.Fatalf("with its own notice recorded again launch=%+v claim generation=%d locator=%v pending=%+v starts=%d retired=%v, "+
			"want launch three started once under the same reservation",
			third, after.Generation, after.Locator, after.Pending, f.starts()-starts, f.client.retired)
	}
}

func TestANativeTaskRecoversItsNoticeAfterAnUnstartedCheckout(t *testing.T) {
	t.Parallel()
	f := newSecondDeathRepair(t)
	starts := f.starts()
	f.rig.rt.ScriptResume(fake.SpawnResult{Err: missingCheckoutRevision(secondDeathHead)})
	f.reconcile("retry the actual ended process while its checkout is obstructed")
	failed, c := f.latest(), f.persisted()
	if failed.Launch != 3 || failed.RecoveryNotice != f.notice || failed.EndedAt == nil ||
		failed.ProcessGeneration != 0 || failed.ProcessLocator != nil || failed.Session != "" ||
		c.Pending == nil || c.Pending.ID != f.notice || c.Locator != nil || f.starts() != starts+1 ||
		!slices.Equal(f.client.retired, []uint64{1, 2, 3}) {
		t.Fatalf("the obstructed reservation did not end with no process and preserve the same notice: launch=%+v claim=%+v retirements=%v",
			failed, c, f.client.retired)
	}
	ended, err := f.st.ReadTaskLaunch(f.ctx, f.second.TaskLaunch, f.team)
	if err != nil || ended.EndedAt == nil || !ended.EndedAt.Equal(f.dead.ProcessEnded.At) ||
		ended.ProcessGeneration != f.dead.Generation || ended.ProcessLocator == nil ||
		ended.ProcessLocator.Incarnation != f.dead.ProcessEnded.Incarnation {
		t.Fatalf("the failed reservation changed the original process end: %+v (%v)", ended, err)
	}

	f.markRecovery(f.notice + "-other")
	f.reconcile("leave a reservation whose prior end names a different notice unstarted")
	held := f.latest()
	if held.Launch != 4 || held.ProcessGeneration != 0 || held.ProcessLocator != nil || f.starts() != starts+1 {
		t.Fatalf("a foreign notice started process %+v (%d calls)", held, f.starts()-starts)
	}

	f.markRecovery(f.notice)
	f.reconcile("recover the exact notice once the checkout can reopen")
	replacement, current := f.latest(), f.persisted()
	if replacement.Launch != 4 || replacement.BindingID != held.BindingID || replacement.RecoveryNotice != f.notice ||
		replacement.ProcessGeneration <= c.Generation || replacement.ProcessLocator == nil || f.starts() != starts+2 ||
		current.Pending == nil || current.Pending.ID != f.notice {
		t.Fatalf("launch four failed to use the original recovery notice: launch=%+v generation=%d pending=%+v starts=%d",
			replacement, current.Generation, current.Pending, f.starts()-starts)
	}
}

func TestSandboxTaskRecoversItsNoticeAfterAnObservedCheckoutMismatch(t *testing.T) {
	testTaskRecoversItsNoticeAfterAnObservedCheckoutMismatch(t, sandboxTaskRun)
}

// testTaskRecoversItsNoticeAfterAnObservedCheckoutMismatch has the recovery process of a task start at
// its place under a launcher, lose its checkout there, and pass the claim's recovery notice on to the
// next launch, once its exact process end is restored.
func testTaskRecoversItsNoticeAfterAnObservedCheckoutMismatch(t *testing.T, place taskRunPlace) {
	t.Helper()
	t.Parallel()
	for _, fromProbe := range []bool{false, true} {
		name := "claim process end"
		if fromProbe {
			name = "launch process observation"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newSecondDeathRepair(t, func(_ *issueRig, builder *specs) {
				builder.runtimeName = place.name
			})
			f.rig.sup.deps.Runtime = place.runtime(f.rig.rt)
			f.rig.rt.ScriptResume(fake.SpawnResult{Err: runtime.ErrSessionFileMissing})
			loc := func(generation uint64) runtime.Locator {
				return place.at(f.second.Claim, f.dead.Role, generation)
			}
			spawns := f.spawns()
			scriptPreparedSandboxSpawn(f.rig.rt, loc(f.dead.Generation+1))
			f.reconcile("spawn the recovery replacement before the launcher opens its checkout")
			spawned, live := f.latest(), f.persisted()
			if f.spawns() != spawns+1 || spawned.Launch != 3 || spawned.ProcessLocator == nil ||
				spawned.ProcessGeneration <= f.dead.Generation || !reflect.DeepEqual(*spawned.ProcessLocator, loc(spawned.ProcessGeneration)) ||
				spawned.Session != "" || spawned.RecoveryNotice != f.notice || live.State != supervise.StateLaunching {
				t.Fatalf("expected a new, unregistered process in %s under the standalone notice, got launch %+v, state %s", place.says, spawned, live.State)
			}
			start := f.rig.rt.CallsOf("Spawn")[spawns].Spec
			if start.TaskWorktree == nil || start.TaskWorktree.Name == "" || start.TaskWorktree.Revision != secondDeathHead {
				t.Fatalf("the start issued in %s has worktree %+v, want an assignment at %s", place.says, start.TaskWorktree, secondDeathHead)
			}
			f.snapshot.Attempts[0].Launches[1].Retired = true
			f.snapshot.Attempts[0].Launches = append(f.snapshot.Attempts[0].Launches, dispatch.WorkflowLaunch{
				Number: spawned.Launch, Placement: &f.client.placement,
			})
			f.clock.advance(time.Second)
			death := runtime.Observation{
				Kind: runtime.Gone, Locator: *spawned.ProcessLocator, At: f.clock.Now(),
				Cause: runtime.DeathCause{Kind: runtime.DeathMissingCheckout},
			}
			stale := death
			stale.Locator = loc(spawned.ProcessGeneration - 1)
			if err := f.m.Handle(f.ctx, supervise.RuntimeObservation{Observation: stale}); err != nil {
				t.Fatal(err)
			}
			if current := f.persisted(); !current.ProcessEndedAt().IsZero() || current.Budgets != live.Budgets {
				t.Fatalf("a stale checkout exit affected the live generation: end=%+v budget=%+v", current.ProcessEnded, current.Budgets)
			}
			if err := f.m.Handle(f.ctx, supervise.RuntimeObservation{Observation: death}); err != nil {
				t.Fatal(err)
			}
			queued := f.persisted()
			if queued.State != supervise.StateQueued || queued.EndedWork.Death != runtime.DeathMissingCheckout ||
				queued.ProcessEndedAt().IsZero() || queued.Budgets.LaunchFailures != live.Budgets.LaunchFailures+1 ||
				queued.Budgets.Deaths != live.Budgets.Deaths || queued.Pending == nil || queued.Pending.ID != f.notice {
				t.Fatalf("checkout exit did not charge one launch failure and retain the notice: state=%s end=%+v budgets=%+v pending=%+v",
					queued.State, queued.ProcessEnded, queued.Budgets, queued.Pending)
			}
			if fromProbe {
				foreign := death
				foreign.Locator = runElsewhere(death.Locator)
				err := f.w.recordObservedTaskLaunchExit(f.ctx, spawned, foreign)
				if err == nil {
					t.Errorf("the checkout observation in %s was accepted for the process in %s", foreign.Locator.Label(), place.says)
				} else if !errors.Is(err, store.ErrTaskCustodyChanged) {
					t.Fatal(err)
				} else if err := f.w.recordObservedTaskLaunchExit(f.ctx, spawned, death); err != nil {
					t.Fatal(err)
				}
			}
			f.markRecovery(f.notice + "-other")
			f.reconcile("refuse a checkout end held for a different notice")
			ended, err := f.st.ReadTaskLaunch(f.ctx, spawned.TaskLaunch, spawned.TeamRun)
			if err != nil {
				t.Fatal(err)
			}
			held := f.latest()
			if ended.TaskLaunch != spawned.TaskLaunch || ended.TaskLaunchProof != spawned.TaskLaunchProof ||
				ended.Claim != spawned.Claim || ended.EndedAt == nil || ended.EndedAt.UnixMicro() != death.At.UnixMicro() ||
				ended.ProcessGeneration != 0 || ended.Session != "" || !reflect.DeepEqual(ended.ProcessLocator, spawned.ProcessLocator) {
				t.Fatalf("checkout end lost the launch identity or its process locator: %+v", ended)
			}
			if held.Launch != 4 || f.client.confirms[4] != 0 || f.spawns() != spawns+1 {
				t.Fatalf("a different recovery notice reached confirmation or spawn: launch=%+v confirms=%d", held, f.client.confirms[4])
			}
			f.markRecovery(f.notice)
			foreign := runElsewhere(loc(spawned.ProcessGeneration))
			if _, err := f.st.Pool().Exec(f.ctx, `update task_agent_launches set process_locator = $2 where binding_id = $1`,
				ended.BindingID, foreign); err != nil {
				t.Fatal(err)
			}
			if err := f.st.MarkTaskRecoveryNotice(f.ctx, held, f.notice); !errors.Is(err, store.ErrTaskCustodyChanged) {
				t.Fatalf("the store accepted a foreign process locator: %v", err)
			}
			f.reconcile("refuse a process in another pod or actor even when its notice matches")
			if f.client.confirms[4] != 0 || f.spawns() != spawns+1 {
				t.Fatal("a foreign process reached confirmation or spawn")
			}
			if _, err := f.st.Pool().Exec(f.ctx, `update task_agent_launches set process_locator = $2 where binding_id = $1`,
				ended.BindingID, ended.ProcessLocator); err != nil {
				t.Fatal(err)
			}
			scriptPreparedSandboxSpawn(f.rig.rt, loc(spawned.ProcessGeneration+1))
			f.t.Logf("launch %d recorded its exact locator in %s and retired as %s while holding %s", spawned.Launch, place.says, report.CheckoutMismatch, f.notice)
			f.reconcile("the exact checkout is restored and its recovery notice can continue")
			next, current := f.latest(), f.persisted()
			if next.Launch != 4 || next.BindingID != held.BindingID || next.TeamRun != spawned.TeamRun ||
				next.Claim != spawned.Claim || next.RecoveryNotice != f.notice || next.ProcessGeneration != spawned.ProcessGeneration+1 ||
				next.ProcessLocator == nil || f.client.confirms[4] != 3 || f.spawns() != spawns+2 ||
				current.Pending == nil || current.Pending.ID != f.notice || current.Budgets != queued.Budgets ||
				!slices.Equal(f.client.retired, []uint64{1, 2, 3}) {
				t.Fatalf("expected the exact recovery notice to start again after one typed checkout failure: launch=%+v confirms=%d spawns=%d pending=%+v retires=%v",
					next, f.client.confirms[4], f.spawns()-spawns, current.Pending, f.client.retired)
			}
		})
	}
}

func TestRevisionlessSandboxTaskRecoversItsNoticeAfterCheckoutMismatch(t *testing.T) {
	t.Parallel()
	t.Run("typed retirement", func(t *testing.T) {
		testRevisionlessSandboxNoticeRecovery(t, false, nil, nil, 0)
	})
	t.Run("ordinary retirement fallback", func(t *testing.T) {
		retireErr := errors.New("ordinary retirement temporarily unavailable")
		testRevisionlessSandboxNoticeRecovery(t, true, retireErr, retireErr, 0)
	})
	t.Run("ordinary retirement conflict", func(t *testing.T) {
		conflict := &dispatch.Error{Status: http.StatusConflict, Code: "RUN_REPORT_CONFLICT"}
		testRevisionlessSandboxNoticeRecovery(t, true, conflict, nil, 1)
	})
}

func testRevisionlessSandboxNoticeRecovery(t *testing.T, fallback bool, retireErr, wantErr error, wantReads int) {
	t.Helper()
	f := newSecondDeathRepair(t, func(_ *issueRig, builder *specs) {
		builder.runtimeName = "kubernetes"
	})
	f.rig.sup.deps.Runtime = &assignedTaskPodRuntime{productionPodRuntime{Runtime: f.rig.rt}}
	f.snapshot.PullRequests[0].Head = ""
	placement := report.Placement{Workspace: "worktree", PlaceKey: claim.TaskBranch(custodyTestIssue, secondDeathTask),
		Repository: secondDeathRepo, PullRequest: secondDeathPull}
	f.client.placement = placement
	attempt := &f.snapshot.Attempts[0]
	attempt.Task, attempt.PlanID = secondDeathTask, bootStoreImportID
	attempt.Launches[1].Placement = &placement
	recordSealedTaskWorkspaceImport(t, f.st, legacyTaskWorkflow{}, dispatch.TaskWorkflowImport{
		ID: bootStoreImportID, Plan: &dispatch.TaskImportPlan{WorkflowPlan: dispatch.WorkflowPlan{ID: bootStoreImportID, Generation: 1}},
		Attempts: []dispatch.TaskImportAttempt{{ID: attempt.ID, Task: attempt.Task, TeamRun: f.team, Current: true,
			Launches: []dispatch.TaskImportLaunch{{BindingID: f.second.BindingID, WorkflowLaunch: attempt.Launches[1]}}}},
	})
	loc := func(generation uint64) runtime.Locator {
		const pod = "retained-copy-pod"
		return runtime.Locator{Claim: f.second.Claim, Runtime: runtime.RuntimeSandbox,
			Incarnation: runtime.SandboxIncarnation(pod, generation),
			Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "issue-sandbox", PodUID: pod,
				Container: runtime.IssuePodContainer, Generation: generation}}
	}
	f.rig.rt.ScriptResume(fake.SpawnResult{Err: runtime.ErrSessionFileMissing})
	scriptPreparedSandboxSpawn(f.rig.rt, loc(f.dead.Generation+1))
	spawns := f.spawns()
	f.reconcile("start the replacement on its recorded revisionless Sandbox worktree")
	started, live := f.latest(), f.persisted()
	if started.Launch != 3 || started.ProcessLocator == nil || started.Session != "" ||
		started.RecoveryNotice != f.notice || f.spawns() != spawns+1 {
		t.Fatalf("the revisionless recovery replacement did not reach a process: %+v", started)
	}
	attempt.Launches[1].Retired = true
	attempt.Launches = append(attempt.Launches, dispatch.WorkflowLaunch{Number: started.Launch, Placement: &placement})
	f.clock.advance(time.Second)
	if err := f.m.Handle(f.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Kind: runtime.Gone, Locator: *started.ProcessLocator, At: f.clock.Now(),
		Cause: runtime.DeathCause{Kind: runtime.DeathMissingCheckout},
	}}); err != nil {
		t.Fatal(err)
	}
	f.snapshot.Tasks = []dispatch.WorkflowTaskSlot{f.slot}
	server := &retainedCheckoutRetirementDispatch{
		repairDispatch: f.client, t: t, launch: started, snapshot: f.snapshot, fallback: fallback,
	}
	f.w.dispatch = server
	queued := f.persisted()
	if endNotice(queued) != f.notice || queued.Budgets.LaunchFailures != live.Budgets.LaunchFailures+1 ||
		queued.Budgets.Deaths != live.Budgets.Deaths {
		t.Fatalf("the checkout exit did not retain notice %q and charge one launch failure: notice=%q budget=%+v",
			f.notice, endNotice(queued), queued.Budgets)
	}
	wantCalls, wantOrdinaryCalls := 1, 0
	if fallback {
		server.retireErr = retireErr
		err := f.w.launchSelectedTask(f.ctx, f.snapshot, f.slot)
		if server.ordinaryCalls != 1 || server.reads != wantReads || !errors.Is(err, wantErr) {
			t.Fatalf("ordinary retirement after the typed conflict: calls=%d issue reads=%d error=%v, want one call, %d reads and %v",
				server.ordinaryCalls, server.reads, err, wantReads, wantErr)
		}
		ended, held := f.latest(), f.persisted()
		if ended.TaskLaunch != started.TaskLaunch || ended.TaskLaunchProof != started.TaskLaunchProof ||
			ended.ProcessGeneration != 0 || !reflect.DeepEqual(ended.ProcessLocator, started.ProcessLocator) ||
			ended.EndedAt == nil || endNotice(held) != f.notice || held.Budgets != queued.Budgets ||
			f.spawns() != spawns+1 || server.calls != 1 || !slices.Equal(f.client.retired, []uint64{1, 2}) {
			t.Fatalf("the failed fallback changed the retained custody or charged an extra retry: end=%+v budget=%+v notice=%q",
				ended, held.Budgets, endNotice(held))
		}
		server.retireErr = nil
		wantCalls, wantOrdinaryCalls = 2, 2
	}
	scriptPreparedSandboxSpawn(f.rig.rt, loc(started.ProcessGeneration+1))
	f.reconcile("continue the same task after retirement succeeds")
	next, current := f.latest(), f.persisted()
	if next.Launch != 4 || next.TeamRun != started.TeamRun || next.Claim != started.Claim ||
		next.RecoveryNotice != f.notice || next.ProcessGeneration != started.ProcessGeneration+1 ||
		next.ProcessLocator == nil || f.client.confirms[4] != 3 || f.spawns() != spawns+2 || server.calls != wantCalls ||
		server.ordinaryCalls != wantOrdinaryCalls || server.reads != wantReads ||
		!slices.Equal(f.client.retired, []uint64{1, 2, 3}) || endNotice(current) != f.notice || current.Budgets != queued.Budgets {
		t.Fatalf("retirement did not reopen the same task: next=%+v confirmations=%d spawns=%d budget=%+v notice=%q retirements=%d/%d issue reads=%d",
			next, f.client.confirms[4], f.spawns()-spawns, current.Budgets, endNotice(current), server.calls, server.ordinaryCalls, server.reads)
	}
	for _, call := range f.rig.rt.CallsOf("Spawn")[spawns:] {
		if worktree := call.Spec.TaskWorktree; worktree == nil || worktree.Name != placement.PlaceKey || worktree.Revision != "" {
			t.Fatalf("generation %d got worktree %+v, want the retained revisionless copy %+v", call.Spec.Generation, worktree, placement)
		}
	}
	conn := fake.NewConn()
	f.rig.conns.Register(next.Claim, conn)
	f.rig.sayReady(next.Claim, f.m)
	f.m.Wait()
	if prompts := conn.Prompts(); len(prompts) != 1 || prompts[0].DeliveryID != f.notice {
		t.Fatalf("the replacement received %+v, want the original notice %q once", prompts, f.notice)
	}
}

func scriptPreparedSandboxSpawn(rt *fake.Runtime, loc runtime.Locator) {
	rt.OnSpawn = func(ctx context.Context) error {
		calls := rt.CallsOf("Spawn")
		prepare := calls[len(calls)-1].Spec.PrepareTaskPodStart
		if prepare == nil {
			return errors.New("the Sandbox start did not ask for task preparation")
		}
		if err := prepare(ctx, loc); err != nil {
			return errors.Join(runtime.ErrTaskPreparation, err)
		}
		rt.ScriptSpawn(fake.SpawnResult{Locator: loc})
		return nil
	}
}

func endNotice(c supervise.Claim) string {
	if c.Pending == nil || !c.Pending.Relaunch() || c.Pending.TaskLaunch != nil {
		return ""
	}
	return c.Pending.ID
}

type retainedCheckoutRetirementDispatch struct {
	*repairDispatch
	t             *testing.T
	launch        store.SavedTaskLaunch
	snapshot      dispatch.WorkflowSnapshot
	fallback      bool
	retireErr     error
	calls         int
	ordinaryCalls int
	reads         int
}

func (d *retainedCheckoutRetirementDispatch) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	if issue != d.snapshot.Issue {
		return dispatch.WorkflowSnapshot{}, fmt.Errorf("read workflow of %s, want %s", issue, d.snapshot.Issue)
	}
	d.reads++
	return d.snapshot, nil
}

func (d *retainedCheckoutRetirementDispatch) EndTaskCheckoutMismatch(ctx context.Context, key claim.TaskLaunch, proof claim.TaskLaunchProof) (report.Retirement, error) {
	d.calls++
	confirmed := d.confirmed[key.Launch]
	if key != d.launch.TaskLaunch || proof != d.launch.TaskLaunchProof || confirmed.BindingID != proof.BindingID ||
		confirmed.TeamRun != proof.TeamRun || confirmed.Session != "" || confirmed.Revision != "" {
		return report.Retirement{}, errors.New("checkout retirement did not use the exact revisionless confirmation")
	}
	if !d.fallback {
		return d.repairDispatch.EndTaskCheckoutMismatch(ctx, key, proof)
	}
	return report.Retirement{}, &dispatch.Error{Status: http.StatusConflict, Code: "RUN_REPORT_CONFLICT"}
}

func (d *retainedCheckoutRetirementDispatch) RetireReportLaunch(ctx context.Context, issue, attempt string, number uint64) (report.Retirement, error) {
	d.ordinaryCalls++
	if !d.fallback {
		d.t.Fatalf("ordinary retirement was called for launch %d after typed retirement was accepted", number)
	}
	key := d.launch.TaskLaunch
	if issue != key.Issue || attempt != key.Attempt || number != key.Launch {
		return d.repairDispatch.RetireReportLaunch(ctx, issue, attempt, number)
	}
	if d.retireErr != nil {
		return report.Retirement{}, d.retireErr
	}
	_, err := d.repairDispatch.EndTaskCheckoutMismatch(ctx, key, d.launch.TaskLaunchProof)
	return report.Retirement{}, err
}

func (d *repairDispatch) EndTaskCheckoutMismatch(ctx context.Context, key claim.TaskLaunch, proof claim.TaskLaunchProof) (report.Retirement, error) {
	saved, err := d.store.ReadTaskLaunch(ctx, key, proof.TeamRun)
	if err != nil {
		return report.Retirement{}, err
	}
	if saved.TaskLaunchProof != proof || saved.EndedAt == nil || saved.ProcessGeneration != 0 || saved.Session != "" {
		return report.Retirement{}, errors.New("the reported checkout mismatch has no matching pre-session end")
	}
	if !slices.Contains(d.retired, key.Launch) {
		d.retired = append(d.retired, key.Launch)
	}
	return report.Retirement{Result: report.CheckoutMismatch}, nil
}
