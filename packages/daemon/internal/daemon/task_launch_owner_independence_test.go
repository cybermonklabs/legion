package daemon

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestTaskReviewReplacesTheArchitectWhoAuthoredItsInputUnderTheOwnerKey(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	const priorAttempt = "f6a67ac8-befc-4bbc-b873-b82c626097bb"
	const authorSession = "ses-architect-before-restart"
	const head = "afc27ea4919b09d87d4eded8c9fd40ff2636f666"
	owner, err := claim.NewToken(r.project, custodyTestIssue, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	lifetime, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	architect := supervise.Claim{Token: owner, Project: r.project, Issue: custodyTestIssue, Tree: custodyTestIssue,
		TreeEpoch: lifetime.Epoch, Role: claim.RoleArchitect, State: supervise.StateQueued}
	machine, _, err := createPinnedForTest(t, r.sup, ctx, architect)
	if err != nil {
		t.Fatal(err)
	}
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: owner}); err != nil {
		t.Fatal(err)
	}
	r.sayReady(owner, machine)
	if ownerSession := machine.View().Claim.Session; ownerSession == "" || ownerSession == authorSession {
		t.Fatalf("the existing architect should be ready in a new session, got %q", ownerSession)
	}

	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "review", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	client := &taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6}
	w := &workflowRuntime{bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Plan: &dispatch.WorkflowPlan{ID: "selected", Group: "owner"},
		Attempts: []dispatch.WorkflowAttempt{
			{ID: priorAttempt, TaskKey: "build", TeamRun: take.TeamRun, PlanID: "selected", Current: true,
				Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Agent: "owner"},
				Launches:   []dispatch.WorkflowLaunch{{Number: 1, Agent: "owner", Session: authorSession}},
				Report: &report.Receipt{ID: "implementation-report", Issue: custodyTestIssue, Run: priorAttempt, Launch: 1,
					Session: authorSession, Status: report.Accepted, Facts: report.Facts{Commit: head}}},
			{ID: custodyTestAttempt, TaskKey: "review", TeamRun: take.TeamRun, PlanID: "selected", Current: true,
				Definition: dispatch.WorkflowTask{ID: "review", Role: "reviewer", Agent: "architect"},
				Inputs:     []dispatch.WorkflowInput{{Attempt: priorAttempt, Attests: true}}},
		}}
	slot := dispatch.WorkflowTaskSlot{Key: "review", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	review, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "review", custodyTestAttempt)
	if err != nil || !found || review.Claim == owner || review.ProcessGeneration == 0 {
		t.Fatalf("review of the owner's work = %+v, found %t, err %v, want an independent process instead of the author’s architect claim %s",
			review, found, err, owner)
	}
	if pending := machine.View().Claim.Pending; pending != nil && pending.TaskLaunch != nil {
		t.Fatalf("the architect received an attestation task for the work it authored: %+v", pending.TaskLaunch)
	}
	calls := r.rt.CallsOf("Spawn")
	if len(calls) != 2 || calls[1].Spec.Claim != review.Claim || calls[1].Spec.Role != claim.RoleReviewer {
		t.Fatalf("runtime spawned %+v, want the architect and its independent reviewer %s", calls, review.Claim)
	}
}

func TestAnExactOwnerReviewDoesNotReuseAnUnboundArchitect(t *testing.T) {
	t.Parallel()
	for _, definition := range []dispatch.WorkflowTask{
		{Role: "reviewer"},
		{Role: "critic", Type: "reviewing"},
	} {
		t.Run(definition.Role, func(t *testing.T) {
			t.Parallel()
			exactOwnerReviewResumesArchitect(t, definition, "")
		})
	}
}

func TestAnExactOwnerReviewRecordsTheRetainedPodWait(t *testing.T) {
	t.Parallel()
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			exactOwnerReviewResumesArchitect(t, dispatch.WorkflowTask{Role: "critic", Type: "reviewing"}, format)
		})
	}
}

