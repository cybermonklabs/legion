package daemon

// The released daemon starts nothing. Each gate the project release's
// mark is read by is driven here twice, the mark held and the mark clear, over the same act: the
// launch check every machine launch makes, the runtime refusal a launch that raced the mark meets,
// the task a turn's end would hand, the periodic work, and the outbox. The mark is set directly:
// the release that sets it is projectrelease.go's, which project_release_rig_test.go runs.
//
// The delivery, the notice and the backstop that come due during the release are held here at the
// unit level: each waits in the database while the mark holds and acts in a daemon whose mark is
// clear, which is the next process. That the next boot's starts come before them is the rig's to
// show, with a whole boot (project_move_test.go).

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func releasedMark(t *testing.T) *projectRelease {
	t.Helper()
	release := &projectRelease{}
	if !release.mark() {
		t.Fatal("a fresh mark was already set")
	}
	return release
}

func isReleaseRefusal(err error) bool {
	return errors.Is(err, wait.ErrWaiting) && strings.Contains(err.Error(), api.ProjectReleaseHeldSentence)
}

func TestProjectReleaseHoldsEveryLaunchCheck(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		claim supervise.Claim
	}{
		{"an issue's claim", supervise.Claim{Token: "legion-legion-legion-208-implementer", Project: "legion", Tree: "LEGION-208",
			Issue: "LEGION-208", Role: claim.RoleImplementer, State: supervise.StateQueued}},
		{"the project's controller", supervise.Claim{Token: claim.ControllerToken("legion"), Project: "legion",
			Role: claim.RoleController, State: supervise.StateQueued}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			release := releasedMark(t)
			behind := &outboxClaimStore{}
			gated := gateLaunch(behind, release, nil)
			if _, err := gated.AdmitClaim(ctx, tc.claim); !isReleaseRefusal(err) {
				t.Fatalf("AdmitClaim while released = %v, want the release's wait", err)
			}
			if err := gated.CheckLaunch(ctx, tc.claim); !isReleaseRefusal(err) {
				t.Fatalf("CheckLaunch while released = %v, want the release's wait", err)
			}
			if len(behind.claims) != 0 {
				t.Fatalf("the store behind the refused admission holds %v, want nothing", behind.claims)
			}
			release.unmark()
			if _, err := gated.AdmitClaim(ctx, tc.claim); err != nil {
				t.Fatalf("AdmitClaim with the mark clear = %v, want the store's admission", err)
			}
			if err := gated.CheckLaunch(ctx, tc.claim); err != nil {
				t.Fatalf("CheckLaunch with the mark clear = %v, want the store's check", err)
			}
			if _, ok := behind.claims[tc.claim.Token]; !ok {
				t.Fatal("the admission with the mark clear did not reach the store")
			}
		})
	}

	t.Run("a test's own refusal still runs behind the mark", func(t *testing.T) {
		asked := 0
		gated := gateLaunch(&outboxClaimStore{}, &projectRelease{}, func(context.Context, supervise.Claim) error {
			asked++
			return errors.New("refused by the test")
		})
		if err := gated.CheckLaunch(context.Background(), supervise.Claim{Token: "legion-legion-legion-208-tester"}); err == nil || asked != 1 {
			t.Fatalf("CheckLaunch with the mark clear = %v after %d asks, want the test's refusal once", err, asked)
		}
	})

	t.Run("a spawn the mark refuses launches nothing", func(t *testing.T) {
		sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
		release := &projectRelease{}
		sup.deps.Store = gateLaunch(&outboxClaimStore{}, release, nil)
		token := mustClaimToken(t, "LEGION-208", claim.RoleArchitect)
		m, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208",
			Issue: "LEGION-208", Role: claim.RoleArchitect, State: supervise.StateQueued}, "")
		if err != nil {
			t.Fatal(err)
		}
		release.mark()
		if err := m.Handle(context.Background(), supervise.RequestSpawn{Claim: token}); !isReleaseRefusal(err) {
			t.Fatalf("spawn while released = %v, want the release's wait", err)
		}
		if got := m.Claim(); got.State != supervise.StateQueued || len(rt.CallsOf("Spawn")) != 0 {
			t.Fatalf("after the refused spawn the claim is %s with %d spawns, want queued and none", got.State, len(rt.CallsOf("Spawn")))
		}
		release.unmark()
		if err := m.Handle(context.Background(), supervise.RequestSpawn{Claim: token}); err != nil {
			t.Fatalf("spawn with the mark clear: %v", err)
		}
		if spawns := len(rt.CallsOf("Spawn")); spawns != 1 {
			t.Fatalf("spawns with the mark clear = %d, want 1", spawns)
		}
	})

	t.Run("a death's relaunch the mark refuses starts nothing and is charged nothing", func(t *testing.T) {
		sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
		release := &projectRelease{}
		sup.deps.Store = gateLaunch(&outboxClaimStore{}, release, nil)
		token := launchedClaim(t, sup, "LEGION-208", "LEGION-208", claim.RoleArchitect)
		m, _ := sup.Machine(token)
		loc := *m.Claim().Locator
		release.mark()
		_ = m.Handle(context.Background(), supervise.RuntimeObservation{Observation: runtime.Observation{Locator: loc, Kind: runtime.Gone}})
		if got := m.Claim(); got.Budgets.LaunchFailures != 0 || len(resumesOf(rt, token)) != 0 {
			t.Fatalf("after the refused relaunch the claim holds %d launch failures and %d resumes, want none of either",
				got.Budgets.LaunchFailures, len(resumesOf(rt, token)))
		}
	})
}

