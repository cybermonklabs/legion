package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const podUpdateKeyedPod = "6b2e9d14-3c57-4a8f-b0e1-92d4c7a5f318"

func keyedSandboxOf(t *testing.T) string {
	t.Helper()
	return sandbox.SandboxName(mustClaimToken(t, podUpdateIssue, claim.RoleArchitect)) + "-pod-" + strings.Repeat("ab", 12)
}

func keyedWorker(t *testing.T, role claim.Role) podUpdateRole {
	t.Helper()
	w := readyWorker(role)
	w.pod, w.sandbox = podUpdateKeyedPod, keyedSandboxOf(t)
	return w
}

func TestAKeyedSessionHoldsNoRoundOverItsIssuesSharedPod(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), keyedWorker(t, claim.RoleReviewer))
	rig.rt.ScriptPodDrift(rig.tokens[claim.RoleImplementer], breaking(podUpdateDrift)...)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	if c := rig.claimOf(claim.RoleReviewer); c.UpdateRound != "" {
		t.Errorf("the keyed reviewer records round %q, want none: the round is over the shared pod", c.UpdateRound)
	}
}

func TestTheControllersRoundOverTheSharedPodIsNotHeldByAKeyedSession(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), keyedWorker(t, claim.RoleReviewer))
	route := newPodUpdateRoute(t, rig.s, rig.sup, rig.log)

	route.answered(podUpdateIssue, requestedRound)
	rig.settleAll()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	if c := rig.claimOf(claim.RoleReviewer); c.UpdateRound != "" {
		t.Errorf("the keyed reviewer records round %q, want none: the controller asked for the shared pod's round", c.UpdateRound)
	}
}

func TestAKeyedPodDoesNotTakeWaitingStartsOfTheSharedPod(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{lacks: map[claim.Role]string{checkerRole: podUpdateKeyedPod}}},
		keyedWorker(t, claim.RoleReviewer))
	rig.startWaits(checkerRole, checkerWaits, true)

	rig.tick()
	rig.settleAll()
	if c := rig.claimOf(claim.RoleReviewer); c.UpdateRound != "" {
		t.Errorf("the keyed reviewer records round %q for %q, want no round for a start that waits on the shared pod", c.UpdateRound, c.UpdateReasons)
	}
}

func TestAKeyedPodGetsItsOwnRoundAndIsReplacedThroughItsOwnClaim(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), keyedWorker(t, claim.RoleReviewer))
	keyedRound := supervise.PodRound(podUpdateKeyedPod)
	token := rig.tokens[claim.RoleReviewer]
	rig.rt.ScriptPodDrift(token, breaking(podUpdateDrift)...)

	rig.tick()
	rig.awaitRound(claim.RoleReviewer, keyedRound)
	rig.awaitAsked(claim.RoleReviewer, keyedRound)
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != "" {
		t.Errorf("the shared implementer records round %q, want none: the round is over the keyed pod", c.UpdateRound)
	}
	if replaced := rig.replacements(); len(replaced) != 0 {
		t.Fatalf("replaced %+v before the keyed reviewer answered, want no replacement", replaced)
	}

	rig.signal(claim.RoleReviewer, "a1b2c3d")
	rig.settleAll()
	rig.tick()
	replaced := rig.awaitReplacement(1, "of the keyed pod once its reviewer answered")
	wantKeyedReplacement(t, replaced[0].Pod, token, keyedSandboxOf(t))
	if byIssue := rig.rt.CallsOf("ReplaceIssuePod"); len(byIssue) != 0 {
		t.Errorf("replaced a pod by issue %+v, want none", byIssue)
	}
}

