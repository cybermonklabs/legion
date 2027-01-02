package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func newLeftPodRig(t *testing.T, parked bool) *idleRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "root", Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	parent := root.Key
	child := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root.Key, Parent: &parent, Title: "child", Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", Rank: "V", LastDispatchSeq: 1}
	if parked {
		child.Phase, child.Status, child.DispatchStatus = phase.Done, "backlog", "backlog"
	}
	putOutboxIssue(t, pool, records, root)
	putOutboxIssue(t, pool, records, child)
	st := outboxTreeStore(t, pool, root.Key)

	rt := &releaseRuntime{Runtime: fake.NewRuntime()}
	rt.ScriptIssuePod(child.Key, releasedPodUID)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Runtime, sup.deps.Store, sup.deps.PluginContract = rt, st, api.DaemonAPIVersion()
	sup.deps.Clock = &heldClock{}
	sup.store = st

	token := mustClaimToken(t, child.Key, claim.RolePlanner)
	rt.sandboxName = sandbox.SandboxName(token)
	stored := supervise.Claim{Token: token, Project: "legion", Tree: root.Key, Issue: child.Key,
		Role: claim.RolePlanner, Generation: 1, ServingGeneration: 1,
		State: supervise.StateIdle, Session: "ses-planner", SessionFile: "/tmp/planner.jsonl",
		PluginContract: api.DaemonAPIVersion()}
	if parked {
		stored.State = supervise.StateQueued
	} else {
		locator, err := rt.Spawn(ctx, runtime.SpawnSpec{Claim: token, Role: claim.RolePlanner})
		if err != nil {
			t.Fatalf("mint a locator: %v", err)
		}
		stored.Locator = &locator
	}
	if _, err := st.PutClaim(ctx, stored); err != nil {
		t.Fatalf("seed the child's planner: %v", err)
	}
	if _, err := sup.restore(ctx, []supervise.Claim{stored}); err != nil {
		t.Fatalf("restore the child's planner: %v", err)
	}
	machine, ok := sup.Machine(token)
	if !ok {
		t.Fatalf("no machine for %s", token)
	}
	runner := &outbox{
		pool: pool, records: records, project: "legion", dispatchProject: "LEGION", supervisor: sup, trees: st,
		notices: &outboxPublisher{}, dispatch: &roleHoldersDispatch{}, log: quietLogger(),
		now:           func() time.Time { return time.Now().Add(time.Minute) },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return time.Now().Add(time.Minute) },
	}
	w := &workflowRuntime{pool: pool, projectID: "legion", dispatchProject: "LEGION", log: quietLogger(),
		idleStore: st, idleRuntime: rt}
	rig := &idleRig{pool: pool, st: st, issues: records, runner: runner, sup: sup, rt: rt, w: w,
		issue: child, token: token, machine: machine}
	quietPod(t, rig)
	return rig
}

func quietPod(t *testing.T, rig *idleRig) {
	t.Helper()
	if _, err := rig.pool.Exec(context.Background(), `update claims set updated_at = now() - interval '30 minutes',
		activity_at = now(), activity_background = false,
		activity_kinds = '', activity_next_reminder_at = null where issue = $1`, rig.issue.Key); err != nil {
		t.Fatalf("leave the pod quiet: %v", err)
	}
}

func parkChild(t *testing.T, rig *idleRig) {
	t.Helper()
	ctx := context.Background()
	parked := rig.issue
	parked.Phase, parked.Status, parked.DispatchStatus = phase.Done, "backlog", "backlog"
	payloads := make([]record.OutboxPayload, 0, len(claim.Roles)+1)
	for _, role := range claim.Roles {
		payloads = append(payloads, record.SuperviseRequest{Op: "end_session", Tree: parked.Tree, Role: role,
			Generation: parked.Generation, Reason: parked.Key + " is backlog"})
	}
	payloads = append(payloads, record.IssueSuspend{Tree: parked.Tree, Generation: parked.Generation, TreeGeneration: 1})
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, rig.issues, parked, phase.Done); err != nil {
			return err
		}
		for _, payload := range payloads {
			if err := rig.issues.Enqueue(ctx, tx, mustOutboxRow(t, parked.Key, payload, time.Now())); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("park %s: %v", parked.Key, err)
	}
	rig.issue = parked
}