// A launch that passed the launch check just before the mark was set meets it at the runtime
// (runtime.ErrProjectReleased): that refusal charges no launch failure, and the claim waits to be
// launched again, its process recorded nowhere. The decision answers the refusal marked routine
// (wait.OnlyRoutine) and still no wait (wait.ErrWaiting). Any other refusal of the runtime is
// charged, so what this reads is the sentinel's.
func TestProjectReleaseRuntimeRefusalChargesNoLaunchFailure(t *testing.T) {
	t.Parallel()
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	ctx := context.Background()
	create := func(role claim.Role) *supervise.Machine {
		t.Helper()
		m, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: mustClaimToken(t, "LEGION-208", role), Project: "legion",
			Tree: "LEGION-208", Issue: "LEGION-208", Role: role, State: supervise.StateQueued}, "")
		if err != nil {
			t.Fatal(err)
		}
		return m
	}

	t.Run("the release's refusal", func(t *testing.T) {
		m := create(claim.RoleArchitect)
		rt.ScriptSpawn(fake.SpawnResult{Err: fmt.Errorf("sandbox runtime: create sandbox: %w", runtime.ErrProjectReleased)})
		err := m.Handle(ctx, supervise.RequestSpawn{Claim: m.Claim().Token})
		if !wait.OnlyRoutine(err) || errors.Is(err, wait.ErrWaiting) || !errors.Is(err, runtime.ErrProjectReleased) {
			t.Fatalf("the spawn the runtime refused for the release answered %v (routine %t, a wait %t), want the release's refusal marked routine and no wait",
				err, wait.OnlyRoutine(err), errors.Is(err, wait.ErrWaiting))
		}
		got := m.Claim()
		if got.Budgets.LaunchFailures != 0 || got.State != supervise.StateLaunching || got.Locator != nil {
			t.Fatalf("after the release's refusal the claim is %s on %v with %d launch failures, want launching, no process and none charged",
				got.State, got.Locator, got.Budgets.LaunchFailures)
		}
		if !strings.Contains(got.LastStartFailure, runtime.ErrProjectReleased.Error()) {
			t.Fatalf("the claim's last start failure is %q, want the release's refusal named", got.LastStartFailure)
		}
	})

	t.Run("any other refusal is charged", func(t *testing.T) {
		m := create(claim.RoleTester)
		refused := fake.SpawnResult{Err: errors.New("the runtime refused the launch")}
		rt.ScriptSpawn(refused, refused)
		_ = m.Handle(ctx, supervise.RequestSpawn{Claim: m.Claim().Token})
		if got := m.Claim(); got.Budgets.LaunchFailures == 0 {
			t.Fatalf("after an ordinary refusal the claim is %s with no launch failure charged, want it charged", got.State)
		}
	})
}

func TestProjectReleaseHandsNoTaskWhenATurnEnds(t *testing.T) {
	t.Parallel()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	release := &projectRelease{}
	sup.deps.ProjectReleaseHolds = release.held
	release.unmarked = sup.sendHeldTasks
	ctx := context.Background()
	token := launchedClaim(t, sup, "LEGION-208", "LEGION-208", claim.RoleArchitect)
	m, _ := sup.Machine(token)
	registered, _ := sup.deps.Conns.Conn(token)
	conn := registered.(*fake.Conn)
	if err := m.Handle(ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
		t.Fatalf("start the turn: %v", err)
	}
	release.mark()
	if err := m.Handle(ctx, supervise.RequestDeliver{Claim: token, Task: "Carry on with the tree."}); err != nil {
		t.Fatalf("deliver during the turn: %v", err)
	}

	t.Run("the turn's end hands no task while the release holds", func(t *testing.T) {
		if err := m.Handle(ctx, supervise.StreamTurnEnd{Claim: token}); err != nil {
			t.Fatalf("end the turn: %v", err)
		}
		m.Wait()
		if prompts := conn.Prompts(); len(prompts) != 0 {
			t.Fatalf("the role was sent %d prompts while the release holds, want none", len(prompts))
		}
		if got := m.Claim(); got.State != supervise.StateIdle || got.Pending == nil || got.Pending.Task != "Carry on with the tree." {
			t.Fatalf("after the turn's end the claim is %s holding %+v, want it idle with the task still pending", got.State, got.Pending)
		}
	})

	t.Run("a failed commit's unmark sends the task the machine held", func(t *testing.T) {
		release.unmark()
		testwait.Eventually(t, "the held task sent once the mark is cleared", func() bool {
			return len(conn.Prompts()) == 1
		})
		if prompt := conn.Prompts()[0]; !strings.Contains(prompt.Message, "Carry on with the tree.") {
			t.Fatalf("the role was sent %q, want the task it held", prompt.Message)
		}
	})
}