func TestAKeyedPodsWaitingRelaunchGetsItsPodsOwnRoundAndThenStarts(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), keyedWorker(t, claim.RoleReviewer))
	token, name := rig.tokens[claim.RoleReviewer], keyedSandboxOf(t)
	rig.rt.ScriptPodDrift(token, runtime.DriftReason{Kind: runtime.DriftExchangeIdentity, Text: strings.TrimPrefix(podUpdateExchangeDrift, runtime.BreakingDrift)})
	refuse := func(method string) func(context.Context) error {
		return func(context.Context) error {
			launches := rig.rt.CallsOf(method)
			spec := launches[len(launches)-1].Spec
			if len(rig.replacements()) > 0 || spec.Claim != token {
				return nil
			}
			awaited := awaitedLocator(token, podUpdateKeyedPod, spec.Generation)
			awaited.Sandbox.Name = name
			return fmt.Errorf("launch %s: %w", token, &runtime.AwaitingPodRound{Pod: awaited,
				Reason: "pod " + name + " carries no exchange identity; its update round replaces it"})
		}
	}
	rig.rt.OnResume, rig.rt.OnSpawn = refuse("Resume"), refuse("Spawn")
	m, ok := rig.sup.Machine(token)
	if !ok {
		t.Fatal("the keyed reviewer is not supervised")
	}
	ended := rig.claimOf(claim.RoleReviewer).Locator
	if err := m.Handle(rig.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *ended, Kind: runtime.Gone, At: rig.clock.Now()}}); !errors.Is(err, runtime.ErrAwaitingPodRound) {
		t.Fatalf("the keyed reviewer's relaunch answered %v, want the runtime's wait for its pod's round", err)
	}
	if c := rig.claimOf(claim.RoleReviewer); c.Locator != nil || podOf(c.AwaitsPod) != podUpdateKeyedPod || c.AwaitsPod.Sandbox.Name != name {
		t.Fatalf("the refused keyed reviewer is at %+v waiting on %+v, want no process and a wait on its keyed pod %s", c.Locator, c.AwaitsPod, podUpdateKeyedPod)
	}

	rig.tick()
	rig.awaitRound(claim.RoleReviewer, supervise.PodRound(podUpdateKeyedPod))
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != "" {
		t.Errorf("the shared implementer records round %q, want none: the round is over the keyed pod", c.UpdateRound)
	}
	replaced := rig.awaitReplacement(1, "of the keyed pod the reviewer's relaunch waits on")
	wantKeyedReplacement(t, replaced[0].Pod, token, name)
	rig.awaitClaim(claim.RoleReviewer, "the round's end", func(c supervise.Claim) bool { return c.UpdateRound == "" })

	loc := podUpdateLocator(token, podUpdateIssue, podUpdateReplacementPod)
	loc.Sandbox.Name = name
	rig.rt.ScriptResume(fake.SpawnResult{Locator: *loc})
	rig.workers[claim.RoleReviewer] = fake.NewConn()
	rig.conns.Register(token, rig.workers[claim.RoleReviewer])
	rig.retryLaunch()
	if c := rig.claimOf(claim.RoleReviewer); podOf(c.Locator) != podUpdateReplacementPod || c.Locator.Sandbox.Name != name || c.AwaitsPod != nil {
		t.Fatalf("the keyed reviewer's launch after its round is at %+v waiting on %+v, want it in pod %s of %s and waiting on none",
			c.Locator, c.AwaitsPod, podUpdateReplacementPod, name)
	}
	rig.registerInto(claim.RoleReviewer, podUpdateReplacementPod)
}