func resumeAsOperator(t *testing.T, rig *idleRig) {
	t.Helper()
	ctx := context.Background()
	rig.sup.deps.Conns.(*fake.Conns).Register(rig.token, fake.NewConn())
	if err := rig.machine.Handle(ctx, supervise.RequestSpawn{Claim: rig.token, Exempt: true}); err != nil {
		t.Fatalf("the operator's start of %s: %v", rig.token, err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", rig.machine.Wait)
	generation := rig.machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: rig.token, Generation: generation},
		supervise.RequestRegister{Claim: rig.token, Generation: generation, Session: "ses-planner",
			SessionFile: "/tmp/planner.jsonl", PluginContract: api.DaemonAPIVersion()},
		supervise.RequestReady{Claim: rig.token, Generation: generation, Session: "ses-planner"},
	} {
		if err := rig.machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T for %s: %v", ev, rig.token, err)
		}
	}
	testwait.Returns(t, "the machine's decisions in flight to end", rig.machine.Wait)
	if got := rig.machine.Claim(); got.State != supervise.StateReady && got.State != supervise.StateIdle {
		t.Fatalf("the planner after the operator's start = %s, want it ready in a pod of its own", got.State)
	}
	rig.rt.mu.Lock()
	rig.rt.sandboxGone = false
	rig.rt.mu.Unlock()
	quietPod(t, rig)
}

func resumeLeftPlannerInPod(t *testing.T, rig *idleRig, pod string) {
	t.Helper()
	rig.rt.ScriptIssuePod(rig.issue.Key, pod)
	rig.rt.ScriptResume(fake.SpawnResult{Locator: *podUpdateLocator(rig.token, rig.issue.Key, pod)})
	resumeAsOperator(t, rig)
	if loc := rig.machine.Claim().Locator; loc == nil || loc.Sandbox == nil || loc.Sandbox.PodUID != pod {
		t.Fatalf("the planner came back at %+v, want it in pod %q", loc, pod)
	}
}

func leftPodGone(rig *idleRig) {
	rig.rt.mu.Lock()
	rig.rt.sandboxGone = true
	rig.rt.mu.Unlock()
	rig.rt.ScriptIssuePod(rig.issue.Key, "")
}

func idlePasses(rig *idleRig) {
	rig.w.closeLeftPods(context.Background())
}

func holdsOf(t *testing.T, rig *idleRig, reason workflow.IdleHold) []store.PodHold {
	t.Helper()
	var held []store.PodHold
	for _, hold := range rig.records(t).Holds {
		if hold.Reason == reason.String() {
			held = append(held, hold)
		}
	}
	return held
}

func TestALeftPodWithUnknownPodIdentityIsNotClosed(t *testing.T) {
	t.Parallel()
	rig := newLeftPodRig(t, true)
	rig.w.idleRuntime = unidentifiedLeftPod{rig.rt}
	if queued := rig.queuedBy(t, func() { idlePasses(rig) }); len(queued) != 0 {
		t.Fatalf("the close queued %v before it could identify the pod, want nothing", queued)
	}
	rig.w.idleRuntime = rig.rt
	if queued := rig.queuedBy(t, func() { idlePasses(rig) }); !slices.Equal(queued, []string{"issue_suspend"}) {
		t.Fatalf("the close queued %v once it could identify the same pod, want one suspension", queued)
	}
}

type unidentifiedLeftPod struct{ issuePods }

func (unidentifiedLeftPod) IssuePod(string) (string, bool) { return "", false }