func exactOwnerReviewResumesArchitect(t *testing.T, definition dispatch.WorkflowTask, retainedWorkerFormat string) {
	t.Helper()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	format := "sha1"
	waitForPod := retainedWorkerFormat != ""
	if waitForPod {
		format = retainedWorkerFormat
		r.sup.deps.Runtime = &reviewTaskPodRuntime{Runtime: r.rt}
	}
	f := newSelectedReviewRangeInFormat(t, true, format)
	if retainedWorkerFormat == "sha1" {
		f.pull.BaseCommit = ""
	}
	f.builder.project = r.project
	r.sup.store, r.sup.deps.Store, r.sup.deps.Specs = st, st, f.builder
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	owner, err := claim.NewToken(r.project, custodyTestIssue, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	lifetime, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	m, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: owner, Project: r.project,
		Issue: custodyTestIssue, Tree: custodyTestIssue, TreeEpoch: lifetime.Epoch, Role: claim.RoleArchitect, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	conn := fake.NewConn()
	r.conns.Register(owner, conn)
	r.rt.ScriptPodRepository(owner, f.pull.Repository)
	if err := m.Handle(ctx, supervise.RequestSpawn{Claim: owner}); err != nil {
		t.Fatal(err)
	}
	r.sayReady(owner, m)
	prior := m.View().Claim
	if prior.State != supervise.StateReady || prior.Session == "" || prior.Locator == nil ||
		prior.WorkingRepository == nil || prior.WorkingRepository.String() != f.pull.Repository {
		t.Fatalf("existing architect must be ready in %s: %+v", f.pull.Repository, prior)
	}
	stale := prior
	oldLocator := *prior.Locator
	oldLocator.Incarnation = "prior-incarnation"
	stale.Locator = &oldLocator
	if err := m.StopReadyTaskProcess(ctx, stale); err == nil {
		t.Fatal("a review start stopped an architect process other than the one it read")
	}
	if current := m.View().Claim; current.State != supervise.StateReady || current.Generation != prior.Generation ||
		current.Locator == nil || current.Locator.Incarnation != prior.Locator.Incarnation || len(r.rt.CallsOf("Suspend")) != 0 {
		t.Fatalf("stale review start disturbed the live architect: %+v", current)
	}
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "review", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	client := &taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6, reviewBase: f.pull.BaseCommit}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project, outbox: &outbox{supervisor: r.sup}}
	definition.ID, definition.Agent = "review", "owner"
	definition.Repository, definition.PullRequest = f.pull.Repository, f.pull.Number
	snapshot := dispatch.WorkflowSnapshot{
		Issue: custodyTestIssue, Project: "LEGION", Open: true,
		PullRequests: []dispatch.WorkflowPull{*f.pull},
		Attempts:     []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "review", TeamRun: take.TeamRun, Current: true, Definition: definition}},
	}
	slot := dispatch.WorkflowTaskSlot{Key: "review", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	if waitForPod {
		const retainedPod = "retained-review-pod"
		reason := runtime.DriftReason{Kind: runtime.DriftRoles, Text: "the worker cannot prepare this review"}
		r.rt.OnResume = func(context.Context) error {
			calls := r.rt.CallsOf("Resume")
			spec := calls[len(calls)-1].Spec
			return &runtime.AwaitingPodRound{
				Pod:    runtime.Locator{Sandbox: &runtime.SandboxLocator{PodUID: retainedPod, Generation: spec.Generation}},
				Reason: reason.Text, ReviewWorker: true, ReviewDrift: reason,
			}
		}
		err := w.launchSelectedTask(ctx, snapshot, slot)
		if !errors.Is(err, runtime.ErrAwaitingPodRound) {
			t.Fatalf("selected launch returned %v, want the retained worker wait", err)
		}
		held := m.View().Claim
		if held.AwaitsPod == nil || held.AwaitsPod.Sandbox == nil || held.AwaitsPod.Sandbox.PodUID != retainedPod ||
			held.ReviewLaunchHead != f.head || held.Budgets.LaunchFailures != prior.Budgets.LaunchFailures {
			t.Fatalf("selected launch waited on %+v at %q and charged %d failures, want pod %s at %q and %d failures",
				held.AwaitsPod, held.ReviewLaunchHead, held.Budgets.LaunchFailures, retainedPod, f.head, prior.Budgets.LaunchFailures)
		}
		stored, found, err := st.ReadClaim(ctx, owner)
		if err != nil || !found || stored.AwaitedPodReviewDrift.Kind != "" {
			t.Fatalf("stored claim = %+v, found %t, error %v, want a claim without the transient worker refusal", stored, found, err)
		}
		_, grouped := r.sup.podUpdateGroups([]supervise.Claim{stored})
		group := grouped[custodyTestIssue]
		drift := reviewLaunchDrift(r.sup.deps.Runtime, custodyTestIssue, retainedPod, group)
		if len(drift) != 1 || drift[0] != reason || !drift.OpensRound() {
			t.Fatalf("pod update read %+v, want the review refusal to open a round on %s", drift, retainedPod)
		}
		if since := waitBegan(r.sup.deps.Runtime, custodyTestIssue, retainedPod, group, nil, podPlanRoles{}, nil); !since.Equal(held.AwaitsPodSince) || since.IsZero() {
			t.Fatalf("pod update read wait time %v, want the recorded wait time %v", since, held.AwaitsPodSince)
		}
		if drift := reviewLaunchDrift(r.sup.deps.Runtime, custodyTestIssue, "replacement-review-pod", group); drift.OpensRound() {
			t.Fatalf("the old worker refusal opened a round on the replacement: %v", drift)
		}
		staleHold := group[0]
		staleHold.Generation++
		if drift := reviewLaunchDrift(r.sup.deps.Runtime, custodyTestIssue, retainedPod, []supervise.Claim{staleHold}); drift.OpensRound() {
			t.Fatalf("the old generation's refusal opened a round: %v", drift)
		}
		waiting, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "review", custodyTestAttempt)
		if err != nil || !found || waiting.ProcessGeneration != 0 || waiting.ProcessLocator != nil || waiting.EndedAt != nil {
			t.Fatalf("the waiting review bound or ended its launch: %+v, found %t, %v", waiting, found, err)
		}
		if held.State != supervise.StateQueued || held.Locator != nil || held.Session != prior.Session {
			t.Fatalf("waiting claim = %+v, want the same conversation with no active process", held)
		}
		r.rt.OnResume = func(ctx context.Context) error {
			calls := r.rt.CallsOf("Resume")
			spec := calls[len(calls)-1].Spec
			if spec.PrepareTaskPodStart == nil {
				return errors.New("the review supplied no task preparation at the replacement pod")
			}
			return spec.PrepareTaskPodStart(ctx, runtime.Locator{
				Sandbox: &runtime.SandboxLocator{PodUID: "replacement-review-pod", Generation: spec.Generation},
			})
		}
		if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
			t.Fatalf("resume the confirmed review after its pod changes: %v", err)
		}
		if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
			t.Fatalf("retry after the replacement process is recorded: %v", err)
		}
		launched, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "review", custodyTestAttempt)
		if err != nil || !found || launched.BindingID != waiting.BindingID || launched.Launch != waiting.Launch ||
			launched.ProcessGeneration <= held.Generation || launched.ProcessLocator == nil || launched.EndedAt != nil {
			t.Fatalf("replacement did not bind the same waiting review once: %+v, found %t, %v", launched, found, err)
		}
		if attempts := r.rt.CallsOf("Resume"); len(attempts) != 2 || attempts[1].Spec.Generation <= attempts[0].Spec.Generation ||
			attempts[1].Spec.ReviewHead != f.head || attempts[1].Spec.ReviewBase != f.pull.BaseCommit || attempts[1].Spec.ReviewBaseRef != "main" ||
			attempts[1].Spec.ResumeSession != prior.Session && attempts[1].Spec.ResumeSessionID != prior.Session || len(conn.Prompts()) != 0 {
			t.Fatalf("confirmed review made %d resume attempts and sent %d old prompts, want a new exact launch and no prompt to the old process",
				len(attempts), len(conn.Prompts()))
		}
		return
	}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	resumes := r.rt.CallsOf("Resume")
	if len(resumes) != 1 || len(conn.Prompts()) != 0 {
		t.Fatalf("exact owner review made %d resumed processes and sent %d prompts to the old process, want a prepared resume and no old prompts",
			len(resumes), len(conn.Prompts()))
	}
	spec := resumes[0].Spec
	if spec.Generation <= prior.Generation || spec.ResumeSession != prior.Session && spec.ResumeSessionID != prior.Session {
		t.Fatalf("review resumed session %q/%q at generation %d, want %q in a new process after generation %d",
			spec.ResumeSession, spec.ResumeSessionID, spec.Generation, prior.Session, prior.Generation)
	}
	if spec.Claim != owner || spec.Env[workspace.ReviewBaseEnv] != f.base || spec.Env[workspace.ReviewHeadEnv] != f.head ||
		spec.Env[workspace.ReviewBaseRefEnv] != "main" {
		t.Fatalf("selected launch = %s at base %q, head %q and ref %q, want owner %s at %s..%s and main",
			spec.Claim, spec.Env[workspace.ReviewBaseEnv], spec.Env[workspace.ReviewHeadEnv], spec.Env[workspace.ReviewBaseRefEnv], owner, f.base, f.head)
	}
}