func TestProjectReleaseHoldsThePeriodicWork(t *testing.T) {
	t.Parallel()
	t.Run("the sweep", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		sup := newSupervisor(context.Background(), outboxTreeStore(t, pool), "legion", "LEGION", t.TempDir(), quietLogger())
		t.Cleanup(sup.stop)
		rt := fake.NewRuntime()
		release := releasedMark(t)
		s := &supervision{log: quietLogger(), plan: plan{clock: stillClock{}, project: "legion", orphanSweep: time.Hour, release: release},
			runtime: rt, supervisor: sup, refreshGate: supervise.NewRefreshGate(0)}
		s.sweepOnce(context.Background())
		if calls := rt.CallsOf("ReconcileOrphans"); len(calls) != 0 {
			t.Fatalf("the sweep reconciled orphans %d times while the release holds, want never", len(calls))
		}
		release.unmark()
		s.sweepOnce(context.Background())
		if calls := rt.CallsOf("ReconcileOrphans"); len(calls) != 1 {
			t.Fatalf("the sweep reconciled orphans %d times with the mark clear, want once", len(calls))
		}
	})

	// The pod-update scheduler runs apart from the sweep: neither its ask-only pass
	// (settlePodUpdateAsks) nor its walk asks a role of a round open over its pod while the release
	// holds, since the release asks the pod's roles itself, under its own round. The first pass
	// after the mark is clear asks it. Either pass without its read of the mark asks the
	// implementer while the release holds.
	t.Run("the pod-update scheduler", func(t *testing.T) {
		rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
		release := &projectRelease{}
		rig.s.plan.release = release
		rig.drifts(podUpdateDrift)
		rig.tick()
		rig.awaitRound(claim.RoleImplementer, podUpdateRound)
		if rows := rig.rows(record.OutboxKindUpdateAsk); len(rows) != 0 {
			t.Fatalf("the walk that opened the round asked %d time(s), want none before a walk reads the round recorded", len(rows))
		}

		release.mark()
		for range 2 {
			rig.s.settlePodUpdateAsks(rig.ctx, rig.snapshot())
			rig.tick()
		}
		if rows := rig.rows(record.OutboxKindUpdateAsk); len(rows) != 0 {
			t.Fatalf("the scheduler enqueued %d ask(s) of the open round while the release holds, want none", len(rows))
		}

		release.unmark()
		rig.s.settlePodUpdateAsks(rig.ctx, rig.snapshot())
		if rows := rig.rows(record.OutboxKindUpdateAsk); len(rows) != 1 {
			t.Fatalf("the ask-only pass after the mark cleared enqueued %d ask(s), want one", len(rows))
		}
	})

	t.Run("the relaunch of the unfinished launches", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		ctx, cancel := context.WithCancel(context.Background())
		sup := newSupervisor(ctx, outboxTreeStore(t, pool), "legion", "LEGION", t.TempDir(), quietLogger())
		sup.deps.Clock = stillClock{}
		rt := fake.NewRuntime()
		release := releasedMark(t)
		s := &supervision{log: quietLogger(), plan: plan{clock: stillClock{}, project: "legion", orphanSweep: 5 * time.Millisecond, release: release},
			runtime: rt, supervisor: sup, refreshGate: supervise.NewRefreshGate(0)}
		t.Cleanup(func() {
			cancel()
			s.wg.Wait()
			sup.stop()
		})
		s.relaunchUnfinished([]claim.Token{mustClaimToken(t, "LEGION-208", claim.RoleTester)}, nil, false)
		time.Sleep(100 * time.Millisecond)
		if calls := rt.CallsOf("ReconcileOrphans"); len(calls) != 0 {
			t.Fatalf("the relaunch reconciled the boot's orphans %d times while the release holds, want never", len(calls))
		}
		release.unmark()
		testwait.Eventually(t, "the relaunch's tick with the mark clear", func() bool {
			return len(rt.CallsOf("ReconcileOrphans")) > 0
		})
	})

	t.Run("the idle and unowned ticks", func(t *testing.T) {
		w, _, logged := wakeRuntime(t)
		w.releaseMark = releasedMark(t)
		w.idlePass(context.Background())
		if strings.Contains(logged.String(), "idle release") || strings.Contains(logged.String(), "unowned release") {
			t.Fatalf("the idle tick decided pods while the release holds; it logged %q", logged)
		}
		w.releaseMark.unmark()
		w.idlePass(context.Background())
		if !strings.Contains(logged.String(), "has not once reported itself ready") {
			t.Fatalf("the idle tick with the mark clear logged %q, want it to have read the listener's report", logged)
		}
	})

	t.Run("the controller keeper", func(t *testing.T) {
		sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
		keeper := newControllerKeeper(context.Background(), sup, "legion", time.Minute, 0, quietLogger())
		keeper.release = releasedMark(t)
		if err := keeper.keep(); err != nil {
			t.Fatalf("keep while the release holds: %v", err)
		}
		if _, ok := sup.Machine(claim.ControllerToken("legion")); ok || len(rt.CallsOf("Spawn")) != 0 {
			t.Fatalf("the keeper created the controller's claim (%t) and spawned %d times while the release holds, want neither",
				ok, len(rt.CallsOf("Spawn")))
		}
		keeper.release.unmark()
		if err := keeper.keep(); err != nil {
			t.Fatalf("keep with the mark clear: %v", err)
		}
		if _, ok := sup.Machine(claim.ControllerToken("legion")); !ok || len(rt.CallsOf("Spawn")) != 1 {
			t.Fatalf("with the mark clear the keeper created the claim (%t) and spawned %d times, want it created and spawned once",
				ok, len(rt.CallsOf("Spawn")))
		}
	})
}