func TestALeftPodCloseWaitsForActivity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		hold  workflow.IdleHold
		setup func(*testing.T, *idleRig)
	}{
		{"a turn runs", workflow.IdleHoldInTurn, turnStarts},
		{"background work runs", workflow.IdleHoldBackgroundWork, func(t *testing.T, rig *idleRig) {
			if _, err := rig.pool.Exec(t.Context(), `update claims set activity_background = true, activity_kinds = 'test' where token = $1`, string(rig.token)); err != nil {
				t.Fatal(err)
			}
		}},
		{"a delivery has no activity report", workflow.IdleHoldUnreported, func(t *testing.T, rig *idleRig) {
			if _, err := rig.pool.Exec(t.Context(), `insert into pending_task_deliveries
				(claim_token, delivery_id, task, queued_at, delivered_at, phase, generation)
				values ($1, 'delivery-1', 'Plan it.', now() - interval '1 minute', now(), 'planning', 1)`, string(rig.token)); err != nil {
				t.Fatal(err)
			}
			if _, err := rig.pool.Exec(t.Context(), `update claims set activity_at = now() - interval '1 minute' where token = $1`, string(rig.token)); err != nil {
				t.Fatal(err)
			}
		}},
		{"a delivery is queued", workflow.IdleHoldDelivery, func(t *testing.T, rig *idleRig) {
			enqueueOutbox(t, rig.pool, rig.issues, mustOutboxRow(t, rig.issue.Key, record.SuperviseRequest{
				Op: "start", Tree: rig.issue.Tree, Role: claim.RoleTester, Generation: rig.issue.Generation, Task: "Test it.",
			}, time.Now()))
		}},
		{"the project is paused", workflow.IdleHoldPaused, pauseLegion},
		{"no activity holds the pod", workflow.IdleHoldNone, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newLeftPodRig(t, true)
			resumeLeftPlannerInPod(t, rig, releasedPodUID)
			if tc.setup != nil {
				tc.setup(t, rig)
			}
			rows := rig.queuedBy(t, func() { idlePasses(rig) })
			if tc.hold == workflow.IdleHoldNone {
				if !slices.Equal(rows, []string{"supervise:end_session", "issue_suspend"}) {
					t.Fatalf("the close queued %v without activity, want the planner's stop and the pod suspension", rows)
				}
				return
			}
			if len(rows) != 0 {
				t.Errorf("the close queued %v while the hold stood, want nothing", rows)
			}
			if holds := holdRows(t, rig.pool, rig.issue.Key); !slices.Equal(holds, []string{tc.hold.String()}) {
				t.Errorf("the close recorded holds %v, want %s alone", holds, tc.hold)
			}
		})
	}
}

func TestALeftPodOfALaunchersAgentClosesOnceTheLauncherSaysThatNothingRuns(t *testing.T) {
	t.Parallel()
	says := func(still ...shimwire.LauncherAdmissionStatus) func(*idleRig, supervise.Claim) {
		return func(rig *idleRig, agent supervise.Claim) { rig.rt.ScriptAgentAdmission(agent.Token, still...) }
	}
	quiet := func(rig *idleRig, agent supervise.Claim) {
		rig.w.agentRuns = launcherRuns([]supervise.Claim{agent})
		rig.rt.FailAgentAdmission(nil)
		says(shimwire.LauncherAdmissionStatus{})(rig, agent)
	}
	for _, tc := range []struct {
		name  string
		hold  workflow.IdleHold
		setup func(*idleRig, supervise.Claim)
	}{
		{"nothing runs", workflow.IdleHoldNone, quiet},
		{"a result waits for a next prompt", workflow.IdleHoldNone, says(shimwire.LauncherAdmissionStatus{ResultWaiting: true})},
		{"a result starts a turn a moment later", workflow.IdleHoldBackgroundWork,
			says(shimwire.LauncherAdmissionStatus{ResultWaiting: true}, shimwire.LauncherAdmissionStatus{TurnOpen: true})},
		{"a job runs", workflow.IdleHoldBackgroundWork, says(shimwire.LauncherAdmissionStatus{JobsRunning: true})},
		{"a turn began that the daemon has not heard of", workflow.IdleHoldBackgroundWork, says(shimwire.LauncherAdmissionStatus{TurnOpen: true})},
		{"the agent tries a failed turn again", workflow.IdleHoldBackgroundWork, says(shimwire.LauncherAdmissionStatus{WorkOwed: true})},
		{"the launcher does not answer", workflow.IdleHoldUnreported, func(rig *idleRig, _ supervise.Claim) {
			rig.rt.FailAgentAdmission(runtime.ErrOrderUnanswered)
		}},
		{"the launcher has said no state since the daemon's start", workflow.IdleHoldUnreported, func(rig *idleRig, agent supervise.Claim) {
			rig.w.agentRuns = unreadLauncherRuns([]supervise.Claim{agent})
		}},
		{"the launcher holds the end of a turn back", workflow.IdleHoldUnreported, func(rig *idleRig, agent supervise.Claim) {
			rig.w.agentRuns = launcherRuns([]supervise.Claim{agent}, agent)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newLeftPodRig(t, true)
			resumeLeftPlannerInPod(t, rig, releasedPodUID)
			agent := rig.machine.Claim()
			quiet(rig, agent)
			tc.setup(rig, agent)
			if tc.hold != workflow.IdleHoldNone {
				if rows := rig.queuedBy(t, func() { idlePasses(rig) }); len(rows) != 0 {
					t.Errorf("the close queued %v while the hold stood, want nothing", rows)
				}
				if holds := holdRows(t, rig.pool, rig.issue.Key); !slices.Equal(holds, []string{tc.hold.String()}) {
					t.Errorf("the close recorded holds %v, want %s alone", holds, tc.hold)
				}
				quiet(rig, agent)
			}
			if _, err := rig.pool.Exec(t.Context(), `update claims set activity_at = null where token = $1`, string(rig.token)); err != nil {
				t.Fatal(err)
			}
			if rows := rig.queuedBy(t, func() { idlePasses(rig) }); !slices.Equal(rows, []string{"supervise:end_session", "issue_suspend"}) {
				t.Fatalf("the close queued %v once the launcher said that nothing runs, want the planner's stop and the pod suspension", rows)
			}
		})
	}
}