type reviewTaskPodRuntime struct {
	*fake.Runtime
	podUID  string
	restore func(context.Context, runtime.SpawnSpec, string, func(context.Context) error) error
}

func (r *reviewTaskPodRuntime) TaskPodPlacement(context.Context, string, claim.Agent, claim.Role) (string, runtime.PodLack, error) {
	if r.podUID == "" && r.restore == nil {
		return "", runtime.PodLack{}, errors.New("an in-issue task does not select an outside pod")
	}
	return r.podUID, runtime.PodLack{}, nil
}

func (r *reviewTaskPodRuntime) RestoreOutsideReviewPod(ctx context.Context, team runtime.SpawnSpec,
	waitedPodUID string, allowed func(context.Context) error,
) error {
	return r.restore(ctx, team, waitedPodUID, allowed)
}

func TestOutsideReviewKeepsItsTaskWhileTheTeamPodUpdates(t *testing.T) {
	t.Parallel()
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			outsideReviewKeepsItsTaskWhileTheTeamPodUpdates(t, format)
		})
	}
}

func outsideReviewKeepsItsTaskWhileTheTeamPodUpdates(t *testing.T, format string) {
	t.Helper()
	const source, task = "SOURCE-17", "default/review"
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	f := newSelectedReviewRangeInFormat(t, false, format)
	if format == "sha1" {
		f.pull.BaseCommit = ""
	}
	f.builder.project = r.project
	teamRepo := ghrepo.MustParse("acme/team")
	f.builder.repository = func(context.Context, string) (launchRepository, error) {
		return launchRepository{Repo: teamRepo, DefaultBranch: "team-main"}, nil
	}
	r.sup.store, r.sup.deps.Store, r.sup.deps.Specs = st, st, f.builder
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	rt := &reviewTaskPodRuntime{Runtime: r.rt, podUID: "old-team-pod"}
	r.sup.deps.Runtime = rt
	if _, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	team, err := st.EnsureAdmittedTaskTeamRun(ctx, "LEGION", custodyTestIssue)
	if err != nil || team == "" {
		t.Fatalf("admit the executing team: %q, %v", team, err)
	}
	basis := fmt.Sprintf(`{"team_issue":%q,"capability":{"repository":%q,"role":"reviewer"}}`, custodyTestIssue, f.pull.Repository)
	take, err := st.ReserveOutsideTaskTake(ctx, custodyTestIssue, team, source, task, 6, basis)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	def := dispatch.WorkflowTask{ID: "review", Role: "reviewer", Repository: f.pull.Repository, PullRequest: f.pull.Number}
	attempt := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: task, TeamRun: team, TeamIssue: custodyTestIssue, Current: true, Definition: def}
	snapshot := dispatch.WorkflowSnapshot{Issue: source, Open: true, PullRequests: []dispatch.WorkflowPull{*f.pull}}
	slot := dispatch.WorkflowTaskSlot{Key: task, TeamRun: team, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	client := &outsideReviewConfirmation{source: source, team: team, reviewBase: f.pull.BaseCommit}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project, outbox: &outbox{supervisor: r.sup}}
	reviewer, err := claim.NewToken(r.project, custodyTestIssue, claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AdmitTaskClaim(ctx, supervise.Claim{Token: reviewer, Project: r.project, Issue: custodyTestIssue,
		Tree: custodyTestIssue, Role: claim.RoleReviewer, State: supervise.StateQueued, Generation: 1,
		ReviewLaunchGeneration: 1, ReviewLaunchHead: f.base}); err != nil {
		t.Fatal(err)
	}
	rt.podUID = ""
	rt.restore = func(context.Context, runtime.SpawnSpec, string, func(context.Context) error) error {
		return errors.New("the current reservation never waited on a worker")
	}
	if err := w.runSelectedTask(ctx, client, snapshot, slot, attempt); err != nil {
		t.Fatalf("a previous review on this slot authorized a restore without a current wait: %v", err)
	}
	if untouched, found, err := st.LatestTaskLaunch(ctx, source, task, custodyTestAttempt); err != nil ||
		!found || untouched.ReviewWaitPodUID != "" || untouched.ProcessLocator != nil {
		t.Fatalf("the prior claim's launch state reached the current reservation: %+v, found %t, %v", untouched, found, err)
	}
	rt.podUID = "old-team-pod"
	locator := func(spec runtime.SpawnSpec) runtime.Locator {
		return runtime.Locator{Claim: spec.Claim, Runtime: runtime.RuntimeSandbox, Incarnation: runtime.SandboxIncarnation(spec.TaskPodUID, spec.Generation),
			Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "team", PodUID: spec.TaskPodUID, Container: runtime.IssuePodContainer,
				Generation: spec.Generation, TaskRepository: spec.Repository.String()}}
	}
	launcherReady := false
	rt.OnSpawn = func(ctx context.Context) error {
		calls := r.rt.CallsOf("Spawn")
		spec := calls[len(calls)-1].Spec
		if spec.TaskPodUID != rt.podUID || spec.ReviewHead != f.head || spec.ReviewBase != f.pull.BaseCommit ||
			spec.ReviewBaseRef != "main" || spec.PrepareTaskPodStart == nil {
			return errors.New("the launch lost its selected outside pod, recorded snapshots, base branch, or preparation")
		}
		loc := locator(spec)
		if loc.Sandbox.PodUID == "old-team-pod" {
			if spec.RecordTaskReviewPodWait == nil {
				return errors.New("the launch did not supply its unbound reservation's pod wait recorder")
			}
			if err := spec.RecordTaskReviewPodWait(ctx, loc); err != nil {
				return err
			}
			return &runtime.AwaitingPodRound{Pod: loc, Reason: "old review worker", ReviewWorker: true}
		}
		if !launcherReady {
			return runtime.ErrTaskPodHeld
		}
		if err := spec.PrepareTaskPodStart(ctx, loc); err != nil {
			return err
		}
		rt.ScriptSpawn(fake.SpawnResult{Locator: loc})
		return nil
	}
	if err := w.runSelectedTask(ctx, client, snapshot, slot, attempt); !errors.Is(err, runtime.ErrAwaitingPodRound) {
		t.Fatalf("outside review on the old pod returned %v, want the review capability wait", err)
	}
	waiting, found, err := st.LatestTaskLaunch(ctx, source, task, custodyTestAttempt)
	if err != nil || !found || waiting.ReviewWaitPodUID != "old-team-pod" || waiting.ProcessGeneration != 0 ||
		waiting.ProcessLocator != nil || waiting.EndedAt != nil {
		t.Fatalf("the waiting outside task is not eligible after replacement: %+v, found %t, %v", waiting, found, err)
	}
	held, found, err := st.ReadClaim(ctx, waiting.Claim)
	if err != nil || !found || held.State != supervise.StateQueued || held.Locator != nil || held.Budgets.LaunchFailures != 0 {
		t.Fatalf("the waiting outside claim occupied a process or charged a failure: %+v, found %t, %v", held, found, err)
	}
	snapshot.PullRequests[0].BaseCommit = f.ancestor
	rt.podUID = ""
	var restores int
	rt.restore = func(ctx context.Context, spec runtime.SpawnSpec, waitedPodUID string, allowed func(context.Context) error) error {
		if spec.Issue != custodyTestIssue || spec.Role != claim.RoleArchitect || spec.Repository != teamRepo ||
			spec.DefaultBranch != "team-main" || spec.TaskScope || spec.TaskPodUID != "" || spec.PrepareTaskPodStart != nil {
			return errors.New("the pod restore did not use a team-local specification")
		}
		if waitedPodUID != "old-team-pod" {
			return fmt.Errorf("the pod restore received wait %q, want the reservation's refused pod", waitedPodUID)
		}
		if err := allowed(ctx); err != nil {
			return err
		}
		restores++
		return nil
	}
	if err := w.runSelectedTask(ctx, client, snapshot, slot, attempt); !errors.Is(err, runtime.ErrTaskPodHeld) {
		t.Errorf("a restored pod still absent from placement returned %v, want a retry", err)
	}
	rt.podUID = "new-team-pod"
	if err := w.runSelectedTask(ctx, client, snapshot, slot, attempt); !errors.Is(err, runtime.ErrTaskPodHeld) {
		t.Errorf("a replacement whose launcher is still starting returned %v, want a retry", err)
	}
	pending, found, err := st.LatestTaskLaunch(ctx, source, task, custodyTestAttempt)
	if err != nil || !found || pending.BindingID != waiting.BindingID || pending.ReviewWaitPodUID != waiting.ReviewWaitPodUID ||
		pending.ProcessGeneration != 0 || pending.ProcessLocator != nil || pending.EndedAt != nil {
		t.Fatalf("the initializing pod changed the unbound review: %+v, found %t, %v", pending, found, err)
	}
	queued, found, err := st.ReadClaim(ctx, waiting.Claim)
	if err != nil || !found || queued.State != supervise.StateQueued || queued.Budgets.LaunchFailures != held.Budgets.LaunchFailures {
		t.Fatalf("the initializing pod consumed a launch failure: %+v, found %t, %v", queued, found, err)
	}
	launcherReady = true
	for range 2 {
		if err := w.runSelectedTask(ctx, client, snapshot, slot, attempt); err != nil {
			t.Fatal(err)
		}
	}
	launched, found, err := st.LatestTaskLaunch(ctx, source, task, custodyTestAttempt)
	if err != nil || !found || launched.BindingID != waiting.BindingID || launched.Launch != 1 || launched.ProcessGeneration <= held.Generation ||
		launched.ProcessLocator == nil || launched.ProcessLocator.Sandbox == nil || launched.ProcessLocator.Sandbox.PodUID != rt.podUID ||
		launched.ReviewWaitPodUID != "" || launched.EndedAt != nil || len(rt.CallsOf("Spawn")) != 3 || restores != 1 {
		t.Fatalf("the outside task did not restore its team pod and bind once: %+v, found %t, %v, restores %d", launched, found, err, restores)
	}
}

