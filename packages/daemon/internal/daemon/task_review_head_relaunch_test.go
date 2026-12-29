package daemon

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestReviewHeadRelaunchLive(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	rig := newIssueRig(t)
	review := newSelectedReviewRange(t, true)
	review.builder.project = rig.project
	rig.sup.store, rig.sup.deps.Store, rig.sup.deps.Specs = st, st, review.builder
	rig.sup.deps.TaskClaim, rig.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	rig.rt.RefuseRunningPrevious = true

	const task, agent = "review", "review-worker"
	worker, err := claim.AgentToken(rig.project, custodyTestIssue, agent)
	if err != nil {
		t.Fatal(err)
	}
	life, err := st.OpenTreeLifecycle(ctx, rig.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, rig.sup, ctx, supervise.Claim{
		Token: worker, Project: rig.project, Issue: custodyTestIssue, Tree: custodyTestIssue, TreeEpoch: life.Epoch,
		Role: claim.RoleReviewer, State: supervise.StateQueued,
	})
	if err != nil {
		t.Fatal(err)
	}
	oldConn := fake.NewConn()
	rig.conns.Register(worker, oldConn)

	definition := dispatch.WorkflowTask{ID: task, Role: string(claim.RoleReviewer), Agent: agent,
		Repository: review.pull.Repository, PullRequest: review.pull.Number}
	oldPull := *review.pull
	oldPull.Head = review.ancestor
	oldPlace := report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue,
		Repository: oldPull.Repository, PullRequest: oldPull.Number, Revision: oldPull.Head}
	oldSpec := taskLaunchSpec{Definition: definition, Placement: oldPlace, ConfirmedReviewBase: &review.base,
		Snapshot: dispatch.WorkflowSnapshot{Issue: custodyTestIssue, PullRequests: []dispatch.WorkflowPull{oldPull}}}
	if err := machine.Handle(withTaskLaunch(ctx, oldSpec), supervise.RequestSpawn{Claim: worker}); err != nil {
		t.Fatal(err)
	}
	rig.sayReady(worker, machine)
	old := machine.Claim()
	if old.State != supervise.StateReady || old.Session == "" || old.Locator == nil || old.Pending != nil ||
		old.WorkingRepository == nil || old.WorkingRepository.String() != oldPull.Repository {
		t.Fatalf("the existing reviewer is not ready and free: %+v", old)
	}
	first := lastLaunch(t, rig.rt, worker)
	if first.Generation != old.Generation || first.Env[workspace.ReviewHeadEnv] != oldPull.Head || oldPull.Head == review.pull.Head {
		t.Fatalf("the existing reviewer launched at generation %d and head %q, want generation %d at first head %s, distinct from %s",
			first.Generation, first.Env[workspace.ReviewHeadEnv], old.Generation, oldPull.Head, review.pull.Head)
	}
	previous := recordReadyTaskLaunch(t, st, old, definition, &oldPlace)
	previous.Current = false
	previous.Report.Commit = oldPull.Head

	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task, 6)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	attempt := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: task, TeamRun: take.TeamRun,
		Current: true, Previous: previous.ID, Definition: definition}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		PullRequests: []dispatch.WorkflowPull{*review.pull}, Attempts: []dispatch.WorkflowAttempt{attempt, previous}}
	slot := dispatch.WorkflowTaskSlot{Key: task, TeamRun: take.TeamRun, Attempt: attempt.ID, LaunchReady: true, ReadinessRevision: 6}
	client := &taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: slot.ReadinessRevision, reviewBase: review.base}
	workflow := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION",
		projectID: rig.project, outbox: &outbox{supervisor: rig.sup}}
	selectReview := func() {
		t.Helper()
		if err := workflow.launchSelectedTask(ctx, snapshot, slot); err != nil {
			t.Fatal(err)
		}
		testwait.Returns(t, "the review launch decisions to settle", machine.Wait)
	}
	selectReview()
	stops, resumes := rig.rt.CallsOf("Stop"), rig.rt.CallsOf("Resume")
	if len(stops) != 1 || stops[0].Locator.Incarnation != old.Locator.Incarnation || stops[0].Locator.Claim != worker || len(resumes) != 1 {
		t.Fatalf("the moved review made %d stops and %d resumes, want the exact old reviewer to stop and one replacement to resume: %+v", len(stops), len(resumes), stops)
	}
	second := resumes[0].Spec
	if second.Claim != worker || second.Generation != old.Generation+1 ||
		second.Env[workspace.ReviewHeadEnv] != review.pull.Head || second.Env[workspace.ReviewBaseEnv] != review.base {
		t.Fatalf("replacement reviewer %s at generation %d reviews %s..%s, want %s at generation %d reviewing %s..%s",
			second.Claim, second.Generation, second.Env[workspace.ReviewBaseEnv], second.Env[workspace.ReviewHeadEnv],
			worker, old.Generation+1, review.base, review.pull.Head)
	}
	if second.ResumeSessionID != old.Session || second.ResumeSessionFile != old.SessionFile || old.SessionFile == "" {
		t.Fatalf("replacement reviewer resumes session %q at %q, want %q at %q",
			second.ResumeSessionID, second.ResumeSessionFile, old.Session, old.SessionFile)
	}
	bound, found, err := st.LatestTaskLaunch(ctx, snapshot.Issue, task, attempt.ID)
	if err != nil || !found || bound.BindingID == "" || bound.ProcessGeneration != second.Generation {
		t.Fatalf("the changed review did not bind the replacement process: %+v, found %t, error %v", bound, found, err)
	}
	newConn := fake.NewConn()
	rig.conns.Register(worker, newConn)
	rig.sayReady(worker, machine)
	newPlace := oldPlace
	newPlace.Revision = review.pull.Head
	snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: bound.Launch, Agent: agent, Placement: &newPlace}}
	selectReview()
	prompts := newConn.Prompts()
	if len(prompts) != 1 || prompts[0].DeliveryID != bound.BindingID || len(oldConn.Prompts()) != 0 {
		t.Fatalf("the confirmed review %s reached old and new connections %d and %d times, want one matching prompt only on the replacement: %+v",
			bound.BindingID, len(oldConn.Prompts()), len(prompts), prompts)
	}
	revision := briefParagraphWith(t, prompts[0].Message, review.pull.Repository, review.pull.Head)
	if strings.Contains(revision, oldPull.Head) {
		t.Fatalf("the replacement's assigned revision paragraph still contains the old head %s: %s", oldPull.Head, revision)
	}

	snapshot.Attempts[0].Launches[0].Session = machine.Claim().Session
	assertSilentReplay := func(when string) {
		t.Helper()
		selectReview()
		spawnCount, resumeCount, stopCount := len(rig.rt.CallsOf("Spawn")), len(rig.rt.CallsOf("Resume")), len(rig.rt.CallsOf("Stop"))
		if spawnCount != 1 || resumeCount != 1 || stopCount != 1 || machine.Claim().Generation != second.Generation {
			t.Fatalf("replaying the same review launch %s yielded %d spawns, %d resumes, %d stops and generation %d, want 1, 1, 1 and generation %d",
				when, spawnCount, resumeCount, stopCount, machine.Claim().Generation, second.Generation)
		}
		if oldPrompts, newPrompts := len(oldConn.Prompts()), len(newConn.Prompts()); oldPrompts != 0 || newPrompts != 1 {
			t.Fatalf("replaying the same review launch %s left %d old and %d new prompts, want 0 and 1", when, oldPrompts, newPrompts)
		}
	}
	assertSilentReplay("with the prompt outstanding")
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: worker, DeliveryID: bound.BindingID}); err != nil {
		t.Fatalf("start the replacement review turn: %v", err)
	}
	if err := machine.Handle(ctx, supervise.StreamTurnEnd{Claim: worker}); err != nil {
		t.Fatalf("end the replacement review turn: %v", err)
	}
	if err := machine.Handle(ctx, supervise.StreamPromptResult{
		Claim: worker, DeliveryID: bound.BindingID, Generation: second.Generation,
		AgentInvoked: true, Status: shimwire.PromptStatusCompleted,
	}); err != nil {
		t.Fatalf("complete the replacement review prompt: %v", err)
	}
	testwait.Returns(t, "the completed review turn to settle", machine.Wait)
	held := machine.Claim()
	if held.State != supervise.StateIdle || !held.SessionRun.TurnFinished || held.Pending == nil ||
		held.Pending.ID != bound.BindingID || !held.Pending.Ran || held.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("want a completed idle review with the exact report still owed, got state %s, turn finished %t, pending %+v",
			held.State, held.SessionRun.TurnFinished, held.Pending)
	}
	assertSilentReplay("after its turn completed while awaiting the report")
	snapshot.Attempts[0].Report = &report.Receipt{ID: "replacement-review", Issue: snapshot.Issue,
		Run: attempt.ID, Launch: bound.Launch, Session: held.Session, Status: report.Accepted}
	if err := workflow.settleTaskDeliveries(ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	if pending := machine.Claim().Pending; pending != nil {
		t.Fatalf("the exact review delivery remained pending after its report receipt: %+v", pending)
	}
	assertSilentReplay("after its report settled")
}