func TestAParkedIssuesIdleClaimIsStoppedSoItsPodIsNotHeldTreeNotLive(t *testing.T) {
	t.Parallel()
	rig := newLeftPodRig(t, false)

	parkChild(t, rig)
	rig.drain(t)
	if got := rig.machine.Claim(); got.State != supervise.StateQueued || got.Session != "ses-planner" {
		t.Fatalf("the planner after the park's stop = %s with session %q, want it queued with its session kept", got.State, got.Session)
	}
	if asked := rig.rt.teardownsAsked(); !slices.Equal(asked, []string{"SuspendIssue"}) {
		t.Fatalf("teardowns asked by the park = %v, want the park's own Sandbox suspension", asked)
	}
	if suspended := rig.rt.authorizedTeardowns(); suspended != 1 {
		t.Fatalf("Sandbox teardowns the store authorized after the park = %d, want the park's one", suspended)
	}
	leftPodGone(rig)

	resumeLeftPlannerInPod(t, rig, "rebuilt-child-pod")
	if left := rig.rows(t); len(left) != 0 {
		t.Fatalf("rows of the parked child = %v, want none: the park's stop has finished and nothing else is queued", left)
	}
	if record.InWorkflow(rig.issue) || rig.issue.Phase != phase.Done || rig.issue.Status != "backlog" {
		t.Fatalf("the child = %s at %s, want it parked: phase done, status backlog", rig.issue.Phase, rig.issue.Status)
	}

	idlePasses(rig)
	rig.drain(t)
	if got := rig.machine.Claim(); got.State != supervise.StateQueued {
		t.Fatalf("the parked child's planner after the idle passes = %s, want it queued; tree_not_live holds recorded: %+v",
			got.State, holdsOf(t, rig, workflow.IdleHoldTreeNotLive))
	}
	if got := rig.storedClaim(t, rig.token); got.State != supervise.StateQueued || got.Session != "ses-planner" || got.Locator != nil {
		t.Fatalf("the stored planner = %s, session %q, locator %+v; want it queued with its session kept and no process",
			got.State, got.Session, got.Locator)
	}
	if asked := rig.rt.teardownsAsked(); !slices.Equal(asked, []string{"SuspendIssue", "SuspendIssue"}) {
		t.Fatalf("teardowns asked = %v, want the park's and then the close the idle pass finished", asked)
	}
	if suspended := rig.rt.authorizedTeardowns(); suspended != 2 {
		t.Fatalf("Sandbox teardowns the store authorized = %d, want the park's and the idle pass's close", suspended)
	}
	if left := rig.rows(t); len(left) != 0 {
		t.Fatalf("rows left after the idle pass's close = %v, want none", left)
	}

	leftPodGone(rig)
	for range 3 {
		idlePasses(rig)
		rig.drain(t)
	}
	if held := holdsOf(t, rig, workflow.IdleHoldTreeNotLive); len(held) != 0 {
		t.Fatalf("tree_not_live holds recorded = %+v, want none: the pod's close has run, and nothing is left of the pod to hold", held)
	}
	if got := rig.machine.Claim(); got.State != supervise.StateQueued {
		t.Fatalf("the planner after the later passes = %s, want it left suspended", got.State)
	}
}