func TestATasksWaitingRelaunchGetsOnlyItsOwnPodsRound(t *testing.T) {
	t.Parallel()
	const task, otherIssue, otherPod = "build", "LEGION-485", podUpdatePreviousPod
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	ctx := rig.ctx
	otherToken := mustClaimToken(t, otherIssue, claim.RoleTester)
	otherLoc := podUpdateLocator(otherToken, otherIssue, otherPod)
	seedWorkflowTreeIn(t, rig.st, podUpdateProject, record.Issue{
		Key: otherIssue, Tree: otherIssue, Project: "LEGION", Title: "The unrelated issue",
		Phase: phase.Implementing, Status: "in_progress", Generation: 1, Repo: podUpdateRepo, GitHubRepo: podUpdateRepo, DefaultBranch: "main", Rank: "V",
	}, supervise.Claim{
		Token: otherToken, Project: podUpdateProject, Issue: otherIssue, Tree: otherIssue,
		Role: claim.RoleTester, Generation: 1, State: supervise.StateReady,
		Session: "ses_unrelated", SessionFile: "/sessions/unrelated.jsonl", Locator: otherLoc, PluginContract: api.DaemonAPIVersion(),
	})
	other, unpinOther, found, err := rig.sup.MachineOf(ctx, otherToken)
	if err != nil || !found {
		t.Fatalf("load the unrelated issue's machine: found %t, %v", found, err)
	}
	defer unpinOther()
	rig.tokens[claim.RoleTester] = otherToken
	rig.rt.ScriptPodRepository(otherToken, podUpdateRepo)

	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rig.sup.deps.TaskClaim = rig.st.HasTaskClaim
	rig.sup.deps.Specs = specs{stateDir: t.TempDir(), project: podUpdateProject, prompts: composer, appOwners: noAppOwners, runtimeName: "kubernetes"}
	take, err := rig.st.ReserveTaskTake(ctx, podUpdateIssue, task, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	placement := report.Placement{Workspace: "pod", PlaceKey: podUpdateIssue + "/" + task, Repository: podUpdateRepo, Revision: placedRevision}
	client := &keyedTaskRoundDispatch{taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun}, placement: placement}
	w := &workflowRuntime{pool: rig.pool, bootStore: rig.st, projectID: podUpdateProject, dispatchProject: "LEGION", dispatch: client, outbox: rig.lane}
	snapshot := dispatch.WorkflowSnapshot{Issue: podUpdateIssue, Project: "LEGION", Open: true,
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: task, TeamRun: take.TeamRun,
			Definition: dispatch.WorkflowTask{ID: task, Agent: task, Role: "implementer", Workspace: &placement.Workspace}}}}
	slot := dispatch.WorkflowTaskSlot{Key: task, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	token := mustClaimToken(t, podUpdateIssue, claim.Role(task))
	name := keyedSandboxOf(t)
	taskLocator := func(pod string, generation uint64) runtime.Locator {
		loc := awaitedLocator(token, pod, generation)
		loc.Sandbox.Name = name
		return loc
	}
	rig.rt.ScriptPodRepository(token, podUpdateRepo)
	rig.rt.ScriptSpawn(fake.SpawnResult{Locator: taskLocator(podUpdateKeyedPod, 1)})
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatalf("start the placed task: %v", err)
	}
	if starts := rig.rt.CallsOf("Spawn"); len(starts) != 1 || starts[0].Spec.Place.Kind != runtime.PlacePod || starts[0].Spec.Place.Task != task || starts[0].Spec.TaskPodUID != "" {
		t.Fatalf("task launches were %+v, want one launch in the task's own pod", starts)
	}
	m, unpin, found, err := rig.sup.MachineOf(ctx, token)
	if err != nil || !found {
		t.Fatalf("load the task's machine: found %t, %v", found, err)
	}
	defer unpin()
	first := m.Claim()
	if loc := first.Locator; podOf(loc) != podUpdateKeyedPod || loc.Sandbox.Name != name {
		t.Fatalf("the task's first process is at %+v, want its own pod %s", loc, podUpdateKeyedPod)
	}
	rig.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	if err := m.Handle(ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *first.Locator, Kind: runtime.Gone, At: rig.clock.Now()}}); err != nil {
		t.Fatalf("observe the end of the task's first process: %v", err)
	}
	awaited := taskLocator(podUpdateKeyedPod, first.Generation+1)
	refused := fake.SpawnResult{Err: &runtime.AwaitingPodRound{Pod: awaited, Reason: podUpdateExchangeDrift}}
	rig.rt.ScriptSpawn(refused)
	rig.rt.ScriptPodDrift(token, runtime.DriftReason{Kind: runtime.DriftExchangeIdentity, Text: strings.TrimPrefix(podUpdateExchangeDrift, runtime.BreakingDrift)})
	if err := w.launchSelectedTask(ctx, snapshot, slot); !errors.Is(err, runtime.ErrAwaitingPodRound) {
		t.Fatalf("relaunch the task: %v, want its pod's wait", err)
	}
	waiting := m.Claim()
	if waiting.Budgets.LaunchFailures != first.Budgets.LaunchFailures || waiting.Locator != nil ||
		podOf(waiting.AwaitsPod) != podUpdateKeyedPod || waiting.AwaitsPod.Sandbox.Name != name {
		t.Fatalf("the task after the refusal records %d launch failures, process %+v and wait %+v; want %d failures, no process and a wait on %s/%s",
			waiting.Budgets.LaunchFailures, waiting.Locator, waiting.AwaitsPod, first.Budgets.LaunchFailures, name, podUpdateKeyedPod)
	}
	rig.tokens[claim.Role(task)] = token
	wantControls := func() {
		t.Helper()
		for _, c := range []struct {
			claim supervise.Claim
			pod   string
		}{{rig.claimOf(claim.RoleImplementer), podUpdatePod}, {other.Claim(), otherPod}} {
			if c.claim.UpdateRound != "" || podOf(c.claim.Locator) != c.pod || c.claim.State != supervise.StateReady {
				t.Errorf("control %s records round %q, pod %s and state %s; want no round, pod %s and ready",
					c.claim.Token, c.claim.UpdateRound, podOf(c.claim.Locator), c.claim.State, c.pod)
			}
		}
	}
	rig.tick()
	rig.settleAll()
	round := supervise.PodRound(podUpdateKeyedPod)
	if c := m.Claim(); c.UpdateRound != round {
		t.Fatalf("the waiting task records round %q, want %q", c.UpdateRound, round)
	}
	if !slices.ContainsFunc(rig.rt.CallsOf("PodDrift"), func(c fake.Call) bool {
		return c.Pod.Claim == otherToken && podOf(c.Pod.Locator) == otherPod
	}) {
		t.Fatal("the sweep did not consider the unrelated issue pod")
	}
	wantControls()

	rig.tick()
	rig.settleAll()
	replaced := rig.replacements()
	if len(replaced) != 1 || len(rig.rt.CallsOf("ReplaceIssuePod")) != 0 {
		t.Fatalf("replacements by claim: %+v; by issue: %+v; want just the task's keyed pod",
			replaced, rig.rt.CallsOf("ReplaceIssuePod"))
	}
	wantKeyedReplacement(t, replaced[0].Pod, token, name)
	testwait.Eventually(t, "the task's round to end", func() bool { return m.Claim().UpdateRound == "" })
	// The next launch has the same task binding, not a generic role retry.
	replacement := taskLocator(podUpdateReplacementPod, waiting.Generation+1)
	rig.rt.ScriptSpawn(fake.SpawnResult{Locator: replacement})
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatalf("retry the placed task: %v", err)
	}
	c := m.Claim()
	if podOf(c.Locator) != podUpdateReplacementPod || c.Locator.Sandbox.Name != name || c.AwaitsPod != nil {
		t.Fatalf("the retried task is at %+v and waits on %+v, want the new pod %s of %s and no wait",
			c.Locator, c.AwaitsPod, podUpdateReplacementPod, name)
	}
	second, found, err := rig.st.LatestTaskLaunch(ctx, podUpdateIssue, task, custodyTestAttempt)
	if err != nil || !found || second.Launch != 2 || second.ProcessGeneration != c.Generation || podOf(second.ProcessLocator) != podUpdateReplacementPod {
		t.Fatalf("the task launch in the replacement pod was recorded as %+v, found %t, error %v", second, found, err)
	}
	wantControls()
}