// Every outbox row that would start or prompt a role waits while the release holds, and every other
// kind runs (record.HeldByProjectRelease). Every kind of every lane is named here, so a kind added
// to the outbox without a decision for the release fails this test, and so is every supervise op
// (record.SuperviseOps), so an op added without one fails it too: a
// project pause's `pause_stop` and a stopped task's `step_stop` (stops, which run), the retirement
// of a stopped phase's task (`retire_task`) and of an ended look's task (`retire_look`), which run:
// each writes the claim's record alone, since the machine hands no claim anything while the
// release holds, the launch the pause owes a role
// it stopped, a start queued for news of the approved design alone and the two starts of a retro
// after a close, its agent's and its tree root's architect's wake for its finding (starts, which
// wait) among them, and the pause's two notices to the controller, which wait as every controller
// notice of a wake or an escalation does, while an alert-class controller notice (worker-stalled,
// stall-stopped) runs: it goes to the deployment's alert route and prompts no role. The bound of a
// retro after a close (retro_bound) runs, as a pause lets it run: it
// ends a retro nobody reported and starts no turn. The end of a parent's worker's phase
// (phase_ended) waits, as a hook's prompt does: it tells a role and wakes a released one, and so
// does the review round cap's prompt (cap_prompt), a kept role message as the other two are. So do
// the architect's notice of a run of provider errors and the ask of the update round the
// controller's pod update opens (`pod:<pod uid>`), as every round's ask but the release's own
// does. The reconcile of a tree's news (design_changes), the two reads of Dispatch for a root's
// design-gate basis and for a re-parented root (pending_basis_seed, reparent_seed), the read of an
// issue's checks for its close (close_read), the read of whether a closed issue's work merged
// (merge_read), the read through Dispatch of whether a head seen in merging is a forward merge
// alone (forward_merge_read) and the read of GitHub of whether a merge into the default branch
// holds the change a done issue's production check waits for (stacked_carry_read) run: each tells
// a role only through a start or a notice, which waits, and forward_merge_read records its answer
// and queues nothing. The
// project's three state events run too
// (state_change, state_admission and state_boot): they publish to Dispatch
// what it observes of the daemon and start or prompt no role, and the release's own stops write
// state_change rows, each claim it stops a change of that claim's state, which a held row would
// keep from Dispatch, holding every later state event of the project behind it on the project's
// one state lane. Both shapes of a Dispatch claim's release run (claim_release), the one a claim
// write queues for a session it left behind among them: it
// starts no role, and a claim the release stops keeps its session, so its stop leaves none behind.
// The publish of the project's controller to Dispatch (project_controller_publish), the write of an
// issue's close wait onto its document (close_wait_publish), the GitHub branch of a task of an
// issue's plan (task_branch), the close of open pull requests of tasks of an issue
// (task_pull_requests_close) and the removal of the working copy of a task a later version of the
// plan removed (task_copy_remove) run: none of them starts or prompts a role. So do the open or
// close of the project's outage issue on Dispatch (core_outage) and a point of an obligation the
// workflow core keeps (core_point), which start or prompt no role themselves. The time of a
// worker's declared wait (wait_due) waits: its fact hands the worker the task of its wait's time or
// wakes its released pod for it.
func TestProjectReleaseHoldsEveryOutboxKindThatStartsOrPromptsARole(t *testing.T) {
	t.Parallel()
	const ownRound = "release:7"
	type row struct {
		name    string
		payload record.OutboxPayload
		held    bool
	}
	cases := map[record.OutboxKind][]row{
		record.OutboxKindSupervise: {
			{"a start", record.SuperviseRequest{Op: "start"}, true},
			{"a start queued for news of the approved design alone", record.SuperviseRequest{Op: "start", Phase: phase.Reviewing, News: true}, true},
			{"the launch a project pause owed a role it stopped", record.SuperviseRequest{Op: "start", Pause: 3, WakeKind: pods.WakePause}, true},
			{"the start of a retro's agent after a close", record.SuperviseRequest{Op: "start", RetroRun: 3}, true},
			{"the wake of a root architect for a retro's finding", record.SuperviseRequest{Op: "start", WakeKind: pods.WakeRoleMessage, RetroWake: true}, true},
			{"an idle release's role stop", record.SuperviseRequest{Op: "release"}, true},
			{"a suspend", record.SuperviseRequest{Op: "suspend"}, false},
			{"an issue's close", record.SuperviseRequest{Op: "issue_close"}, false},
			{"a tree's close", record.SuperviseRequest{Op: "tree_close"}, false},
			{"a project pause's role stop", record.SuperviseRequest{Op: "pause_stop", Pause: 3}, false},
			{"a stopped task's step stop", record.SuperviseRequest{Op: "step_stop"}, false},
			{"the retirement of a stopped phase's task", record.SuperviseRequest{Op: "retire_task"}, false},
			{"the retirement of an ended look's task", record.SuperviseRequest{Op: "retire_look"}, false},
		},
		record.OutboxKindUpdateAsk: {
			{"the release's own ask", record.UpdateAsk{Round: ownRound}, false},
			{"a pod update round's ask", record.UpdateAsk{Round: "update:3"}, true},
			{"the ask of the round the controller's pod update opened", record.UpdateAsk{Round: "pod:0f1e2d3c"}, true},
		},
		record.OutboxKindNotice: {
			{"a notice", record.Notice{}, true},
			{"an architect's notice of a run of provider errors", record.Notice{Kind: record.ProviderErrorsNotice, Role: claim.RoleArchitect}, true},
		},
		record.OutboxKindControllerNotice: {
			{"a controller notice", record.ControllerNotice{}, true},
			{"a project-paused notice", record.ControllerNotice{Kind: record.ProjectPausedNotice}, true},
			{"a project-resumed notice", record.ControllerNotice{Kind: record.ProjectResumedNotice}, true},
			{"an architect's escalation", record.ControllerNotice{Kind: record.ArchitectEscalationNotice}, true},
			{"the alert of a stalled worker", record.ControllerNotice{Kind: "worker-stalled"}, false},
			{"the alert of a stall watch that stopped", record.ControllerNotice{Kind: record.StallStoppedNotice}, false},
		},
		record.OutboxKindRoleMessage:       {{"a role message", record.RoleMessage{}, true}},
		record.OutboxKindAgentMessage:      {{"a message to an agent whose claim the daemon released", record.AgentMessage{}, true}},
		record.OutboxKindPhaseEnded:        {{"the end of a parent's worker's phase", record.PhaseEnded{}, true}},
		record.OutboxKindHookPrompt:        {{"a hook's prompt", record.HookPrompt{}, true}},
		record.OutboxKindCapPrompt:         {{"the review round cap's prompt", record.CapPrompt{}, true}},
		record.OutboxKindMergeQueueRead:    {{"a merge-queue read", record.MergeQueueRead{}, true}},
		record.OutboxKindMergeQueueRemoval: {{"a merge-queue removal", record.MergeQueueRemoval{}, true}},
		record.OutboxKindConflictConfirm:   {{"a conflicting head's second read", record.ConflictConfirm{}, true}},
		record.OutboxKindMergeForward:      {{"a merge forward's message", record.MergeForwardMessage{}, true}},
		record.OutboxKindCheckWake:         {{"a check's wake", record.CheckWakeDue{}, true}},
		record.OutboxKindCheckLook:         {{"a check's look", record.CheckLook{}, true}},
		record.OutboxKindCheckBound:        {{"a check's bound", record.CheckBound{}, true}},
		record.OutboxKindWaitDue:           {{"the time of a worker's declared wait", record.WaitDue{}, true}},
		record.OutboxKindIssueBundle:       {{"an idle release's workspace check", record.IssueWorkspaceCheck{}, true}},
		record.OutboxKindIssueRelease:      {{"an idle release's teardown", record.IssueRelease{}, true}},
		record.OutboxKindDispatchStatus:    {{"a status write", record.StatusWrite{}, false}},
		record.OutboxKindDispatchMessage:   {{"a message post", record.MessagePost{}, false}},
		record.OutboxKindClaimRelease: {
			{"a Dispatch claim's release", record.ClaimRelease{}, false},
			{"the release of the Dispatch claim of a session a claim write left behind", record.ClaimRelease{Session: "ses_left"}, false},
		},
		record.OutboxKindGatedStepsPublish:        {{"the gated steps' publish", record.GatedStepsPublish{}, false}},
		record.OutboxKindProjectControllerPublish: {{"the publish of the project's controller", record.ProjectControllerPublish{}, false}},
		record.OutboxKindDesignGatesPublish:       {{"an issue's design gates' publish", record.DesignGatesPublish{}, false}},
		record.OutboxKindRoleHoldersPublish:       {{"an issue's role holders' publish", record.RoleHoldersPublish{}, false}},
		record.OutboxKindCloseWaitPublish:         {{"the write of an issue's close wait onto its document", record.CloseWaitPublish{}, false}},
		record.OutboxKindStepRecord:               {{"a step record's write", record.StepRecord{}, false}},
		record.OutboxKindPlanRecord:               {{"a plan record's write", record.PlanRecord{}, false}},
		record.OutboxKindAttestationRecord:        {{"a verdict written to Dispatch", record.AttestationRecord{}, false}},
		record.OutboxKindIssueSuspend:             {{"a closed issue's pod deleted", record.IssueSuspend{}, false}},
		record.OutboxKindLingerClose:              {{"a linger's close", record.LingerClose{}, false}},
		record.OutboxKindWorkspaceRemove:          {{"a workspace's removal", record.WorkspaceRemove{}, false}},
		record.OutboxKindGateSeed:                 {{"a gate's seed", record.GateSeed{}, false}},
		record.OutboxKindPendingBasisSeed:         {{"a pending basis's seed", record.PendingBasisSeed{}, false}},
		record.OutboxKindReparentSeed:             {{"a re-parented root's seed", record.ReparentSeed{}, false}},
		record.OutboxKindIssueBranch:              {{"an issue's branch", record.IssueBranch{}, false}},
		record.OutboxKindTaskBranch:               {{"the branch of a task of an issue's plan", record.TaskBranch{Generation: 1, Task: "a"}, false}},
		record.OutboxKindTaskPullRequestsClose:    {{"the close of open pull requests of tasks of an issue", record.TaskPullRequestsClose{}, false}},
		record.OutboxKindTaskCopyRemove:           {{"the removal of a removed task's working copy", record.TaskCopyRemove{}, false}},
		record.OutboxKindDesignChanges:            {{"a tree's reconcile of its news of the approved design", record.DesignNewsReconcile{}, false}},
		record.OutboxKindCloseRead:                {{"a read of an issue's checks for its close", record.CloseRead{}, false}},
		record.OutboxKindMergeRead:                {{"a read of whether a closed issue's work merged", record.MergeRead{}, false}},
		record.OutboxKindForwardMergeRead:         {{"a read through Dispatch of whether a head seen in merging is a forward merge alone", record.ForwardMergeRead{}, false}},
		record.OutboxKindPullRequestLinkRead:      {{"a read of a pull request the issue links, which applies what it read as a fact", record.PullRequestLinkRead{}, false}},
		record.OutboxKindPullRequestBranchRead:    {{"a read of the open pull requests on a task's branch, which applies what it read as a fact", record.PullRequestBranchRead{}, false}},
		record.OutboxKindStackedCarryRead:         {{"a read of whether a merge into the default branch holds a done issue's waiting change, which applies what it read as a fact", record.StackedCarryRead{}, false}},
		record.OutboxKindStateChange:              {{"a state change's event", record.StateChange{}, false}},
		record.OutboxKindStateAdmission:           {{"an admission block's event", record.StateAdmission{}, false}},
		record.OutboxKindStateBoot:                {{"a boot's event", record.StateBoot{}, false}},
		record.OutboxKindWorkerEvent:              {{"a worker event publish that starts no role", record.WorkerEvent{}, false}},
		record.OutboxKindRetroBound:               {{"the bound of a retro after a close", record.RetroBound{Generation: 1}, false}},
		record.OutboxKindCoreOutage:               {{"the open or close of the project's outage issue", record.CoreOutage{}, false}},
		record.OutboxKindCorePoint:                {{"a point of an obligation the workflow core keeps", record.CorePoint{}, false}},
		record.OutboxKindGatewayClass:             {{"a gateway-class mark that starts no role", record.GatewayClass{}, false}},
	}
	for _, lane := range record.OutboxLanes() {
		for _, kind := range record.LaneKinds(lane) {
			rows, ok := cases[kind]
			if !ok {
				t.Errorf("the outbox kind %q has no row here: decide whether a project release holds it", kind)
				continue
			}
			for _, tc := range rows {
				t.Run(string(kind)+": "+tc.name, func(t *testing.T) {
					if tc.payload.OutboxKind() != kind {
						t.Fatalf("the case's payload is of kind %q, want %q", tc.payload.OutboxKind(), kind)
					}
					if got := record.HeldByProjectRelease(tc.payload, ownRound); got != tc.held {
						t.Fatalf("held = %t, want %t", got, tc.held)
					}
				})
			}
		}
	}
	ops := record.SuperviseOps()
	for _, op := range ops {
		if !slices.ContainsFunc(cases[record.OutboxKindSupervise], func(tc row) bool { return tc.payload.(record.SuperviseRequest).Op == op }) {
			t.Errorf("the supervise op %q has no row here: decide whether a project release holds it", op)
		}
	}
	for _, tc := range cases[record.OutboxKindSupervise] {
		if op := tc.payload.(record.SuperviseRequest).Op; !slices.Contains(ops, op) {
			t.Errorf("the row %q carries the supervise op %q, which no supervise row may carry", tc.name, op)
		}
	}
	t.Run("every ask while the release's record has not committed", func(t *testing.T) {
		if !record.HeldByProjectRelease(record.UpdateAsk{Round: ownRound}, "") {
			t.Fatal("an ask was let through before the release's record named its round")
		}
	})
	t.Run("the mark names the release's own round once its record commits", func(t *testing.T) {
		release := releasedMark(t)
		if round := release.askRound(); round != "" {
			t.Fatalf("the round before the record = %q, want none", round)
		}
		release.recorded(releaseAskHook{id: 7})
		if round := release.askRound(); round != ownRound {
			t.Fatalf("the round once release 7 is recorded = %q, want %q", round, ownRound)
		}
		// Once the release finished, its own asks still run, where they meet the claim-round
		// read, and no ask is published without that read.
		release.finish()
		if ask, own := release.askRound(), release.ownRound(); ask != "" || own != ownRound || !release.held() {
			t.Fatalf("once release 7 finished the ask round is %q and its own %q, held %t; want none, %q and the mark held",
				ask, own, release.held(), ownRound)
		}
		if record.HeldByProjectRelease(record.UpdateAsk{Round: ownRound}, release.ownRound()) {
			t.Fatal("an ask of the finished release is held, want it run to meet the claim-round read")
		}
	})
}