func TestAPodHeldTreeNotLiveIsTakenOnceItsCloseHasNothingLeftToStop(t *testing.T) {
	t.Parallel()
	rig := newLeftPodRig(t, true)
	if record.InWorkflow(rig.issue) {
		t.Fatalf("the staged child = %s at %s, want it out of the workflow", rig.issue.Phase, rig.issue.Status)
	}
	if _, present := rig.rt.IssueSandbox(rig.issue.Key); !present {
		t.Fatal("the runtime holds no Sandbox of the staged child, want its pod standing")
	}

	queued := rig.queuedBy(t, func() { idlePasses(rig) })
	if !slices.Equal(queued, []string{"issue_suspend"}) {
		t.Fatalf("the pass queued %v, want just the Sandbox suspension: there is no live claim to stop", queued)
	}
	rig.drain(t)

	if asked := rig.rt.teardownsAsked(); !slices.Equal(asked, []string{"SuspendIssue"}) {
		t.Fatalf("teardowns asked = %v, want the close's Sandbox suspension, which deletes the Sandbox of an issue out of the workflow", asked)
	}
	if suspended := rig.rt.authorizedTeardowns(); suspended != 1 {
		t.Fatalf("Sandbox teardowns the store authorized = %d, want the one that takes the pod", suspended)
	}
	if got := rig.storedClaim(t, rig.token); got.State != supervise.StateQueued || got.Session != "ses-planner" {
		t.Fatalf("the planner = %s with session %q, want it left as its close left it", got.State, got.Session)
	}
	if left := rig.rows(t); len(left) != 0 {
		t.Fatalf("rows left after the close = %v, want none", left)
	}

	leftPodGone(rig)
	if queued := rig.queuedBy(t, func() { idlePasses(rig) }); len(queued) != 0 {
		t.Fatalf("the passes after the close queued %v, want nothing: the runtime holds no pod of the issue", queued)
	}
}

func TestAPodClosedBetweenThePassReadsIsNotClosedAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newLeftPodRig(t, true)
	if queued := rig.queuedBy(t, func() { rig.w.closeLeftPods(ctx) }); !slices.Equal(queued, []string{"issue_suspend"}) {
		t.Fatalf("the pass queued %v, want the first close's Sandbox suspension", queued)
	}

	rig.w.idleRuntime = &releasedBetweenReads{issuePods: rig.rt, finish: func() {
		rig.drain(t)
		leftPodGone(rig)
		if left := rig.rows(t); len(left) != 0 {
			t.Fatalf("rows after the first close's lane ran = %v, want none: that close finished between the pass's reads", left)
		}
	}}
	rig.w.closeLeftPods(ctx)

	if left := rig.rows(t); len(left) != 0 {
		t.Fatalf("rows after the second pass = %v, want none: the pod is gone", left)
	}
	if holds := rig.records(t).Holds; len(holds) != 0 {
		t.Fatalf("holds recorded = %+v, want none: a pod that is gone is no pod the close kept", holds)
	}
	rig.drain(t)
	if asked := rig.rt.teardownsAsked(); !slices.Equal(asked, []string{"SuspendIssue"}) {
		t.Fatalf("teardowns asked = %v, want the first close's alone", asked)
	}
}