type keyedTaskRoundDispatch struct {
	taskConfirmationTestClient
	dispatch.RunReports
	placement report.Placement
}

func (c *keyedTaskRoundDispatch) ConfirmTaskLaunch(_ context.Context, issue, attempt string, _ uint64, binding report.Binding) (report.Confirmation, error) {
	if issue != podUpdateIssue || attempt != custodyTestAttempt || binding.TeamRun != c.team || binding.BindingID == "" {
		return report.Confirmation{}, fmt.Errorf("unexpected launch binding for %s/%s: %+v", issue, attempt, binding)
	}
	return report.Confirmation{Placement: &c.placement}, nil
}

func (*keyedTaskRoundDispatch) RetireReportLaunch(_ context.Context, issue, attempt string, launch uint64) (report.Retirement, error) {
	if issue != podUpdateIssue || attempt != custodyTestAttempt || launch != 1 {
		return report.Retirement{}, fmt.Errorf("unexpected retirement of %s/%s launch %d", issue, attempt, launch)
	}
	return report.Retirement{}, nil
}

func wantKeyedReplacement(t *testing.T, got runtime.Known, token claim.Token, name string) {
	t.Helper()
	if loc := got.Locator; got.Claim != token || podOf(loc) != podUpdateKeyedPod || loc.Sandbox.Name != name {
		t.Fatalf("replaced %+v at %+v, want the keyed pod %s of %s through claim %s", got, got.Locator, podUpdateKeyedPod, name, token)
	}
}