type outsideReviewConfirmation struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	source, team, reviewBase string
}

func (c *outsideReviewConfirmation) ConfirmTaskLaunch(_ context.Context, issue, attempt string, number uint64, b report.Binding) (report.Confirmation, error) {
	if issue != c.source || attempt != custodyTestAttempt || number != 1 || b.TeamRun != c.team || b.BindingID == "" || b.ReadinessRevision != 6 {
		return report.Confirmation{}, errors.New("confirmation did not use the original outside task launch")
	}
	return report.Confirmation{ReviewBase: c.reviewBase, Placement: &report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue,
		Repository: b.Repository, PullRequest: b.PullRequest, Revision: b.Revision}}, nil
}

func TestOwnerTaskUsesArchitectIdentityAndKeepsItsAlreadyConfirmedBinding(t *testing.T) {
	t.Parallel()
	snapshot := dispatch.WorkflowSnapshot{Plan: &dispatch.WorkflowPlan{Group: "owner-alone"}}
	attempt := dispatch.WorkflowAttempt{TaskKey: "build",
		Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Agent: "owner"},
		Launches:   []dispatch.WorkflowLaunch{{Number: 1, Agent: "owner", Placement: &report.Placement{Workspace: "issue"}}}}
	slot := dispatch.WorkflowTaskSlot{ReadinessRevision: 7}
	agent := taskAgentKey(snapshot, attempt)
	for _, tc := range []struct {
		number uint64
		want   string
	}{{1, "owner"}, {2, "architect"}} {
		saved := store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Launch: tc.number}}
		if got := taskLaunchBinding(snapshot, attempt, slot, saved, agent).AgentKey; got != tc.want {
			t.Errorf("launch %d sends agent key %q, want %q", tc.number, got, tc.want)
		}
	}
}