func turnedBeforeQuiet(t *testing.T, rig *idleRig) time.Time {
	t.Helper()
	clock, ok := rig.sup.deps.Clock.(*heldClock)
	if !ok {
		t.Fatalf("the rig's supervisor clock is %T, want newLeftPodRig's heldClock", rig.sup.deps.Clock)
	}
	at := time.Now().Add(-40 * time.Minute).UTC().Truncate(time.Microsecond).Add(321 * time.Nanosecond)
	clock.mu.Lock()
	clock.at = at
	clock.mu.Unlock()
	for _, ev := range []supervise.Event{supervise.StreamTurnStart{Claim: rig.token}, supervise.StreamTurnEnd{Claim: rig.token}} {
		if err := rig.machine.Handle(context.Background(), ev); err != nil {
			t.Fatalf("handle %T for %s: %v", ev, rig.token, err)
		}
	}
	testwait.Returns(t, "the machine's decisions in flight to end", rig.machine.Wait)
	clock.mu.Lock()
	clock.at = time.Time{}
	clock.mu.Unlock()
	if got := rig.machine.Claim().LastTurnStart; !got.Equal(at) {
		t.Fatalf("the planner's machine stamped its turn at %v, want %v", got, at)
	}
	stored := at.Truncate(time.Microsecond)
	var held time.Time
	if err := rig.pool.QueryRow(context.Background(), `select last_turn_start from claims where token = $1`,
		string(rig.token)).Scan(&held); err != nil || !held.Equal(stored) {
		t.Fatalf("the stored planner's last turn start = %v (%v), want %v, the machine's stamp to the microsecond", held, err, stored)
	}
	quietPod(t, rig)
	return stored
}

func requireLeftCloseFence(t *testing.T, rig *idleRig, kind, op, pod string, turnAt time.Time) {
	t.Helper()
	var gotPod string
	var rawTurn *string
	if err := rig.pool.QueryRow(t.Context(), `select coalesce(payload->>'podUid', ''), payload->>'turnStart' from outbox
		where issue = $1 and kind = $2 and coalesce(payload->>'op', '') = $3`,
		rig.issue.Key, kind, op).Scan(&gotPod, &rawTurn); err != nil {
		t.Fatalf("read the fence of %s %s: %v", kind, op, err)
	}
	if rawTurn == nil {
		t.Fatalf("%s %s names no turn, want %v", kind, op, turnAt)
	}
	gotTurn, err := time.Parse(time.RFC3339Nano, *rawTurn)
	if err != nil || gotPod != pod || !gotTurn.Equal(turnAt) {
		t.Errorf("%s %s names pod %q at turn %q (%v), want pod %q at turn %v", kind, op, gotPod, *rawTurn, err, pod, turnAt)
	}
}