type keyedPodsRuntime struct {
	*fake.Runtime
	name     string
	mu       sync.Mutex
	reads    []string
	replaced []string
}

func (r *keyedPodsRuntime) KeyedPod(issue, podUID string) (string, bool) {
	if issue != podUpdateIssue || podUID != podUpdateKeyedPod {
		return "", false
	}
	return r.name, true
}

func (r *keyedPodsRuntime) PodWorkspaceWorkOf(ctx context.Context, issue, podUID string, mergedHeads []string) (runtime.WorkspaceWork, error) {
	r.mu.Lock()
	r.reads = append(r.reads, podUID)
	r.mu.Unlock()
	if _, held := r.KeyedPod(issue, podUID); held {
		return runtime.WorkspaceWork{PodUID: podUID}, nil
	}
	return r.Runtime.PodWorkspaceWork(ctx, issue, mergedHeads)
}

func (r *keyedPodsRuntime) ReplaceIssuePod(ctx context.Context, issue, podUID string, due func(context.Context) error) error {
	if _, held := r.KeyedPod(issue, podUID); !held {
		return r.Runtime.ReplaceIssuePod(ctx, issue, podUID, due)
	}
	if err := due(ctx); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.replaced = append(r.replaced, podUID)
	return nil
}

func (r *keyedPodsRuntime) seen() (reads, replaced []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.reads), slices.Clone(r.replaced)
}

func TestAKeyedRoundWithNoMemberProcessIsReadAndReplacedAsItsOwnPod(t *testing.T) {
	t.Parallel()
	keyedRound := supervise.PodRound(podUpdateKeyedPod)
	member := podUpdateRole{role: claim.RoleReviewer, state: supervise.StateQueued, session: true,
		round: keyedRound, reasons: runtime.BreakingDrift + podUpdateDrift, signalled: true, contract: api.DaemonAPIVersion()}
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), member)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	keyed := &keyedPodsRuntime{Runtime: rig.rt, name: keyedSandboxOf(t)}
	rig.s.runtime = keyed

	rig.tick()
	reads, replaced := keyed.seen()
	want := []string{podUpdateKeyedPod}
	if !slices.Equal(reads, want) || !slices.Equal(replaced, want) {
		t.Fatalf("the keyed round read %v and replaced %v by issue, want %s read and replaced once", reads, replaced, podUpdateKeyedPod)
	}
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != "" || podOf(c.Locator) != podUpdatePod {
		t.Errorf("the shared implementer records round %q and pod %s, want no round and pod %s", c.UpdateRound, podOf(c.Locator), podUpdatePod)
	}
}