func outboxRowState(t *testing.T, pool *store.Pool, issue string) (attempts int, lastError string, present bool) {
	t.Helper()
	row, present := readHeldRow(t, pool, issue)
	return row.attempts, row.lastError, present
}

func runDue(t *testing.T, runner *outbox, now time.Time) int {
	t.Helper()
	rows, err := runner.listDue(context.Background(), "", nil, now)
	if err != nil {
		t.Fatalf("list the due rows: %v", err)
	}
	for _, row := range rows {
		if err := runner.runRow(context.Background(), row); err != nil {
			t.Fatalf("run row %d: %v", row.ID, err)
		}
	}
	return len(rows)
}

func TestProjectReleaseHoldsADeliveryANoticeAndABackstopUntilTheNextBoot(t *testing.T) {
	t.Parallel()
	t.Run("a delivery", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		ctx := context.Background()
		root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
			Tree: "LEGION-208", Title: "root", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"}
		putOutboxIssue(t, pool, records, root)
		sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
		token := mustClaimToken(t, root.Key, claim.RoleTester)
		machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: root.Key, Issue: root.Key, Role: claim.RoleTester,
			Generation: 1, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByDaemon, Session: "ses_tester", SessionFile: "/sessions/tester.jsonl"}, "")
		if err != nil {
			t.Fatal(err)
		}
		runner := func(release *projectRelease, now func() time.Time) *outbox {
			return &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion",
				stateDir: t.TempDir(), log: quietLogger(), now: now, release: release}
		}
		released := runner(releasedMark(t), time.Now)
		enqueueOutbox(t, pool, records, mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Key, Role: claim.RoleTester,
			Generation: 1, Phase: phase.Testing, Task: "Carry on testing."}, time.Now()))

		if ran := runDue(t, released, time.Now().UTC()); ran != 1 {
			t.Fatalf("rows run while released = %d, want the start", ran)
		}
		if got := machine.Claim(); got.State != supervise.StateSuspended || len(rt.CallsOf("Resume")) != 0 || got.Pending != nil {
			t.Fatalf("while released the tester is %s with %d resumes, holding %+v; want it suspended, unresumed, given nothing",
				got.State, len(rt.CallsOf("Resume")), got.Pending)
		}
		if attempts, lastError, present := outboxRowState(t, pool, root.Key); !present || attempts != 0 || !strings.Contains(lastError, api.ProjectReleaseHeldSentence) {
			t.Fatalf("the start row is present=%t after %d attempts with %q, want it waiting in the outbox on the release with no attempt counted", present, attempts, lastError)
		}

		later := func() time.Time { return time.Now().Add(time.Hour) }
		if ran := runDue(t, runner(&projectRelease{}, later), later().UTC()); ran != 1 {
			t.Fatalf("rows run by the next process = %d, want the start", ran)
		}
		machine.Wait()
		if got := machine.Claim(); len(rt.CallsOf("Resume")) != 1 || got.Pending == nil || got.Pending.Task != "Carry on testing." {
			t.Fatalf("in the next process the tester has %d resumes, holding %+v; want it resumed once with the delivered task",
				len(rt.CallsOf("Resume")), got.Pending)
		}
		if _, _, present := outboxRowState(t, pool, root.Key); present {
			t.Fatal("the start row is still in the outbox after the next process ran it")
		}
	})

	t.Run("a notice", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-2", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "LEGION", Tree: "LEGION-2", Title: "Root", Phase: phase.Planning, Generation: 1, Status: "in_progress"})
		sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		publisher := &outboxPublisher{}
		runner := func(release *projectRelease, now func() time.Time) *outbox {
			return &outbox{pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion",
				log: quietLogger(), now: now, release: release}
		}
		released := runner(releasedMark(t), time.Now)
		enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning}, time.Now()))

		runDue(t, released, time.Now().UTC())
		if topics := publisher.topics(); len(topics) != 0 {
			t.Fatalf("the notice was published to %v while released, want nowhere", topics)
		}
		if _, lastError, present := outboxRowState(t, pool, "LEGION-2"); !present || !strings.Contains(lastError, api.ProjectReleaseHeldSentence) {
			t.Fatalf("the notice row is present=%t with %q, want it waiting in the outbox on the release", present, lastError)
		}

		later := func() time.Time { return time.Now().Add(time.Hour) }
		runDue(t, runner(&projectRelease{}, later), later().UTC())
		if topics := publisher.topics(); len(topics) != 1 {
			t.Fatalf("the next process published the notice to %v, want one topic", topics)
		}
		if _, _, present := outboxRowState(t, pool, "LEGION-2"); present {
			t.Fatal("the notice row is still in the outbox after the next process published it")
		}
	})

	t.Run("a backstop", func(t *testing.T) {
		w, pool, _ := wakeRuntime(t)
		ctx := context.Background()
		due := time.Now().UTC().Add(-time.Minute)
		if err := w.idleStore.ArmPodBackstop(ctx, store.PodWakeBackstop{Project: "legion", Issue: "LEGION-208",
			Claim: mustClaimToken(t, "LEGION-208", claim.RoleImplementer), Role: claim.RoleImplementer, ArmedAt: due.Add(-10 * time.Minute), DueAt: due}); err != nil {
			t.Fatalf("arm the backstop: %v", err)
		}
		records, err := w.idleStore.PodRecordsOf("legion")
		if err != nil {
			t.Fatal(err)
		}
		fired := &backstopHandler{records: records}
		w.handlers = []intake.Handler{fired}
		w.releaseMark = releasedMark(t)
		w.wakePass(ctx, time.Now().UTC())
		if fired.facts != 0 {
			t.Fatalf("backstops fired while released = %d, want none", fired.facts)
		}
		if due, err := w.idleStore.DuePodBackstops(ctx, "legion", time.Now().UTC()); err != nil || len(due) != 1 {
			t.Fatalf("backstops still due after the held pass = %d, %v; want the one, waiting in its table", len(due), err)
		}

		booted := &workflowRuntime{pool: pool, projectID: "legion", idleStore: w.idleStore, idlePeriod: w.idlePeriod,
			log: quietLogger(), handlers: w.handlers, releaseMark: &projectRelease{}}
		booted.wakePass(ctx, time.Now().UTC())
		if fired.facts != 1 {
			t.Fatalf("backstops fired by the next process = %d, want the one", fired.facts)
		}
	})
}