func TestALeftPodCloseStopHoldsOnATurnThatStartedAfterTheSweep(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	stopQueued := func(t *testing.T) (*idleRig, time.Time) {
		t.Helper()
		rig := newLeftPodRig(t, false)
		parkChild(t, rig)
		rig.drain(t)
		leftPodGone(rig)
		const pod = "child-pod"
		resumeLeftPlannerInPod(t, rig, pod)
		turnAt := turnedBeforeQuiet(t, rig)
		if rows := rig.queuedBy(t, func() { idlePasses(rig) }); !slices.Equal(rows, []string{"supervise:end_session", "issue_suspend"}) {
			t.Fatalf("the sweep queued %v, want one role stop and one Sandbox suspension", rows)
		}
		requireLeftCloseFence(t, rig, "supervise", "end_session", pod, turnAt)
		requireLeftCloseFence(t, rig, "issue_suspend", "", pod, turnAt)
		return rig, turnAt
	}

	t.Run("a turn starts after cleanup is queued", func(t *testing.T) {
		rig, turnAt := stopQueued(t)
		for _, ev := range []supervise.Event{supervise.StreamTurnStart{Claim: rig.token}, supervise.StreamTurnEnd{Claim: rig.token}} {
			if err := rig.machine.Handle(ctx, ev); err != nil {
				t.Fatalf("handle %T for %s: %v", ev, rig.token, err)
			}
		}
		testwait.Returns(t, "the machine's decisions in flight to end", rig.machine.Wait)
		if got := rig.machine.Claim(); !got.LastTurnStart.After(turnAt) {
			t.Fatalf("the planner's last turn started at %v, want after the queued fence %v", got.LastTurnStart, turnAt)
		}
		rig.drain(t)
		if got := rig.machine.Claim(); got.State == supervise.StateQueued {
			t.Fatalf("the planner = %s, want it live: it turned after the close was queued", got.State)
		}
		if got := rig.storedClaim(t, rig.token); got.State == supervise.StateQueued || got.Locator == nil {
			t.Fatalf("the stored planner = %s with process %+v, want it live with the process it had", got.State, got.Locator)
		}
		if asked := rig.rt.teardownsAsked(); !slices.Equal(asked, []string{"SuspendIssue", "SuspendIssue"}) {
			t.Fatalf("teardowns asked = %v, want the park's and the close's one ask", asked)
		}
		if suspended := rig.rt.authorizedTeardowns(); suspended != 1 {
			t.Fatalf("Sandbox teardowns the store authorized = %d, want the park's one", suspended)
		}
		if refused := rig.rt.refusals(); refused != 1 {
			t.Fatalf("Sandbox teardowns the store refused = %d, want the close's one: its suspension finishes with its held stop", refused)
		}
		if rows := rig.rows(t); slices.Contains(rows, "supervise:end_session") || slices.Contains(rows, "issue_suspend") {
			t.Fatalf("rows after the drain = %v, want the close's stop and its Sandbox suspension finished without acting", rows)
		}

		if err := rig.machine.Handle(ctx, supervise.RequestEnd{Claim: rig.token, Reason: "the daemon suspended it"}); err != nil {
			t.Fatalf("the daemon's suspension of %s: %v", rig.token, err)
		}
		testwait.Returns(t, "the machine's decisions in flight to end", rig.machine.Wait)
		if got := rig.machine.Claim(); got.State != supervise.StateQueued {
			t.Fatalf("the planner after the daemon's suspension = %s, want it queued", got.State)
		}
		rig.drain(t)
		if asked := rig.rt.teardownsAsked(); !slices.Equal(asked, []string{"SuspendIssue", "SuspendIssue"}) {
			t.Fatalf("teardowns asked after the daemon's suspension = %v, want the park's and the close's one ask, and no other", asked)
		}
		if suspended := rig.rt.authorizedTeardowns(); suspended != 1 {
			t.Fatalf("authorized Sandbox teardowns after the daemon's suspension = %d, want the initial one only", suspended)
		}
		if refused := rig.rt.refusals(); refused != 1 {
			t.Fatalf("Sandbox teardowns the store refused after the daemon's suspension = %d, want the close's one and no other ask", refused)
		}
	})

	t.Run("control: no turn after cleanup is queued", func(t *testing.T) {
		rig, _ := stopQueued(t)
		rig.drain(t)
		if got := rig.machine.Claim(); got.State != supervise.StateQueued {
			t.Fatalf("the planner = %s, want it queued: no turn started after the close was queued", got.State)
		}
		if asked := rig.rt.teardownsAsked(); !slices.Equal(asked, []string{"SuspendIssue", "SuspendIssue"}) {
			t.Fatalf("teardowns asked = %v, want the park's and then the close's", asked)
		}
		if got := rig.rt.authorizedTeardowns(); got != 2 {
			t.Errorf("authorized Sandbox teardowns = %d, want the initial one and the close", got)
		}
		if left := rig.rows(t); len(left) != 0 {
			t.Fatalf("rows left after the close = %v, want none", left)
		}
	})
}

type releasedBetweenReads struct {
	issuePods
	finish func()
	read   bool
}

func (s *releasedBetweenReads) IssueSandbox(issue string) (string, bool) {
	name, present := s.issuePods.IssueSandbox(issue)
	if !s.read {
		s.read = true
		s.finish()
	}
	return name, present
}
